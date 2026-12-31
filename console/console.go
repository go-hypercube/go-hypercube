// Package console runs project commands using the host application's bootstrap.
// It never selects drivers or reads application configuration implicitly.
package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/cmd"
	"github.com/go-hypercube/go-hypercube/outbox"
	"github.com/go-hypercube/go-hypercube/scheduler"
	"github.com/go-hypercube/go-hypercube/web"
)

// ErrUsage identifies an invalid command or argument.
var ErrUsage = errors.New("invalid command usage")

// Application holds resources owned by one invocation. Construction must not boot
// the application or migrate schemas. The factory cleans up partial failures.
type Application struct {
	// App contains all host registrations and selected dependencies.
	App *app.App
	// Web constructs a fresh, configured server when serving or listing routes.
	Web func(...web.Option) (*web.Server, error)
	// Scheduler is owned by this invocation, even when it is never started.
	Scheduler *scheduler.Scheduler
	// MigrateInfrastructure initializes provider schemas only during migrate up.
	MigrateInfrastructure func(context.Context) error
	// Close releases injected resources after application and scheduler shutdown.
	Close func(context.Context) error
}

// Options supplies construction and command output. Nil writers discard output.
type Options struct {
	// Factory constructs one unstarted application and its owned resources.
	Factory func(context.Context) (*Application, error)
	// Stdout receives results; Stderr receives usage diagnostics.
	Stdout, Stderr io.Writer
}

// request is a validated command invocation, parsed before resource acquisition.
type request struct {
	command, action, namespace, name, address string
	args                                      []string
	json                                      bool
	force                                     bool
	steps                                     int
	worker                                    app.WorkerOptions
	relay                                     outbox.RelayOptions
	reencrypt                                 outbox.ReencryptOptions
	olderThan                                 time.Duration
	limit                                     int
	timeout                                   time.Duration
}

