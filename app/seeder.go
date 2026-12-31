package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/go-hypercube/go-hypercube/event"
	"github.com/go-hypercube/go-hypercube/internal/observation"
	"github.com/go-hypercube/go-hypercube/namespaced"
	"github.com/go-hypercube/go-hypercube/observe"
	"github.com/go-hypercube/go-hypercube/seeder"
	"github.com/google/uuid"
)

// ErrSeederRunning indicates that another run holds the database claim for this key.
var ErrSeederRunning = errors.New("seeder already claimed")

// Seeders returns all seeders registered with the app across every
// namespace (both framework-owned and plugin-owned), in registration
// order.
func (app *App) Seeders() namespaced.NamespacedSlice[seeder.Seeder] {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return snapshotEntries(app.seeders)
}

// RegisterSeeder registers seeders under the framework's own reserved
// namespace (frameworkDevNamespace), as opposed to a plugin's
// namespace.
func (app *App) RegisterSeeder(seeders ...seeder.Seeder) error {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if err := app.registrationErrorLocked(); err != nil {
		return err
	}
	return app.registerSeederForNamespace(hostAppNamespace, seeders...)
}

// registerSeederForNamespace wraps each of seeders in a
// seeder.Namespaced under namespace and adds them to app.seeders.
//
// If a seeder with the same (namespace, Name()) is already registered,
// the existing entry is replaced in place rather than appended
// alongside it — the new registration wins, and app.seeders never ends
// up holding two entries for the same (namespace, name) pair. This
// matters both for correctness of GetSeeder/GetNamespace lookups (which
// would otherwise silently return whichever entry happens to come
// first) and so RunSeedersForNamespace/SeedAll don't run the same
// logical seeder twice under one name.
func (app *App) registerSeederForNamespace(namespace string, seeders ...seeder.Seeder) error {
	if err := validateRegistrations("seeder", seeders); err != nil {
		return err
	}
	if len(seeders) > 0 {
		if err := app.requireDatabase(fmt.Sprintf("register seeders for namespace %q", namespace)); err != nil {
			return err
		}
	}
	for _, s := range seeders {
		if err := app.dbStore().ValidateSeederKey(namespace, s.Name()); err != nil {
			return err
		}
	}
	for _, s := range seeders {
		namespaced := seeder.NewNamespaced(namespace, s)

		replaced := false
		for i, existing := range app.seeders {
			if existing.Namespace == namespace && existing.Item.Name() == s.Name() {
				app.seeders[i] = namespaced
				replaced = true
				break
			}
		}
		if !replaced {
			app.seeders = append(app.seeders, namespaced)
		}
	}
	return nil
}

// ensureSeedersTable creates the seeder tracking table if it does not
// already exist. Safe to call repeatedly.
func (app *App) ensureSeedersTable(ctx context.Context) error {
	return app.dbStore().EnsureSeedersTable(ctx)
}

// hasSeederRunRecord reports whether the seeder (namespace, name) has already been
// recorded as run.
func (app *App) hasSeederRunRecord(ctx context.Context, namespace, name string) (bool, error) {
	return app.dbStore().HasSeederRunRecord(ctx, namespace, name)
}

// recordSeederRun records a completed seeder run without executing the seeder.
func (app *App) recordSeederRun(ctx context.Context, namespace, name string) error {
	return app.dbStore().RecordSeederRun(ctx, namespace, name)
}

// deleteSeederRunRecord removes a completed seeder history record.
// It does not delete any data created by the seeder.
func (app *App) deleteSeederRunRecord(ctx context.Context, namespace, name string) error {
	return app.dbStore().DeleteSeederRunRecord(ctx, namespace, name)
}

// RunSeeder runs the seeder registered under namespace with the given
// name.
//
// If the seeder has already run and force is false, RunSeeder is a
// no-op and returns nil. If force is true, the seeder runs regardless
// of prior state, and its run record is refreshed (cleared, then
// re-recorded) rather than skipped or duplicated.
//
// A concurrent run of the same key returns ErrSeederRunning. A failed forced
// rerun preserves its earlier success, so retry it with force=true.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) RunSeeder(ctx context.Context, namespace, name string, force bool) error {
	if err := app.executionError(); err != nil {
		return err
	}
	if err := app.requireDatabase("RunSeeder"); err != nil {
		return err
	}
	s, ok := app.Seeders().Get(namespace, name)
	if !ok {
		return fmt.Errorf("seeder %q not found in namespace %q", name, namespace)
	}
	return app.runSeeder(ctx, namespace, s, force)
}

