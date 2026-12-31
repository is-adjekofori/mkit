package mkit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

// MigrationState describes the status of a migration reported by [Runner.Status].
type MigrationState string

const (
	StateApplied          MigrationState = "applied"
	StatePending          MigrationState = "pending"
	StateChecksumMismatch MigrationState = "checksum_mismatch"
	StateMissingFile      MigrationState = "missing_file"
)

// AppliedMigration describes a migration that was applied by [Runner.Up] /
// [Runner.UpN] or rolled back by [Runner.Down].
type AppliedMigration struct {
	Version    string
	Name       string
	Checksum   string
	Statements []string
}

// MigrationStatus describes a migration's state in [Runner.Status].
type MigrationStatus struct {
	Version   string
	Name      string
	State     MigrationState
	AppliedAt *time.Time
}

// Runner orchestrates YAML changelogs against a [Provider], delegating all
// database communication and applied-history persistence to the Provider.
type Runner struct {
	provider  Provider
	fsys      fs.FS
	migrators []Migrator
}

// NewRunner constructs a [Runner] backed by provider and the YAML changelog
// directory at dir (defaulting to [DefaultMigrationsDir] when dir is empty).
// Optional migrators may be supplied for [Runner.CheckSync] or added later via
// [Runner.Register].
//
// For embedded or custom filesystems (such as //go:embed or [fstest.MapFS]),
// use [NewRunnerFS].
func NewRunner(provider Provider, dir string, migrators ...Migrator) (*Runner, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = DefaultMigrationsDir
	}
	return NewRunnerFS(provider, os.DirFS(dir), migrators...)
}

// NewRunnerFS constructs a [Runner] backed by provider and an [io/fs.FS]
// containing numbered YAML changelog files (for example, an //go:embed FS or
// [os.DirFS]). Optional migrators may be supplied for [Runner.CheckSync] or
// added later via [Runner.Register].
func NewRunnerFS(provider Provider, fsys fs.FS, migrators ...Migrator) (*Runner, error) {
	if provider == nil {
		return nil, errors.New("mkit: nil provider (pass an explicit Provider such as postgres.NewProvider(db))")
	}
	if fsys == nil {
		return nil, errors.New("mkit: nil changelog filesystem")
	}
	return &Runner{
		provider:  provider,
		fsys:      fsys,
		migrators: slices.Clone(migrators),
	}, nil
}

// Register appends one or more [Migrator] functions to the runner for schema
// drift checks performed by [Runner.CheckSync]. It returns r so calls can be
// chained during application setup.
func (r *Runner) Register(migrators ...Migrator) *Runner {
	r.migrators = append(r.migrators, migrators...)
	return r
}

// RunOption configures a single [Runner.Up], [Runner.UpN], or [Runner.Down]
// invocation.
type RunOption func(*runConfig)

type runConfig struct {
	force bool
}

