package app

import (
	"cmp"
	"context"
	"embed"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-hypercube/go-hypercube/internal/dbstore"

	"github.com/go-hypercube/go-hypercube/migration"
	"github.com/go-hypercube/go-hypercube/namespaced"
)

// Migrations returns all migrations registered with the app across every
// namespace (both framework-owned and plugin-owned), in registration
// order. Use migration.NamespacedSlice's own helpers (GetNamespace,
// GroupByNamespace, Namespaces, etc.) to filter or group the result.
func (app *App) Migrations() namespaced.NamespacedSlice[*migration.Migration] {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	result := snapshotEntries(app.migrations)
	for _, entry := range result {
		entry.Item = cloneMigration(entry.Item)
	}
	return result
}

// migrationRegistry snapshots the slice under the registration lock. Its entries
// are immutable after registration, so migration SQL can run without the lock.
func (app *App) migrationRegistry() namespaced.NamespacedSlice[*migration.Migration] {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	return slices.Clone(app.migrations)
}

// RegisterMigration registers migrations under the framework's own
// reserved namespace (frameworkDevNamespace), as opposed to a plugin's
// namespace. It is a thin wrapper around registerMigrationForNamespace
// for framework-owned migrations rather than ones contributed by a
// plugin.
func (app *App) RegisterMigration(migrations ...*migration.Migration) error {
	app.stateMu.Lock()
	defer app.stateMu.Unlock()
	if err := app.registrationErrorLocked(); err != nil {
		return err
	}
	return app.registerMigrationForNamespace(hostAppNamespace, migrations...)
}

// RegisterMigrationFromFs reads every *.sql migration file at the root
// of the given embed.FS (see migration.ExtractFromEmbedFs for file
// naming and section-marker requirements), parses them into
// *migration.Migration values, and registers them under the framework's
// own namespace via RegisterMigration.
//
// Returns an error if the embedded filesystem cannot be read or any
// migration file fails to parse.
func (app *App) RegisterMigrationFromFs(files embed.FS) error {
	app.stateMu.Lock()
	err := app.registrationErrorLocked()
	app.stateMu.Unlock()
	if err != nil {
		return err
	}
	if err := app.requireDatabase("register migrations from filesystem"); err != nil {
		return err
	}
	migrationFiles, err := migration.ExtractFromEmbedFs(files, app.dialect)
	if err != nil {
		return err
	}
	return app.RegisterMigration(migrationFiles...)
}

// registerMigrationForNamespace wraps each of migrations in a
// migration.Namespaced under namespace and appends them to
// app.migrations.
//
// Unlike registerCommandForNamespace/registerSeederForNamespace,
// duplicate (namespace, Name()) pairs are rejected rather than
// silently overridden: migrations are meant to represent an immutable,
// ordered history of schema changes, so a second migration reusing an
// already-registered name is far more likely to be a bug (e.g. two
// plugins independently picking "0001_init", or a plugin update
// changing what an already-applied migration name means) than an
// intentional replacement.
//
// A name collision is rejected whether it's against a migration
// already registered in a prior call, or against another migration
// within this same call — registering none of the given migrations if
// any collision of either kind is found.
func (app *App) registerMigrationForNamespace(namespace string, migrations ...*migration.Migration) error {
	if err := validateRegistrations("migration", migrations); err != nil {
		return err
	}
	if len(migrations) > 0 {
		if err := app.requireDatabase(fmt.Sprintf("register migrations for namespace %q", namespace)); err != nil {
			return err
		}
	}
	seenInBatch := make(map[string]struct{}, len(migrations))
	for _, m := range migrations {
		if err := app.dbStore().ValidateMigrationKey(namespace, m.MigrationName); err != nil {
			return err
		}
		if app.migrations.Contains(namespace, m.MigrationName) {
			return fmt.Errorf("migration %q is already registered in namespace %q", m.MigrationName, namespace)
		}
		if _, dup := seenInBatch[m.MigrationName]; dup {
			return fmt.Errorf("migration %q appears more than once in this registration call for namespace %q", m.MigrationName, namespace)
		}
		seenInBatch[m.MigrationName] = struct{}{}
	}

	namespacedMigrations := make([]*namespaced.Namespaced[*migration.Migration], len(migrations))
	for i, m := range migrations {
		namespacedMigrations[i] = migration.NewNamespaced(namespace, cloneMigration(m))
	}
	app.migrations = append(app.migrations, namespacedMigrations...)
	return nil
}