// runSeeder observes execution through claim release and history bookkeeping.
func (app *App) runSeeder(ctx context.Context, namespace string, s seeder.Seeder, force bool) (err error) {
	action := observation.BeginInstrumented(ctx, app.eventClient(namespace), app.instrumentation, observe.Operation{Component: "seeder", Name: s.Name(), Kind: observe.KindInternal, Namespace: namespace}, "run", func(op event.Operation) any {
		return seeder.Event{Operation: op, Namespace: namespace, Name: s.Name(), Force: force}
	})
	ctx = action.Context(ctx)
	defer action.End(ctx, &err)
	if err := app.executionError(); err != nil {
		return err
	}
	if err := app.ensureSeedersTable(ctx); err != nil {
		return fmt.Errorf("ensure seeders table: %w", err)
	}

	name := s.Name()
	token, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("generate seeder claim token: %w", err)
	}
	store := app.dbStore()
	claimed, err := store.ClaimSeeder(ctx, namespace, name, token.String())
	if err != nil {
		return fmt.Errorf("claim seeder %q/%q: %w", namespace, name, err)
	}
	if !claimed {
		return fmt.Errorf("%q/%q: %w", namespace, name, ErrSeederRunning)
	}
	// Once the callback has succeeded, an ambiguous history write must not
	// release another runner to repeat its effects.
	releaseClaim := true
	defer func() {
		if !releaseClaim {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if releaseErr := store.ReleaseSeeder(cleanup, namespace, name, token.String()); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("release seeder claim %q/%q: %w", namespace, name, releaseErr))
		}
	}()

	if !force {
		ran, err := app.hasSeederRunRecord(ctx, namespace, name)
		if err != nil {
			return fmt.Errorf("check run state of %q: %w", name, err)
		}
		if ran {
			action.Skip()
			return nil
		}
	}

	if err := s.Run(ctx, seeder.NewAppForSeeder(
		&seeder.Options{
			Seeder:          s,
			Events:          app.eventClient(namespace),
			Database:        app.database,
			DatabaseDialect: app.Dialect(),
			Cache:           app.cache,
			Logger:          app.logger.With("namespace", namespace, "seeder", s.Name()),
			Container:       app.services,
			Storage:         app.storage,
		})); err != nil {
		return fmt.Errorf("run seeder %q/%q: %w", namespace, name, err)
	}

	// A successful callback may already have committed its effects.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if force {
		err = store.ReplaceSeederRunRecord(finish, namespace, name)
	} else {
		err = store.RecordSeederRun(finish, namespace, name)
	}
	if err != nil {
		releaseClaim = false
		return fmt.Errorf("record run for %q/%q (claim retained): %w", namespace, name, err)
	}
	return nil
}

// RunSeedersForNamespace runs every seeder registered under namespace,
// in Name order. Seeders that have already run are skipped unless
// force is true, in which case every seeder in the namespace re-runs
// regardless of prior state.
//
// Returns the first error encountered from RunSeeder; seeders before
// the failure remain in their newly-run state.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) RunSeedersForNamespace(ctx context.Context, namespace string, force bool) error {
	if err := app.executionError(); err != nil {
		return err
	}
	if err := app.requireDatabase("RunSeedersForNamespace"); err != nil {
		return err
	}
	return app.runSeeders(ctx, namespace, app.Seeders().GetNamespace(namespace), force)
}

func (app *App) runSeeders(ctx context.Context, namespace string, seeders []seeder.Seeder, force bool) error {
	for _, s := range seeders {
		if err := app.runSeeder(ctx, namespace, s, force); err != nil {
			return err
		}
	}
	return nil
}

// SeedAll runs every registered seeder across every namespace.
//
// Order matters here, mirroring MigrateAllUp: plugin namespaces are
// seeded first, in the exact order app.plugins is already sorted into
// by initPlugins (dependency order). Any remaining namespaces (for
// example frameworkDevNamespace) are seeded afterward, in sorted order.
//
// If force is false, seeders that have already run are skipped. If
// force is true, every seeder in every namespace re-runs.
//
// SeedAll must be called after Setup(); it returns an error if Setup()
// has not run yet.
//
// Returns the first error encountered; namespaces seeded so far remain
// in their newly-run state.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) SeedAll(ctx context.Context, force bool) error {
	if err := app.executionError(); err != nil {
		return err
	}
	if !app.isSetup() {
		return fmt.Errorf("cannot seed before setting up the framework; did you forget to call Setup()")
	}
	if err := app.requireDatabase("SeedAll"); err != nil {
		return err
	}

	groups, namespaces := app.groupedSeeders()
	for _, namespace := range namespaces {
		if err := app.runSeeders(ctx, namespace, groups[namespace], force); err != nil {
			return err
		}
	}
	return nil
}