// Run parses and executes a command. The caller owns signal cancellation and
// process exit codes. Help succeeds without invoking Factory.
func Run(ctx context.Context, args []string, options Options) (err error) {
	if options.Stdout == nil {
		options.Stdout = io.Discard
	}
	if options.Stderr == nil {
		options.Stderr = io.Discard
	}
	r, err := parse(args, options.Stdout, options.Stderr)
	if err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	if options.Factory == nil {
		return errors.New("console factory is required")
	}
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	a, err := options.Factory(ctx)
	if err != nil {
		return fmt.Errorf("bootstrap application: %w", err)
	}
	if a == nil {
		return errors.New("console factory returned nil application")
	}
	defer func() {
		// Active web handlers must retain access to injected dependencies.
		if errors.Is(err, web.ErrHandlersRunning) {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if a.Scheduler != nil {
			err = errors.Join(err, a.Scheduler.Shutdown())
		}
		if a.App != nil {
			err = errors.Join(err, a.App.Shutdown(cleanup))
		}
		if a.Close != nil {
			err = errors.Join(err, a.Close(cleanup))
		}
	}()
	if a.App == nil {
		return errors.New("console application is required")
	}
	if r.command == "serve" || r.command == "routes" {
		if a.Web == nil {
			return errors.New("web server factory is required")
		}
		var overrides []web.Option
		if r.address != "" {
			overrides = append(overrides, web.WithAddress(r.address))
		}
		site, e := a.Web(overrides...)
		if e != nil {
			return e
		}
		if site == nil {
			return errors.New("web server factory returned nil")
		}
		if r.command == "serve" {
			return site.Run(ctx)
		}
		if _, e = site.Handler(ctx); e != nil {
			return e
		}
		return output(options.Stdout, r.json, site.Routes())
	}
	if err = a.App.Setup(ctx); err != nil {
		return err
	}
	boot := (r.command == "outbox" && r.action == "relay") || r.command == "worker" || r.command == "schedule" || (r.command == "seed" && r.action == "run") || (r.command == "command" && r.action == "run")
	if r.command == "command" && r.action == "run" {
		for _, c := range a.App.Commands() {
			if c.Namespace == r.namespace && c.Item.Name() == r.name {
				if policy, ok := c.Item.(cmd.BootPolicy); ok {
					boot = policy.RequiresBoot()
				}
				break
			}
		}
	}
	if boot {
		if err = a.App.Boot(ctx); err != nil {
			return err
		}
	}
	switch r.command {
	case "migrate":
		switch r.action {
		case "status":
			state, e := a.App.MigrationState(ctx)
			if e != nil {
				return e
			}
			if r.namespace != "" {
				selected := state[:0]
				for _, s := range state {
					if s.Namespace == r.namespace {
						selected = append(selected, s)
					}
				}
				state = selected
			}
			return output(options.Stdout, r.json, state)
		case "up":
			if a.MigrateInfrastructure != nil {
				if e := a.MigrateInfrastructure(ctx); e != nil {
					return fmt.Errorf("migrate providers: %w", e)
				}
			}
			if r.namespace == "" {
				return a.App.MigrateAllUp(ctx)
			}
			ms := a.App.Migrations().GetNamespace(r.namespace)
			if len(ms) == 0 {
				return fmt.Errorf("no migrations in namespace %q", r.namespace)
			}
			return a.App.RunMigrationsUpTo(ctx, r.namespace, ms[len(ms)-1].Name())
		case "down":
			if r.namespace == "" {
				return a.App.MigrateAllDown(ctx)
			}
			return a.App.RunMigrationsDownTo(ctx, r.namespace, "")
		case "rollback":
			return a.App.RollbackSteps(ctx, r.namespace, r.steps)
		}
	case "seed":
		if r.action == "status" {
			state, e := a.App.SeederState(ctx)
			if e != nil {
				return e
			}
			if r.namespace != "" {
				selected := state[:0]
				for _, s := range state {
					if s.Namespace == r.namespace {
						selected = append(selected, s)
					}
				}
				state = selected
			}
			return output(options.Stdout, r.json, state)
		}
		if r.name != "" {
			return a.App.RunSeeder(ctx, r.namespace, r.name, r.force)
		}
		if r.namespace != "" {
			return a.App.RunSeedersForNamespace(ctx, r.namespace, r.force)
		}
		return a.App.SeedAll(ctx, r.force)
	case "outbox":
		store := a.App.Outbox()
		if store == nil {
			return outbox.ErrUnavailable
		}
		switch r.action {
		case "reencrypt":
			report, e := a.App.ReencryptOutbox(ctx, r.reencrypt)
			if writeErr := json.NewEncoder(options.Stdout).Encode(report); writeErr != nil {
				return errors.Join(e, writeErr)
			}
			return e
		case "relay":
			return a.App.RelayOutbox(ctx, r.relay)
		case "status":
			if r.name != "" {
				record, err := store.Lookup(ctx, r.name)
				if err != nil {
					return err
				}
				return output(options.Stdout, r.json, record)
			}
			stats, err := store.Stats(ctx)
			if err != nil {
				return err
			}
			return output(options.Stdout, r.json, stats)
		case "retry":
			if err := store.Retry(ctx, r.name); err != nil {
				return err
			}
			_, err := fmt.Fprintln(options.Stdout, "Retry scheduled:", r.name)
			return err
		case "prune":
			n, err := store.PruneSent(ctx, time.Now().Add(-r.olderThan), r.limit)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(options.Stdout, "Pruned:", n)
			return err
		}
	case "worker":
		return a.App.Worker(ctx, r.worker)
	case "command":
		if r.action == "list" {
			rows := make([]commandInfo, 0)
			for _, c := range a.App.Commands() {
				if r.namespace == "" || r.namespace == c.Namespace {
					rows = append(rows, commandInfo{c.Namespace, c.Item.Name()})
				}
			}
			return output(options.Stdout, r.json, rows)
		}
		result, e := a.App.RunCommand(ctx, r.namespace, r.name, r.args...)
		if e != nil {
			if _, safe := result.(cmd.PartialResult); safe {
				return errors.Join(e, json.NewEncoder(options.Stdout).Encode(result))
			}
			return e
		}
		if result == nil {
			return nil
		}
		return json.NewEncoder(options.Stdout).Encode(result)
	case "schedule":
		if a.Scheduler == nil {
			return app.ErrSchedulerUnavailable
		}
		if r.action == "list" {
			rows := make([]scheduleInfo, 0)
			for _, j := range a.App.ScheduledJobs() {
				rows = append(rows, scheduleInfo{j.ID().String(), j.Name(), j.Tags()})
			}
			return output(options.Stdout, r.json, rows)
		}
		a.Scheduler.Start()
		<-ctx.Done()
		return nil
	}
	return nil
}

// commandInfo is the detached public command listing row.
type (
	commandInfo struct {
		Namespace string
		Name      string
	}
	// scheduleInfo is a scheduler listing row without live job handles.
	scheduleInfo struct {
		ID   string
		Name string
		Tags []string
	}
)

// parse validates the entire invocation without invoking application code.
func parse(args []string, out, diagnostics io.Writer) (*request, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, "Commands: outbox [relay|status|retry|prune|reencrypt], serve, migrate [up|status|rollback|down], seed [run|status], worker, routes, command [list|run], schedule [list|run]")
		return nil, err
	}
	r := &request{command: args[0], steps: 1}
	args = args[1:]
	switch r.command {
	case "serve", "worker", "routes":
	case "migrate":
		r.action = "up"
	case "seed":
		r.action = "run"
	case "command", "schedule":
		r.action = "list"
	case "outbox":
		r.action = "status"
	default:
		return nil, fmt.Errorf("%w: unknown command %q", ErrUsage, r.command)
	}
	if r.action != "" && len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		r.action = args[0]
		args = args[1:]
	}
	valid := map[string][]string{"outbox": {"relay", "status", "retry", "prune", "reencrypt"}, "migrate": {"up", "status", "rollback", "down"}, "seed": {"run", "status"}, "command": {"list", "run"}, "schedule": {"list", "run"}}
	if choices, ok := valid[r.command]; ok {
		found := false
		for _, v := range choices {
			found = found || v == r.action
		}
		if !found {
			return nil, fmt.Errorf("%w: unknown %s action %q", ErrUsage, r.command, r.action)
		}
	}
	if r.command == "command" && r.action == "run" {
		if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
			_, err := fmt.Fprintln(out, "command run <name> [--namespace owner] -- [arguments]")
			return nil, err
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("%w: command name required", ErrUsage)
		}
		r.name = args[0]
		args = args[1:]
	}
	f := flag.NewFlagSet(r.command, flag.ContinueOnError)
	f.SetOutput(diagnostics)
	if r.command == "serve" {
		f.StringVar(&r.address, "addr", "", "HTTP listen address override")
	}
	if r.command == "outbox" {
		if r.action == "reencrypt" {
			f.BoolVar(&r.reencrypt.DryRun, "dry-run", false, "report without writes")
			f.IntVar(&r.reencrypt.BatchSize, "batch-size", 100, "records per batch (1-1000)")
			r.timeout = 2 * time.Minute
		}
		if r.action == "status" {
			f.StringVar(&r.name, "id", "", "record ID")
		}
		if r.action == "relay" {
			f.IntVar(&r.relay.Concurrency, "concurrency", 1, "concurrent consumers")
			f.DurationVar(&r.relay.PublishTimeout, "publish-timeout", 10*time.Second, "publish timeout")
			f.DurationVar(&r.relay.StorageTimeout, "storage-timeout", 5*time.Second, "SQL timeout")
			f.DurationVar(&r.relay.LeaseDuration, "lease-duration", 30*time.Second, "claim lease")
		}
		if r.action == "prune" {
			f.DurationVar(&r.olderThan, "older-than", 168*time.Hour, "sent record retention")
			f.IntVar(&r.limit, "limit", 256, "maximum deletions")
			f.BoolVar(&r.force, "force", false, "confirm sent-record deletion")
		}
	}
	f.DurationVar(&r.timeout, "timeout", r.timeout, "overall execution deadline (zero disables)")
	if r.command == "migrate" || r.command == "seed" || r.command == "command" {
		f.StringVar(&r.namespace, "namespace", "", "registration namespace")
	}
	if r.command == "routes" || r.action == "status" || r.action == "list" {
		f.BoolVar(&r.json, "json", false, "emit JSON")
	}
	if r.command == "seed" && r.action == "run" {
		f.StringVar(&r.name, "name", "", "single seeder name")
		f.BoolVar(&r.force, "force", false, "rerun completed seeders")
	}
	if r.command == "migrate" && r.action == "rollback" {
		f.IntVar(&r.steps, "steps", 1, "number of migrations to revert")
	}
	if r.command == "worker" {
		f.StringVar(&r.worker.QueueName, "queue", "", "queue name (required)")
		f.IntVar(&r.worker.Concurrency, "concurrency", 1, "concurrent consumers")
		f.DurationVar(&r.worker.JobTimeout, "job-timeout", time.Minute, "handler timeout")
		f.DurationVar(&r.worker.SettlementTimeout, "settlement-timeout", 5*time.Second, "settlement timeout")
	}
	if e := f.Parse(args); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrUsage, e)
	}
	r.args = f.Args()
	if r.command == "outbox" {
		if r.action == "reencrypt" && (r.reencrypt.BatchSize < 1 || r.reencrypt.BatchSize > 1000) {
			return nil, fmt.Errorf("%w: batch size must be 1-1000", ErrUsage)
		}
		if r.action == "retry" {
			if len(r.args) != 1 || r.args[0] == "" {
				return nil, fmt.Errorf("%w: retry requires one ID", ErrUsage)
			}
			r.name = r.args[0]
			r.args = nil
		}
		if r.action == "prune" && (!r.force || r.limit <= 0 || r.olderThan <= 0) {
			return nil, fmt.Errorf("%w: positive pruning limits and --force required", ErrUsage)
		}
		if r.action == "relay" && (r.relay.Concurrency <= 0 || r.relay.PublishTimeout <= 0 || r.relay.StorageTimeout <= 0 || r.relay.LeaseDuration <= r.relay.PublishTimeout || (r.relay.LeaseDuration-r.relay.PublishTimeout)/2 <= r.relay.StorageTimeout) {
			return nil, fmt.Errorf("%w: invalid relay budgets", ErrUsage)
		}
	}
	if len(r.args) > 0 && (r.command != "command" || r.action != "run") {
		return nil, fmt.Errorf("%w: unexpected positional arguments", ErrUsage)
	}
	if r.timeout < 0 || r.steps <= 0 {
		return nil, fmt.Errorf("%w: timeouts must be nonnegative and steps positive", ErrUsage)
	}
	if r.command == "worker" && (r.worker.QueueName == "" || r.worker.Concurrency <= 0 || r.worker.JobTimeout <= 0 || r.worker.SettlementTimeout <= 0) {
		return nil, fmt.Errorf("%w: queue and positive worker limits required", ErrUsage)
	}
	if (r.command == "command" && r.action == "run") || r.name != "" || r.action == "rollback" {
		if r.namespace == "" {
			r.namespace = "owner"
		}
	}
	return r, nil
}

