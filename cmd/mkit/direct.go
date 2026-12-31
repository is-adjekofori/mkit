package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/mysql"
	"github.com/is-adjekofori/mkit/dialect/postgres"
	"github.com/is-adjekofori/mkit/dialect/sqlite"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

func init() {
	_ = mkit.RegisterProvider("postgres", openBundledPostgres, "postgresql")
	_ = mkit.RegisterProvider("mysql", openBundledMySQL)
	_ = mkit.RegisterProvider("sqlite", openBundledSQLite, "sqlite3")
}

func openBundledPostgres(ctx context.Context, dsn string) (mkit.Provider, func() error, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("open postgres database: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("ping postgres database: %w", err)
	}
	provider, err := postgres.NewProvider(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return provider, db.Close, nil
}

func openBundledMySQL(ctx context.Context, dsn string) (mkit.Provider, func() error, error) {
	normalized, err := normalizeMySQLDSN(dsn)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("mysql", normalized)
	if err != nil {
		return nil, nil, fmt.Errorf("open mysql database: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("ping mysql database: %w", err)
	}
	provider, err := mysql.NewProvider(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return provider, db.Close, nil
}

// normalizeMySQLDSN accepts either a mysql:// URL or a native go-sql-driver/mysql
// DSN and returns a normalized go-sql-driver/mysql DSN with parseTime=true
// enabled by default. Error messages never echo raw credentials or DSNs.
func normalizeMySQLDSN(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("mysql DSN must not be empty")
	}

	if strings.HasPrefix(strings.ToLower(trimmed), "mysql://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return "", errors.New("invalid mysql:// DSN URL")
		}
		host := u.Hostname()
		if host == "" {
			return "", errors.New("mysql:// DSN URL is missing host")
		}
		port := u.Port()
		if port == "" {
			port = "3306"
		}

		cfg := mysqlDriver.NewConfig()
		if u.User != nil {
			cfg.User = u.User.Username()
			cfg.Passwd, _ = u.User.Password()
		}
		cfg.Net = "tcp"
		cfg.Addr = net.JoinHostPort(host, port)
		cfg.DBName = strings.TrimPrefix(u.Path, "/")
		cfg.Loc = time.UTC

		if u.RawQuery != "" {
			base := cfg.FormatDSN()
			sep := "?"
			if strings.Contains(base, "?") {
				sep = "&"
			}
			parsed, err := mysqlDriver.ParseDSN(base + sep + u.RawQuery)
			if err != nil {
				return "", errors.New("invalid mysql:// DSN query parameters")
			}
			cfg = parsed
		}
		if !hasQueryParamFold(u.Query(), "parseTime") {
			cfg.ParseTime = true
		}
		return cfg.FormatDSN(), nil
	}

	cfg, err := mysqlDriver.ParseDSN(trimmed)
	if err != nil {
		return "", errors.New("invalid mysql DSN format")
	}
	if !strings.Contains(strings.ToLower(trimmed), "parsetime=") {
		cfg.ParseTime = true
	}
	return cfg.FormatDSN(), nil
}

func openBundledSQLite(ctx context.Context, dsn string) (mkit.Provider, func() error, error) {
	normalized, inMemory, err := normalizeSQLiteDSN(dsn)
	if err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("sqlite", normalized)
	if err != nil {
		return nil, nil, fmt.Errorf("open sqlite database: %w", err)
	}
	if inMemory {
		// Pin in-memory SQLite databases to a single pooled connection so
		// separate pool connections do not open isolated empty databases.
		db.SetMaxOpenConns(1)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("ping sqlite database: %w", err)
	}
	provider, err := sqlite.NewProvider(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return provider, db.Close, nil
}

// normalizeSQLiteDSN translates sqlite://, sqlite3://, file:, :memory:, or
// plain file path DSNs into a modernc.org/sqlite DSN with foreign_keys=ON and
// busy_timeout=5000 pragmas enabled by default unless already specified.
// Error messages never echo raw DSNs.
func normalizeSQLiteDSN(raw string) (dsn string, inMemory bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, errors.New("sqlite DSN must not be empty")
	}

	lower := strings.ToLower(trimmed)
	target := trimmed
	switch {
	case strings.HasPrefix(lower, "sqlite://"):
		target = trimmed[len("sqlite://"):]
	case strings.HasPrefix(lower, "sqlite3://"):
		target = trimmed[len("sqlite3://"):]
	}

	pathPart, rawQuery, hasQuery := strings.Cut(target, "?")
	if strings.TrimSpace(pathPart) == "" {
		return "", false, errors.New("sqlite DSN is missing database path")
	}

	lowerPath := strings.ToLower(pathPart)
	if lowerPath == ":memory:" || strings.HasPrefix(lowerPath, "file::memory:") {
		inMemory = true
	}

	var params url.Values
	if hasQuery && rawQuery != "" {
		parsed, perr := url.ParseQuery(rawQuery)
		if perr != nil {
			return "", false, errors.New("invalid sqlite DSN query parameters")
		}
		params = parsed
		if strings.EqualFold(params.Get("mode"), "memory") {
			inMemory = true
		}
	} else {
		params = url.Values{}
	}

	if !hasSQLitePragma(params, "foreign_keys") && !hasQueryParamFold(params, "_fk") && !hasQueryParamFold(params, "_foreign_keys") {
		params.Add("_pragma", "foreign_keys(1)")
	}
	if !hasSQLitePragma(params, "busy_timeout") && !hasQueryParamFold(params, "_busy_timeout") {
		params.Add("_pragma", "busy_timeout(5000)")
	}

	encoded := params.Encode()
	if encoded == "" {
		return pathPart, inMemory, nil
	}
	return pathPart + "?" + encoded, inMemory, nil
}

func hasSQLitePragma(q url.Values, pragmaName string) bool {
	prefix := strings.ToLower(pragmaName)
	for k, vals := range q {
		if !strings.EqualFold(k, "_pragma") {
			continue
		}
		for _, v := range vals {
			lower := strings.ToLower(strings.TrimSpace(v))
			if lower == prefix ||
				strings.HasPrefix(lower, prefix+"(") ||
				strings.HasPrefix(lower, prefix+"=") ||
				strings.HasPrefix(lower, prefix+" ") {
				return true
			}
		}
	}
	return false
}

func hasQueryParamFold(q url.Values, key string) bool {
	for k := range q {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

type directDBOptions struct {
	Action        string // "up", "down", "status", or "check"
	MigrationsDir string
	DialectName   string
	Steps         int
	Force         bool
	DSN           string
}

type dbExecutionPlan struct {
	UseHarness bool
	Direct     directDBOptions
	ModuleDir  string
	Harness    dbHarnessOptions
}

type emptyFS struct{}

func (emptyFS) Open(string) (fs.File, error) { return nil, fs.ErrNotExist }
func (emptyFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == "." {
		return nil, nil
	}
	return nil, fs.ErrNotExist
}

func resolveDBExecution(workDir, action string, steps int, force bool, f dbFlags) (*dbExecutionPlan, error) {
	cfg, err := loadConfig(workDir, f.cfgPath, f.cfgPath != "")
	if err != nil {
		return nil, err
	}
	if f.dir != "" {
		cfg.MigrationsDir = f.dir
	}
	if f.dialect != "" {
		cfg.Dialect = f.dialect
	}
	if f.providerImport != "" {
		cfg.ProviderImport = f.providerImport
	}
	if f.dsnEnv != "" {
		cfg.DSNEnv = f.dsnEnv
	}

	dsn, err := resolveDSN(f.dsn, cfg.DSNEnv)
	if err != nil {
		return nil, err
	}

	dialectName, err := resolveDialectName(cfg.Dialect, dsn)
	if err != nil {
		return nil, err
	}

	migDir := resolvePath(workDir, cfg.MigrationsDir)

	// Fast path: run directly in-process whenever no custom provider_import was
	// requested and a provider is built into cmd/mkit.
	if cfg.ProviderImport == "" {
		if !mkit.HasProvider(dialectName) {
			return nil, fmt.Errorf(
				"provider %q is not built into cmd/mkit (pass --provider-import or set provider_import in %s)",
				dialectName, defaultConfigFilename,
			)
		}

		return &dbExecutionPlan{
			UseHarness: false,
			Direct: directDBOptions{
				Action:        action,
				MigrationsDir: migDir,
				DialectName:   dialectName,
				Steps:         steps,
				Force:         force,
				DSN:           dsn,
			},
		}, nil
	}

	// Custom fallback: user explicitly configured a custom provider_import, so
	// run the ephemeral project harness inside their module.
	modDir, err := findModuleDir(workDir)
	if err != nil {
		return nil, err
	}

	return &dbExecutionPlan{
		UseHarness: true,
		ModuleDir:  modDir,
		Harness: dbHarnessOptions{
			Action:         action,
			MigrationsDir:  migDir,
			DialectName:    dialectName,
			ProviderImport: cfg.ProviderImport,
			Steps:          steps,
			Force:          force,
			DSN:            dsn,
		},
	}, nil
}

func openMigrationsFS(migDir string, allowMissing bool) (fs.FS, error) {
	info, err := os.Stat(migDir)
	if errors.Is(err, os.ErrNotExist) {
		if allowMissing {
			return emptyFS{}, nil
		}
		return nil, fmt.Errorf("migrations directory %q does not exist", migDir)
	}
	if err != nil {
		return nil, fmt.Errorf("stat migrations dir %q: %w", migDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("migrations path %q is not a directory", migDir)
	}
	return os.DirFS(migDir), nil
}

func openDirectProvider(dialectName, dsn string) (mkit.Provider, func() error, error) {
	openCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return mkit.OpenProvider(openCtx, dialectName, dsn)
}

func runDirectDB(opts directDBOptions, stdout io.Writer) error {
	migFS, err := openMigrationsFS(opts.MigrationsDir, false)
	if err != nil {
		return err
	}

	provider, closeFn, err := openDirectProvider(opts.DialectName, opts.DSN)
	if err != nil {
		return err
	}
	defer func() { _ = closeFn() }()

	runner, err := mkit.NewRunnerFS(provider, migFS)
	if err != nil {
		return err
	}

	ctx := context.Background()
	var runOpts []mkit.RunOption
	if opts.Force {
		runOpts = append(runOpts, mkit.WithForce())
	}

	switch opts.Action {
	case "up":
		var applied []mkit.AppliedMigration
		if opts.Steps > 0 {
			applied, err = runner.UpN(ctx, opts.Steps, runOpts...)
		} else {
			applied, err = runner.Up(ctx, runOpts...)
		}
		if err != nil {
			return err
		}
		if len(applied) == 0 {
			fmt.Fprintln(stdout, "Database is already up to date.")
			return nil
		}
		for _, m := range applied {
			fmt.Fprintf(stdout, "Applied %s_%s (%d statements)\n", m.Version, m.Name, len(m.Statements))
		}
		return nil

	case "down":
		rolled, err := runner.Down(ctx, opts.Steps, runOpts...)
		if err != nil {
			return err
		}
		for _, m := range rolled {
			fmt.Fprintf(stdout, "Rolled back %s_%s (%d statements)\n", m.Version, m.Name, len(m.Statements))
		}
		return nil

	case "status":
		statuses, err := runner.Status(ctx)
		if err != nil {
			return err
		}
		if len(statuses) == 0 {
			fmt.Fprintln(stdout, "No migrations found.")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "VERSION\tNAME\tSTATE\tAPPLIED AT")
		for _, st := range statuses {
			appliedAt := "-"
			if st.AppliedAt != nil && !st.AppliedAt.IsZero() {
				appliedAt = st.AppliedAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", st.Version, st.Name, st.State, appliedAt)
		}
		return tw.Flush()

	default:
		return fmt.Errorf("unsupported direct database action %q", opts.Action)
	}
}

func runDirectCheckDB(workDir string, disc *DiscoverResult, opts directDBOptions, verbose bool, stdout, stderr io.Writer) error {
	// 1. Collect the schema declared by the user's Go migrators via the lightweight
	//    migrator-only harness (zero provider/driver dependencies needed in user module).
	var schemaBuf bytes.Buffer
	if err := runHarness(workDir, disc, harnessOptions{
		Action:  "inspect",
		Verbose: true,
	}, strings.NewReader(""), &schemaBuf, stderr); err != nil {
		return err
	}

	declared, err := mkit.UnmarshalSchema(schemaBuf.Bytes())
	if err != nil {
		return err
	}

	// 2. Connect directly in-process using cmd/mkit's registered provider and
	//    verify both DB <-> Changelogs and Changelogs <-> Migrators.
	migFS, err := openMigrationsFS(opts.MigrationsDir, true)
	if err != nil {
		return err
	}

	provider, closeFn, err := openDirectProvider(opts.DialectName, opts.DSN)
	if err != nil {
		return err
	}
	defer func() { _ = closeFn() }()

	runner, err := mkit.NewRunnerFS(provider, migFS)
	if err != nil {
		return err
	}

	syncErr := &mkit.SyncError{}
	if dbErr := runner.CheckDBSync(context.Background()); dbErr != nil {
		var se *mkit.SyncError
		if !errors.As(dbErr, &se) {
			return dbErr
		}
		syncErr = se
	}

	report, driftErr := mkit.CheckDriftSchema(migFS, declared)
	if driftErr != nil {
		if len(syncErr.MissingFiles) > 0 && errors.Is(driftErr, mkit.ErrInvalidOperation) {
			// Surface the root missing-file error instead of secondary replay failure.
		} else {
			return driftErr
		}
	} else if report.HasDrift() {
		syncErr.Drift = report
	}

	hasIssues := len(syncErr.Pending) > 0 ||
		len(syncErr.ChecksumMismatch) > 0 ||
		len(syncErr.MissingFiles) > 0 ||
		len(syncErr.OutOfOrder) > 0 ||
		syncErr.Drift.HasDrift()
	if hasIssues {
		fmt.Fprintln(stderr, syncErr.Error())
		if verbose && syncErr.Drift != nil && syncErr.Drift.Pending != nil {
			if raw, merr := mkit.MarshalChangelog(syncErr.Drift.Pending); merr == nil {
				fmt.Fprintln(stderr, "\n# Pending changelog diff (non-interactive):")
				_, _ = stderr.Write(raw)
			}
		}
		return mkit.ErrNotSynced
	}

	fmt.Fprintf(stdout, "OK: database, changelogs, and %d migrator(s) are in sync.\n", len(disc.Migrators))
	return nil
}