// SeederStatus describes a single registered seeder's status within
// its namespace: whether it has run, and when.
type SeederStatus struct {
	Namespace string
	Name      string
	HasRun    bool
	RanAt     *time.Time // nil if HasRun is false
}

// NamespaceSeederState summarizes the seeding state of a single
// namespace: every registered seeder (in ascending Name order) along
// with its run status, plus a count of how many are still pending.
//
// Unlike NamespaceMigrationState, there is no single "Current" seeder
// name — seeders aren't a linear, sequentially-applied history the way
// migrations are, so any subset can be run independently or re-run via
// force.
type NamespaceSeederState struct {
	Namespace string
	Pending   int // count of registered seeders not yet run
	Statuses  []SeederStatus
}

// SeederState returns the current run state of every namespace that
// has at least one registered seeder, ordered the same way SeedAll
// orders namespaces: plugin namespaces first (in app.plugins'
// dependency order), then any remaining namespaces (e.g.
// hostAppNamespace) in sorted order.
//
// SeederState reads the tracking table directly rather than calling
// hasSeederRunRecord per seeder, so it reflects the database's current state in a
// single query per namespace even for namespaces with many seeders.
//
// Before the first run all registered seeders are pending. Reading state
// requires no schema changes.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) SeederState(ctx context.Context) ([]*NamespaceSeederState, error) {
	if err := app.executionError(); err != nil {
		return nil, err
	}
	if err := app.requireDatabase("SeederState"); err != nil {
		return nil, err
	}
	groups, orderedNamespaces := app.groupedSeeders()
	result := make([]*NamespaceSeederState, 0, len(orderedNamespaces))

	for _, namespace := range orderedNamespaces {
		state, err := app.namespaceSeederState(ctx, namespace, groups[namespace])
		if err != nil {
			return nil, fmt.Errorf("get seeder state for namespace %q: %w", namespace, err)
		}
		result = append(result, state)
	}
	return result, nil
}

// namespaceSeederState builds the NamespaceSeederState for a single
// namespace by fetching all run (name -> run_at) pairs in one query,
// then walking the namespace's registered seeders in order.
func (app *App) namespaceSeederState(ctx context.Context, namespace string, ordered []seeder.Seeder) (*NamespaceSeederState, error) {
	runTimes, err := app.seederRunTimes(ctx, namespace)
	if err != nil {
		return nil, err
	}

	state := &NamespaceSeederState{
		Namespace: namespace,
		Statuses:  make([]SeederStatus, 0, len(ordered)),
	}

	for _, s := range ordered {
		ranAt, ok := runTimes[s.Name()]
		status := SeederStatus{
			Namespace: namespace,
			Name:      s.Name(),
			HasRun:    ok,
		}
		if ok {
			t := ranAt
			status.RanAt = &t
		} else {
			state.Pending++
		}
		state.Statuses = append(state.Statuses, status)
	}
	return state, nil
}

// seederRunTimes returns a map of seeder name -> run_at for every
// seeder currently recorded as run under namespace.
func (app *App) seederRunTimes(ctx context.Context, namespace string) (map[string]time.Time, error) {
	return app.dbStore().SeederRunTimes(ctx, namespace)
}

// groupedSeeders snapshots registrations and plugin order together, before any
// database calls or seeder callbacks. Remaining namespaces follow in name order.
func (app *App) groupedSeeders() (map[string][]seeder.Seeder, []string) {
	app.stateMu.Lock()
	registry := slices.Clone(app.seeders)
	plugins := slices.Clone(app.plugins)
	app.stateMu.Unlock()

	groups := registry.GroupByNamespace()
	ordered := make([]string, 0, len(groups))
	seen := make(map[string]bool, len(plugins))
	for _, p := range plugins {
		namespace := p.Name()
		if len(groups[namespace]) > 0 {
			ordered = append(ordered, namespace)
			seen[namespace] = true
		}
	}
	for _, namespace := range registry.Namespaces() {
		if !seen[namespace] {
			ordered = append(ordered, namespace)
		}
	}
	return groups, ordered
}