// output renders stable JSON or a human-readable table from supported snapshots.
func output(w io.Writer, asJSON bool, value any) error {
	if asJSON {
		return json.NewEncoder(w).Encode(value)
	}
	var buffer bytes.Buffer
	t := tabwriter.NewWriter(&buffer, 0, 4, 2, ' ', 0)
	switch rows := value.(type) {
	case outbox.Record:
		_, _ = fmt.Fprintln(t, "ID\tSTATE\tATTEMPTS\tREASON")
		_, _ = fmt.Fprintf(t, "%s\t%s\t%d\t%s\n", rows.ID, rows.State, rows.Attempts, rows.Reason)
	case outbox.Stats:
		_, _ = fmt.Fprintln(t, "PENDING\tLEASED\tBLOCKED\tSENT\tOLDEST UNSENT")
		_, _ = fmt.Fprintf(t, "%d\t%d\t%d\t%d\t%v\n", rows.Pending, rows.Leased, rows.Blocked, rows.Sent, rows.OldestPending)
	case []web.RouteInfo:
		_, _ = fmt.Fprintln(t, "METHOD\tPATH\tNAME\tSOURCE\tAPI")
		for _, r := range rows {
			_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%t\n", r.Method, r.Path, r.Name, r.Source, r.API)
		}
	case []commandInfo:
		_, _ = fmt.Fprintln(t, "NAMESPACE\tNAME")
		for _, r := range rows {
			_, _ = fmt.Fprintf(t, "%s\t%s\n", r.Namespace, r.Name)
		}
	case []scheduleInfo:
		_, _ = fmt.Fprintln(t, "ID\tNAME\tTAGS")
		for _, r := range rows {
			_, _ = fmt.Fprintf(t, "%s\t%s\t%v\n", r.ID, r.Name, r.Tags)
		}
	case []*app.NamespaceMigrationState:
		_, _ = fmt.Fprintln(t, "NAMESPACE\tNAME\tAPPLIED\tTIMESTAMP")
		for _, ns := range rows {
			for _, r := range ns.Statuses {
				_, _ = fmt.Fprintf(t, "%s\t%s\t%t\t%v\n", r.Namespace, r.Name, r.Applied, r.AppliedAt)
			}
		}
	case []*app.NamespaceSeederState:
		_, _ = fmt.Fprintln(t, "NAMESPACE\tNAME\tHAS RUN\tRAN AT")
		for _, ns := range rows {
			for _, r := range ns.Statuses {
				_, _ = fmt.Fprintf(t, "%s\t%s\t%t\t%v\n", r.Namespace, r.Name, r.HasRun, r.RanAt)
			}
		}
	default:
		return fmt.Errorf("unsupported console output %T", value)
	}
	if err := t.Flush(); err != nil {
		return err
	}
	_, err := w.Write(buffer.Bytes())
	return err
}
