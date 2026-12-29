package inspect

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/ngrok/sqlmw"
)

// sqlInterceptor uses pinned sqlmw plumbing, preserving driver capabilities and ownership.
type sqlInterceptor struct {
	// NullInterceptor delegates operations not explicitly observed.
	sqlmw.NullInterceptor
	// inspector receives detached SQL metadata.
	inspector *Inspector
}

// Driver decorates a driver before sql.Register and sql.Open. Existing *sql.DB
// values cannot be retrofitted; replace them with an instrumented connection.
func (i *Inspector) Driver(d driver.Driver) driver.Driver {
	return sqlmw.Driver(d, &sqlInterceptor{inspector: i})
}

// connectorDriver exposes an existing connector to sqlmw without reopening its DSN.
type connectorDriver struct {
	// next owns connector configuration and resource acquisition.
	next driver.Connector
}

// Open delegates legacy connection requests to the connector's driver.
func (d *connectorDriver) Open(name string) (driver.Conn, error) { return d.next.Driver().Open(name) }

// OpenConnector preserves the configured connector independently of a DSN string.
func (d *connectorDriver) OpenConnector(string) (driver.Connector, error) { return d.next, nil }

// Connector decorates a configured connector before sql.OpenDB without owning it.
func (i *Inspector) Connector(next driver.Connector) driver.Connector {
	d := i.Driver(&connectorDriver{next: next}).(driver.DriverContext)
	c, _ := d.OpenConnector("")
	return c
}

// sqlCaptureKey retains only detached query metadata while rows are in use.
type sqlCaptureKey struct{}

// query records one driver invocation, excluding ErrSkip fallback attempts.
func (s *sqlInterceptor) query(ctx context.Context, query string, args []driver.NamedValue, started time.Time, err error) context.Context {
	if event.Suppressed(ctx) || errors.Is(err, driver.ErrSkip) {
		return ctx
	}
	ctx = event.StartActivity(ctx)
	a := event.ActivityFrom(ctx)
	o := Observation{ID: a.ID, Category: "queries", Title: query, Time: started, Status: "started", Data: map[string]string{"statement": query}}
	if s.inspector.options.Previews.Bindings {
		values := make(map[string]any, len(args))
		for _, arg := range args {
			key := arg.Name
			if key == "" {
				key = strconv.Itoa(arg.Ordinal)
			}
			if secret(key) {
				continue
			}
			switch v := arg.Value.(type) {
			case nil, int64, float64, bool, string:
				values[key] = v
			case []byte:
				if len(v) <= 8192 {
					values[key] = string(v)
				} else {
					o.Truncated = true
				}
			case time.Time:
				values[key] = v.Format(time.RFC3339Nano)
			}
		}
		b, _ := json.Marshal(values)
		if len(b) <= 8192 {
			o.Data["bindings"] = string(b)
		} else {
			o.Truncated = true
		}
	}
	s.inspector.Record(ctx, o)
	o.Status = "completed"
	o.Duration = time.Since(started)
	o.Time = time.Now().UTC()
	if err != nil {
		o.Status = "failed"
		o.Error = errorDescription(err)
	}
	s.inspector.Record(ctx, o)
	return context.WithValue(ctx, sqlCaptureKey{}, o)
}

// ConnExecContext delegates statement execution once and records its exact result.
func (s *sqlInterceptor) ConnExecContext(ctx context.Context, c driver.ExecerContext, q string, args []driver.NamedValue) (driver.Result, error) {
	at := time.Now()
	r, err := c.ExecContext(ctx, q, args)
	s.query(ctx, q, args, at, err)
	return r, err
}

// ConnQueryContext delegates query execution, preserving rows and row observation context.
func (s *sqlInterceptor) ConnQueryContext(ctx context.Context, c driver.QueryerContext, q string, args []driver.NamedValue) (context.Context, driver.Rows, error) {
	at := time.Now()
	r, err := c.QueryContext(ctx, q, args)
	observed := s.query(ctx, q, args, at, err)
	return observed, r, err
}

// StmtExecContext observes prepared statement execution without retaining arguments.
func (s *sqlInterceptor) StmtExecContext(ctx context.Context, c driver.StmtExecContext, q string, args []driver.NamedValue) (driver.Result, error) {
	at := time.Now()
	r, err := c.ExecContext(ctx, args)
	s.query(ctx, q, args, at, err)
	return r, err
}

// StmtQueryContext observes a prepared query and preserves its rows.
func (s *sqlInterceptor) StmtQueryContext(ctx context.Context, c driver.StmtQueryContext, q string, args []driver.NamedValue) (context.Context, driver.Rows, error) {
	at := time.Now()
	r, err := c.QueryContext(ctx, args)
	return s.query(ctx, q, args, at, err), r, err
}

// RowsNext records iteration errors without changing EOF, row buffers, or driver results.
func (s *sqlInterceptor) RowsNext(ctx context.Context, r driver.Rows, values []driver.Value) error {
	err := r.Next(values)
	if err != nil && !errors.Is(err, io.EOF) {
		if o, ok := ctx.Value(sqlCaptureKey{}).(Observation); ok {
			o.Status = "failed"
			o.Error = errorDescription(err)
			o.Time = time.Now().UTC()
			s.inspector.Record(ctx, o)
		}
	}
	return err
}

// sqlTransactionKey associates transaction settlement with its own invocation.
type sqlTransactionKey struct{}

// ConnBeginTx records a transaction start while preserving the driver's transaction object.
func (s *sqlInterceptor) ConnBeginTx(ctx context.Context, c driver.ConnBeginTx, options driver.TxOptions) (context.Context, driver.Tx, error) {
	at := time.Now()
	tx, err := c.BeginTx(ctx, options)
	if event.Suppressed(ctx) {
		return ctx, tx, err
	}
	observed := event.StartActivity(ctx)
	a := event.ActivityFrom(observed)
	o := Observation{ID: a.ID, Category: "queries", Title: "transaction", Status: "started", Time: at}
	s.inspector.Record(observed, o)
	if err != nil {
		o.Status = "failed"
		o.Error = errorDescription(err)
		o.Duration = time.Since(at)
		s.inspector.Record(observed, o)
	}
	return context.WithValue(event.WithActivity(ctx, a), sqlTransactionKey{}, o), tx, err
}

// transactionOutcome merges confirmed commit or rollback into the transaction's history.
func (s *sqlInterceptor) transactionOutcome(ctx context.Context, action string, err error) {
	if o, ok := ctx.Value(sqlTransactionKey{}).(Observation); ok {
		o.Duration = time.Since(o.Time)
		o.Time = time.Now().UTC()
		o.Status = "completed"
		o.Data = map[string]string{"transaction": action}
		if err != nil {
			o.Status = "failed"
			o.Error = errorDescription(err)
		}
		s.inspector.Record(ctx, o)
	}
}

// TxCommit preserves the exact commit outcome and resource ownership.
func (s *sqlInterceptor) TxCommit(ctx context.Context, tx driver.Tx) error {
	err := tx.Commit()
	s.transactionOutcome(ctx, "commit", err)
	return err
}

// TxRollback preserves the exact rollback outcome and resource ownership.
func (s *sqlInterceptor) TxRollback(ctx context.Context, tx driver.Tx) error {
	err := tx.Rollback()
	s.transactionOutcome(ctx, "rollback", err)
	return err
}