// ensureMigrationsTable creates the tracking table if it does not
// already exist. Safe to call repeatedly.
func (app *App) ensureMigrationsTable(ctx context.Context) error {
	return app.dbStore().EnsureMigrationsTable(ctx)
}

// isMigrationApplied reports whether the migration (namespace, name) has already
// been recorded as applied.
func (app *App) isMigrationApplied(ctx context.Context, namespace, name string) (bool, error) {
	return app.dbStore().IsMigrationApplied(ctx, namespace, name)
}

// recordAppliedMigration records that (namespace, name) has been applied.
func (app *App) recordAppliedMigration(ctx context.Context, namespace, name string) error {
	return app.dbStore().RecordAppliedMigration(ctx, namespace, name)
}

// deleteAppliedMigrationRecord removes the applied record for (namespace, name).
func (app *App) deleteAppliedMigrationRecord(ctx context.Context, namespace, name string) error {
	return app.dbStore().DeleteAppliedMigrationRecord(ctx, namespace, name)
}

// RunMigrationsUpTo applies, in ascending Name order, every not-yet-applied
// migration registered under namespace up to and including the migration
// named target. Already-applied migrations are skipped. Each migration's
// Up statements run inside its own transaction, and is recorded as
// applied only if that transaction commits successfully.
//
// Returns an error if namespace has no migration named target, or if
// applying any migration along the way fails — in which case migrations
// before the failure remain applied and the caller should inspect the
// error to decide whether to retry or roll back manually.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) RunMigrationsUpTo(ctx context.Context, namespace, target string) (err error) {
	ctx, batch := app.beginMigrationBatch(ctx, "RunMigrationsUpTo", namespace, "up", target)
	defer batch.End(context.WithValue(ctx, migrationBatchKey{}, nil), &err)
	if err := app.executionError(); err != nil {
		return err
	}
	if err := app.requireDatabase("RunMigrationsUpTo"); err != nil {
		return err
	}
	ordered := app.migrationRegistry().GetNamespace(namespace)
	if err := app.ensureMigrationsTable(ctx); err != nil {
		return fmt.Errorf("ensure migrations table: %w", err)
	}

	targetIdx := indexOfMigration(ordered, target)
	if targetIdx == -1 {
		return fmt.Errorf("migration %q not found in namespace %q", target, namespace)
	}

	for _, m := range ordered[:targetIdx+1] {
		applied, err := app.isMigrationApplied(ctx, namespace, m.MigrationName)
		if err != nil {
			return fmt.Errorf("check applied state of %q: %w", m.MigrationName, err)
		}
		if applied {
			continue
		}

		if err := app.runMigration(ctx, namespace, m, "up"); err != nil {
			return fmt.Errorf("apply %q/%q: %w", namespace, m.MigrationName, err)
		}
	}
	return nil
}

// RunMigrationsDownTo reverts, in descending Name order, every applied
// migration registered under namespace that comes *after* target, so
// that target becomes the highest applied migration name in namespace.
// Migrations at or before target, and migrations that were never
// applied, are left untouched.
//
// Pass an empty target to revert every applied migration in namespace.
//
// Returns an error if namespace has a non-empty target that doesn't
// name a registered and applied migration, if a selected history entry is
// unregistered, or if reverting any migration fails —
// in which case migrations before the failure remain reverted and the
// caller should inspect the error before retrying.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) RunMigrationsDownTo(ctx context.Context, namespace, target string) (err error) {
	ctx, batch := app.beginMigrationBatch(ctx, "RunMigrationsDownTo", namespace, "down", target)
	defer batch.End(context.WithValue(ctx, migrationBatchKey{}, nil), &err)
	if err := app.executionError(); err != nil {
		return err
	}
	if err := app.requireDatabase("RunMigrationsDownTo"); err != nil {
		return err
	}
	registry := app.migrationRegistry()
	if err := app.ensureMigrationsTable(ctx); err != nil {
		return fmt.Errorf("ensure migrations table: %w", err)
	}
	if target != "" && !registry.Contains(namespace, target) {
		return fmt.Errorf("migration %q not found in namespace %q", target, namespace)
	}
	applied, err := app.appliedMigrations(ctx, namespace)
	if err != nil {
		return fmt.Errorf("read applied state for namespace %q: %w", namespace, err)
	}
	if target != "" {
		if !slices.ContainsFunc(applied, func(entry *dbstore.MigrationEntry) bool { return entry.Name == target }) {
			return fmt.Errorf("migration %q is not applied in namespace %q", target, namespace)
		}
		applied = slices.DeleteFunc(applied, func(entry *dbstore.MigrationEntry) bool { return entry.Name <= target })
	}
	slices.SortFunc(applied, func(a, b *dbstore.MigrationEntry) int { return strings.Compare(b.Name, a.Name) })
	return app.revertApplied(ctx, registry, applied)
}

