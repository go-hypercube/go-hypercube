package health

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-hypercube/go-hypercube/cache"
	"github.com/stretchr/testify/require"
)

// probeCache permits only Has; other operations panic through the nil embedding.
type probeCache struct {
	// Cache supplies unsupported operations.
	cache.Cache
	// err scripts read failure.
	err error
	// exists scripts the key's presence.
	exists bool
}

// Has records the non-mutating connectivity request.
func (p *probeCache) Has(ctx context.Context, key string) (bool, error) {
	if key != "__hypercube_health__" {
		panic("unexpected key")
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return p.exists, p.err
}

// TestSQLCheck verifies explicit pings without statements or resource ownership.
func TestSQLCheck(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	require.NoError(t, err)
	defer func() { mock.ExpectClose(); require.NoError(t, db.Close()) }()
	check, err := SQL("db", db)
	require.NoError(t, err)
	r, err := New(Options{Checks: []Check{check}})
	require.NoError(t, err)
	mock.ExpectPing()
	require.Equal(t, Healthy, r.Check(t.Context()).Status)
	mock.ExpectPing().WillReturnError(errors.New("SECRET"))
	require.Equal(t, Unavailable, r.Check(t.Context()).Status)
	require.NoError(t, mock.ExpectationsWereMet())
	_, err = SQL("db", nil)
	require.ErrorIs(t, err, ErrInvalidOptions)
}

// TestCacheCheck checks missing keys, failures and typed nil rejection.
func TestCacheCheck(t *testing.T) {
	for _, exists := range []bool{false, true} {
		p := &probeCache{exists: exists}
		c, err := Cache("cache", p)
		require.NoError(t, err)
		r, err := New(Options{Checks: []Check{c}})
		require.NoError(t, err)
		require.Equal(t, Healthy, r.Check(t.Context()).Status)
		p.err = errors.New("SECRET")
		require.Equal(t, Unavailable, r.Check(t.Context()).Status)
	}
	var p *probeCache
	for _, store := range []cache.Cache{nil, p} {
		_, err := Cache("cache", store)
		require.ErrorIs(t, err, ErrInvalidOptions)
	}
}