func resolveRunConfig(opts []RunOption) runConfig {
	var cfg runConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// WithForce bypasses checksum verification failures ([ErrChecksumMismatch]) for
// already-applied changelogs during a single [Runner.Up], [Runner.UpN], or
// [Runner.Down] call. Missing changelog files ([ErrMissingChangelog]) and
// out-of-order migration history ([ErrMigrationFailed]) are still rejected.
func WithForce() RunOption {
	return func(c *runConfig) {
		c.force = true
	}
}

// Up applies all pending YAML changelogs in version order via [Provider.ApplyUp].
// If no pending changelogs exist, Up returns (nil, nil) without calling ApplyUp.
// Pass [WithForce] to bypass [ErrChecksumMismatch] on already-applied files.
func (r *Runner) Up(ctx context.Context, opts ...RunOption) ([]AppliedMigration, error) {
	return r.up(ctx, -1, resolveRunConfig(opts))
}

// UpN applies at most steps pending YAML changelogs in version order.
// Pass [WithForce] to bypass [ErrChecksumMismatch] on already-applied files.
func (r *Runner) UpN(ctx context.Context, steps int, opts ...RunOption) ([]AppliedMigration, error) {
	if steps <= 0 {
		return nil, fmt.Errorf("%w: steps must be greater than 0", ErrInvalidOperation)
	}
	return r.up(ctx, steps, resolveRunConfig(opts))
}

func (r *Runner) up(ctx context.Context, limit int, cfg runConfig) ([]AppliedMigration, error) {
	files, appliedCount, err := r.loadVerifiedHistory(ctx, cfg.force)
	if err != nil {
		return nil, err
	}
	if appliedCount >= len(files) {
		return nil, nil
	}

	// Reconstruct the schema state after all currently-applied migrations.
	schema := &Schema{Version: SchemaVersion}
	for i := range appliedCount {
		schema, err = Apply(schema, files[i].Changelog)
		if err != nil {
			return nil, fmt.Errorf("mkit: replay applied version %q (%s): %w", files[i].Version, files[i].Name, err)
		}
	}

	var applied []AppliedMigration
	for i := appliedCount; i < len(files); i++ {
		if limit > 0 && len(applied) >= limit {
			break
		}
		f := files[i]

		nextSchema, err := Apply(schema, f.Changelog)
		if err != nil {
			return applied, fmt.Errorf("mkit: validate %s (%s): %w", f.Version, f.Name, err)
		}

		record := AppliedRecord{
			Version:   f.Version,
			Name:      f.Name,
			Checksum:  f.Checksum,
			AppliedAt: time.Now().UTC(),
		}
		stmts, err := r.provider.ApplyUp(ctx, f.Changelog, schema, record)
		if err != nil {
			return applied, err
		}

		schema = nextSchema
		applied = append(applied, AppliedMigration{
			Version:    f.Version,
			Name:       f.Name,
			Checksum:   f.Checksum,
			Statements: stmts,
		})
	}

	return applied, nil
}

// Down rolls back the last steps applied migrations in reverse order via
// [Provider.ApplyDown]. If no migrations have been applied, Down returns
// [ErrNoAppliedMigrations] without calling ApplyDown.
// Pass [WithForce] to bypass [ErrChecksumMismatch] on already-applied files.
func (r *Runner) Down(ctx context.Context, steps int, opts ...RunOption) ([]AppliedMigration, error) {
	if steps <= 0 {
		return nil, fmt.Errorf("%w: steps must be greater than 0", ErrInvalidOperation)
	}

	cfg := resolveRunConfig(opts)
	files, appliedCount, err := r.loadVerifiedHistory(ctx, cfg.force)
	if err != nil {
		return nil, err
	}
	if appliedCount == 0 {
		return nil, fmt.Errorf("%w: nothing to roll back", ErrNoAppliedMigrations)
	}

	// Replay applied migrations while capturing the schema state before each step.
	prevSchemas := make([]*Schema, appliedCount)
	schema := &Schema{Version: SchemaVersion}
	for i := range appliedCount {
		prevSchemas[i] = cloneSchema(schema)
		schema, err = Apply(schema, files[i].Changelog)
		if err != nil {
			return nil, fmt.Errorf("mkit: replay applied version %q (%s): %w", files[i].Version, files[i].Name, err)
		}
	}

	count := min(steps, appliedCount)
	var rolledBack []AppliedMigration
	for i := appliedCount - 1; i >= appliedCount-count; i-- {
		f := files[i]
		stmts, err := r.provider.ApplyDown(ctx, f.Changelog, prevSchemas[i], f.Version)
		if err != nil {
			return rolledBack, err
		}
		rolledBack = append(rolledBack, AppliedMigration{
			Version:    f.Version,
			Name:       f.Name,
			Checksum:   f.Checksum,
			Statements: stmts,
		})
	}

	return rolledBack, nil
}

// Status returns the current status of every changelog file in FS and every
// record reported by [Provider.LoadApplied] (including checksum mismatches and
// missing files). Status is strictly read-only.
func (r *Runner) Status(ctx context.Context) ([]MigrationStatus, error) {
	files, err := LoadChangelogs(r.fsys)
	if err != nil {
		return nil, err
	}
	appliedRecords, err := r.loadApplied(ctx)
	if err != nil {
		return nil, err
	}

	appliedByVer := make(map[string]AppliedRecord, len(appliedRecords))
	for _, rec := range appliedRecords {
		appliedByVer[rec.Version] = rec
	}

	statuses := make([]MigrationStatus, 0, len(files)+len(appliedRecords))
	seenFiles := make(map[string]struct{}, len(files))

	for _, f := range files {
		seenFiles[f.Version] = struct{}{}
		rec, ok := appliedByVer[f.Version]
		if !ok {
			statuses = append(statuses, MigrationStatus{
				Version: f.Version,
				Name:    f.Name,
				State:   StatePending,
			})
			continue
		}
		t := rec.AppliedAt
		state := StateApplied
		if rec.Checksum != f.Checksum {
			state = StateChecksumMismatch
		}
		statuses = append(statuses, MigrationStatus{
			Version:   f.Version,
			Name:      f.Name,
			State:     state,
			AppliedAt: &t,
		})
	}

	for _, rec := range appliedRecords {
		if _, ok := seenFiles[rec.Version]; ok {
			continue
		}
		t := rec.AppliedAt
		statuses = append(statuses, MigrationStatus{
			Version:   rec.Version,
			Name:      rec.Name,
			State:     StateMissingFile,
			AppliedAt: &t,
		})
	}

	slices.SortFunc(statuses, func(a, b MigrationStatus) int {
		return compareVersions(a.Version, b.Version)
	})
	return statuses, nil
}

// Preview renders both the upward and inferred downward statements for the
// given changelog version from the runner's changelog filesystem using its
// configured [Provider] (as a [Dialect]). Preview is completely offline and
// never communicates with the database. Returns an error wrapping
// [ErrMissingChangelog] if version does not exist.
func (r *Runner) Preview(version string) (*MigrationPreview, error) {
	return Preview(r.fsys, r.provider, version)
}

// ---------- internal history verification helpers ----------

func (r *Runner) loadApplied(ctx context.Context) ([]AppliedRecord, error) {
	records, err := r.provider.LoadApplied(ctx)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(records)
	slices.SortFunc(out, func(a, b AppliedRecord) int {
		return compareVersions(a.Version, b.Version)
	})
	return out, nil
}

func (r *Runner) loadVerifiedHistory(ctx context.Context, ignoreChecksum bool) (files []*ChangelogFile, appliedCount int, err error) {
	files, err = LoadChangelogs(r.fsys)
	if err != nil {
		return nil, 0, err
	}
	appliedRecords, err := r.loadApplied(ctx)
	if err != nil {
		return nil, 0, err
	}

	filesByVer := make(map[string]*ChangelogFile, len(files))
	for _, f := range files {
		filesByVer[f.Version] = f
	}

	appliedByVer := make(map[string]AppliedRecord, len(appliedRecords))
	for _, rec := range appliedRecords {
		f, ok := filesByVer[rec.Version]
		if !ok {
			return nil, 0, fmt.Errorf("%w: applied version %q (%s) is not present in changelog filesystem", ErrMissingChangelog, rec.Version, rec.Name)
		}
		if !ignoreChecksum && f.Checksum != rec.Checksum {
			return nil, 0, fmt.Errorf("%w: version %q (%s) changed after being applied", ErrChecksumMismatch, rec.Version, rec.Name)
		}
		appliedByVer[rec.Version] = rec
	}

	// Ensure applied migrations form a clean contiguous prefix of files so
	// state replay matches the database history without gaps.
	sawPending := false
	for _, f := range files {
		if _, applied := appliedByVer[f.Version]; applied {
			if sawPending {
				return nil, 0, fmt.Errorf("%w: out-of-order migration history: applied version %q appears after a pending migration", ErrMigrationFailed, f.Version)
			}
			appliedCount++
		} else {
			sawPending = true
		}
	}

	return files, appliedCount, nil
}