// indexOfMigration returns the index of the migration named name within
// ordered, or -1 if not present.
func indexOfMigration(ordered []*migration.Migration, migrationName string) int {
	for i, m := range ordered {
		if m.MigrationName == migrationName {
			return i
		}
	}
	return -1
}

// MigrateAllUp brings every namespace's migrations fully up to date
// (applies every not-yet-applied migration, in Name order).
//
// Order matters here: plugin namespaces are migrated first, in the
// exact order app.plugins is already sorted into by initPlugins (i.e.
// plugin dependency order — a plugin's migrations run only after every
// plugin it depends on has had its own migrations applied). Any
// remaining namespaces present in app.migrations that do not belong to
// a currently-registered plugin (for example frameworkDevNamespace, or
// leftover namespaces from a plugin that was later removed) are
// migrated afterward, in a deterministic (sorted) order.
//
// MigrateAllUp must be called after Setup() so that app.plugins is
// already dependency-ordered; it returns an error if Setup() has not
// run yet.
//
// Returns the first error encountered from RunMigrationsUpTo, leaving
// namespaces migrated so far in their newly-applied state.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) MigrateAllUp(ctx context.Context) (err error) {
	ctx, batch := app.beginMigrationBatch(ctx, "MigrateAllUp", "", "up", "")
	defer batch.End(context.WithValue(ctx, migrationBatchKey{}, nil), &err)
	if err := app.executionError(); err != nil {
		return err
	}
	if !app.isSetup() {
		return fmt.Errorf("cannot migrate before setting up the framework; did you forget to call Setup()")
	}
	if err := app.requireDatabase("MigrateAllUp"); err != nil {
		return err
	}

	migrated := make(map[string]struct{}, len(app.plugins))

	// Plugins first, in their already-resolved dependency order.
	for _, p := range app.plugins {
		namespace := p.Name()
		if err := app.migrateNamespaceUpToLatest(ctx, namespace); err != nil {
			return err
		}
		migrated[namespace] = struct{}{}
	}

	// Then any remaining namespaces (e.g. frameworkDevNamespace) that
	// aren't tied to a currently-registered plugin, in sorted order for
	// determinism.
	for _, namespace := range app.migrations.Namespaces() {
		if _, done := migrated[namespace]; done {
			continue
		}
		if err := app.migrateNamespaceUpToLatest(ctx, namespace); err != nil {
			return err
		}
	}
	return nil
}

// migrateNamespaceUpToLatest applies every not-yet-applied migration in
// namespace, up to the newest one registered. It is a no-op if
// namespace has no registered migrations.
func (app *App) migrateNamespaceUpToLatest(ctx context.Context, namespace string) error {
	ordered := app.migrations.GetNamespace(namespace)
	if len(ordered) == 0 {
		return nil
	}
	latest := ordered[len(ordered)-1].MigrationName
	return app.RunMigrationsUpTo(ctx, namespace, latest)
}

// MigrateAllDown reverts every applied migration across every
// namespace — a full teardown, the mirror image of MigrateAllUp.
//
// Order matters here, and it is the exact reverse of MigrateAllUp:
// non-plugin namespaces (e.g. hostAppNamespace) are torn down first,
// then plugin namespaces are torn down in reverse dependency order
// (dependents before their dependencies) — so if plugin B depends on
// plugin A, B's migrations are reverted before A's. This mirrors how a
// real teardown must work: you cannot safely drop what a dependent
// still relies on.
//
// MigrateAllDown must be called after Setup(); it returns an error if
// Setup() has not run yet.
//
// A missing registration anywhere in history aborts teardown before the first
// rollback. An execution error leaves earlier successful rollbacks committed.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) MigrateAllDown(ctx context.Context) (err error) {
	ctx, batch := app.beginMigrationBatch(ctx, "MigrateAllDown", "", "down", "")
	defer batch.End(context.WithValue(ctx, migrationBatchKey{}, nil), &err)
	if err := app.executionError(); err != nil {
		return err
	}
	if !app.isSetup() {
		return fmt.Errorf("cannot migrate before setting up the framework; did you forget to call Setup()")
	}
	if err := app.requireDatabase("MigrateAllDown"); err != nil {
		return err
	}

	if err := app.ensureMigrationsTable(ctx); err != nil {
		return fmt.Errorf("ensure migrations table: %w", err)
	}
	applied, err := app.dbStore().AppliedMigrations(ctx, nil)
	if err != nil {
		return fmt.Errorf("read applied migrations: %w", err)
	}

	// Non-plugin namespaces rank first. Dependents rank before their plugins.
	rank := make(map[string]int, len(app.plugins))
	for i, p := range app.plugins {
		rank[p.Name()] = len(app.plugins) - i
	}
	slices.SortFunc(applied, func(a, b *dbstore.MigrationEntry) int {
		return cmp.Or(cmp.Compare(rank[a.Namespace], rank[b.Namespace]),
			strings.Compare(a.Namespace, b.Namespace), strings.Compare(b.Name, a.Name))
	})
	return app.revertApplied(ctx, app.migrations, applied)
}

// RollbackSteps reverts up to steps migrations in descending application-time
// order, with descending name as a deterministic tie-breaker. Missing registered
// migrations are rejected before any selected migration is reverted.
// Each migration and its history deletion share a transaction. Nonpositive
// steps do nothing. Databases with implicit DDL commits cannot provide atomic DDL.
// Call App.AppliedMigrations to inspect the currently applied migrations before
// choosing how many steps to roll back; the most recently applied appear first.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) RollbackSteps(ctx context.Context, namespace string, steps int) (err error) {
	ctx, batch := app.beginMigrationBatch(ctx, "RollbackSteps", namespace, "down", "")
	defer batch.End(context.WithValue(ctx, migrationBatchKey{}, nil), &err)
	if err := app.executionError(); err != nil {
		return err
	}
	if steps <= 0 {
		return nil
	}
	if err := app.requireDatabase("RollbackSteps"); err != nil {
		return err
	}

	registry := app.migrationRegistry()
	if err := app.ensureMigrationsTable(ctx); err != nil {
		return fmt.Errorf("ensure migrations table: %w", err)
	}

	appliedEntries, err := app.appliedMigrations(ctx, namespace)
	if err != nil {
		return fmt.Errorf("read applied state for namespace %q: %w", namespace, err)
	}
	return app.revertApplied(ctx, registry, appliedEntries[:min(steps, len(appliedEntries))])
}

// revertApplied validates the entire selection before executing it in caller-supplied order.
func (app *App) revertApplied(ctx context.Context, registry namespaced.NamespacedSlice[*migration.Migration], entries []*dbstore.MigrationEntry) error {
	type key struct{ namespace, name string }
	byKey := make(map[key]*migration.Migration, len(registry))
	for _, registration := range registry {
		byKey[key{registration.Namespace, registration.Item.Name()}] = registration.Item
	}
	for _, entry := range entries {
		if byKey[key{entry.Namespace, entry.Name}] == nil {
			return fmt.Errorf("migration %q not registered in namespace %q", entry.Name, entry.Namespace)
		}
	}
	for _, entry := range entries {
		m := byKey[key{entry.Namespace, entry.Name}]
		if err := app.runMigration(ctx, entry.Namespace, m, "down"); err != nil {
			return fmt.Errorf("revert %q/%q: %w", entry.Namespace, entry.Name, err)
		}
	}
	return nil
}

// MigrationStatus describes a single registered migration's position
// within its namespace and whether it has been applied.
type MigrationStatus struct {
	Namespace string
	Name      string
	Applied   bool
	AppliedAt *time.Time // nil if Applied is false
}

// NamespaceMigrationState summarizes the migration state of a single
// namespace: every registered migration (in ascending Name order) along
// with its applied status, plus the name of the most-recently-applied
// migration (the namespace's "current version").
type NamespaceMigrationState struct {
	Namespace string
	Current   string // name of the latest applied migration, "" if none applied
	Pending   int    // count of registered migrations not yet applied
	Statuses  []MigrationStatus
}

// MigrationState returns the current migration state of every namespace
// that has at least one registered migration, ordered the same way
// MigrateAllUp orders namespaces: plugin namespaces first (in
// app.plugins' dependency order), then any remaining namespaces (e.g.
// frameworkDevNamespace) in sorted order.
//
// MigrationState reads the tracking table directly rather than calling
// isMigrationApplied per migration, so it reflects the database's current state
// in a single query per namespace even for namespaces with many
// migrations.
//
// This is read-only. Before the history table exists, all registered migrations
// are pending. Other query failures are returned.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) MigrationState(ctx context.Context) ([]*NamespaceMigrationState, error) {
	if err := app.executionError(); err != nil {
		return nil, err
	}
	if !app.isSetup() {
		return nil, fmt.Errorf("cannot pull the migration state before setting up the framework; did you forget to call Setup()")
	}
	if err := app.requireDatabase("MigrationState"); err != nil {
		return nil, err
	}

	orderedNamespaces := app.orderedMigrationNamespaces()
	result := make([]*NamespaceMigrationState, 0, len(orderedNamespaces))

	for _, namespace := range orderedNamespaces {
		state, err := app.namespaceMigrationState(ctx, namespace)
		if err != nil {
			return nil, fmt.Errorf("get migration state for namespace %q: %w", namespace, err)
		}
		result = append(result, state)
	}
	return result, nil
}

// AppliedMigrations lists all applied migrations, newest first. It returns an
// empty list when the database has no history table.
// Missing shared SQL returns an error matching database.ErrDatabaseRequired.
func (app *App) AppliedMigrations(ctx context.Context) ([]*MigrationStatus, error) {
	if err := app.executionError(); err != nil {
		return nil, err
	}
	if err := app.requireDatabase("AppliedMigrations"); err != nil {
		return nil, err
	}
	appliedMigrations, err := app.dbStore().ListAppliedMigrations(ctx, nil)
	if err != nil {
		return nil, err
	}
	result := make([]*MigrationStatus, 0, len(appliedMigrations))
	for _, m := range appliedMigrations {
		result = append(
			result,
			&MigrationStatus{
				Namespace: m.Namespace,
				Name:      m.Name,
				Applied:   true,
				AppliedAt: &m.AppliedAt,
			},
		)
	}
	return result, nil
}

// namespaceMigrationState builds the MigrationState for a single
// namespace by fetching all applied (name -> applied_at) pairs in one
// query, then walking the namespace's registered migrations in order.
func (app *App) namespaceMigrationState(ctx context.Context, namespace string) (*NamespaceMigrationState, error) {
	ordered := app.migrations.GetNamespace(namespace) // sorted by Name ascending

	applied, err := app.dbStore().ListAppliedMigrations(ctx, &namespace)
	if err != nil {
		return nil, err
	}

	state := &NamespaceMigrationState{
		Namespace: namespace,
		Statuses:  make([]MigrationStatus, 0, len(ordered)),
	}

	migrationAppliedAt := func(name string) *time.Time {
		for _, m := range applied {
			if m.Name == name {
				return &m.AppliedAt
			}
		}
		return nil
	}

	for _, m := range ordered {
		appliedAt := migrationAppliedAt(m.MigrationName)
		status := MigrationStatus{
			Namespace: namespace,
			Name:      m.MigrationName,
			Applied:   appliedAt != nil,
		}
		if appliedAt != nil {
			status.AppliedAt = appliedAt
			state.Current = m.MigrationName // ordered ascending, so the last match wins
		} else {
			state.Pending++
		}
		state.Statuses = append(state.Statuses, status)
	}
	return state, nil
}

// appliedMigrations returns a slice of dbstore.MigrationEntry structs ordered in
// descending order, meaning the newest or most recent records appear first.
// It reflects migrations currently recorded as applied under the given namespace.
func (app *App) appliedMigrations(ctx context.Context, namespace string) ([]*dbstore.MigrationEntry, error) {
	return app.dbStore().AppliedMigrations(ctx, &namespace)
}

// orderedMigrationNamespaces returns the namespaces that have at least
// one registered migration, ordered the same way MigrateAllUp applies
// them: plugin namespaces first (in app.plugins' dependency order),
// then any remaining namespaces in sorted order.
func (app *App) orderedMigrationNamespaces() []string {
	registered := make(map[string]struct{})
	namespaces := app.migrations.Namespaces() // already sorted

	for _, namespace := range namespaces {
		registered[namespace] = struct{}{}
	}

	seen := make(map[string]struct{}, len(app.plugins))
	ordered := make([]string, 0, len(registered))

	for _, p := range app.plugins {
		namespace := p.Name()
		if _, has := registered[namespace]; !has {
			continue
		}
		ordered = append(ordered, namespace)
		seen[namespace] = struct{}{}
	}

	for _, namespace := range namespaces {
		if _, done := seen[namespace]; done {
			continue
		}
		ordered = append(ordered, namespace)
	}
	return ordered
}
