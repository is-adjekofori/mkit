package main

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/is-adjekofori/mkit"
	_ "modernc.org/sqlite"
)

func setupSampleProject(t *testing.T) string {
	t.Helper()
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	goDirective := "go 1.26.0"
	sqliteModLine := ""
	var indirectReqs []string
	if rootMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod")); err == nil {
		for line := range strings.SplitSeq(string(rootMod), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "go ") {
				goDirective = trimmed
			}
			if strings.HasPrefix(trimmed, "modernc.org/sqlite ") {
				sqliteModLine = trimmed
			}
			if strings.Contains(trimmed, "// indirect") || strings.HasPrefix(trimmed, "gopkg.in/yaml.v3 ") {
				indirectReqs = append(indirectReqs, "\t"+trimmed)
			}
		}
	}
	if sqliteModLine == "" {
		t.Fatal("failed to locate modernc.org/sqlite version in repo go.mod")
	}

	projDir := t.TempDir()
	goMod := "module example.com/sampleapp\n\n" + goDirective + "\n\n" +
		"require (\n" +
		"\tgithub.com/is-adjekofori/mkit v0.0.0\n" +
		"\t" + sqliteModLine + "\n" +
		")\n\n" +
		"require (\n" +
		strings.Join(indirectReqs, "\n") + "\n" +
		")\n\n" +
		"replace github.com/is-adjekofori/mkit => " + repoRoot + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}

	// Copy go.sum from mkit so transitive dependencies resolve offline.
	mkitSum, err := os.ReadFile(filepath.Join(repoRoot, "go.sum"))
	if err != nil {
		t.Fatalf("read mkit go.sum: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.sum"), mkitSum, 0o644); err != nil {
		t.Fatalf("write go.sum: %v", err)
	}

	domainDir := filepath.Join(projDir, "internal", "domain")
	if err := os.MkdirAll(domainDir, 0o755); err != nil {
		t.Fatalf("mkdir domain: %v", err)
	}

	// Plain domain structs live in regular .go files with zero mkit coupling.
	// MigrateInRegularFile proves non-*_migrate.go files are never discovered.
	userDomainSrc := `package domain

import "github.com/is-adjekofori/mkit"

type User struct {
	ID    int64
	Email string
	Bio   string
}

func MigrateInRegularFile(t *mkit.TableBuilder) {
	t.TableName("should_be_ignored")
	t.Int64Column("id").PrimaryKey()
}
`
	userMigrateSrc := `package domain

import mig "github.com/is-adjekofori/mkit"

func MigrateUsers(t *mig.TableBuilder) {
	t.TableName("users")
	t.Int64Column("id").PrimaryKey().AutoIncrement(false)
	t.StringColumn("email").NotNull().Unique().MaxLen(255)
	addBioColumn(t)
}

// addBioColumn is a private helper and should be skipped silently without warning.
func addBioColumn(t *mig.TableBuilder) {
	t.StringColumn("bio")
}

// Migrated does not follow the Migrate* naming rule (lowercase 'd') and should be skipped silently.
func Migrated(t *mig.TableBuilder) {
	t.TableName("also_ignored")
	t.Int64Column("id").PrimaryKey()
}

// migrateIgnored should emit a warning and be skipped cleanly.
func migrateIgnored(t *mig.TableBuilder) {
	t.TableName("ignored")
	t.Int64Column("id").PrimaryKey()
}
`
	jobMigrateSrc := `package domain

import "github.com/is-adjekofori/mkit"

func MigrateJobs(t *mkit.TableBuilder) {
	t.TableName("jobs")
	t.Int64Column("id").PrimaryKey().AutoIncrement(false)
	t.Int64Column("client_id").NotNull().Index().References("users", "id").OnDelete(mkit.Cascade)
	t.StringColumn("title").NotNull()
}
`
	if err := os.WriteFile(filepath.Join(domainDir, "user.go"), []byte(userDomainSrc), 0o644); err != nil {
		t.Fatalf("write user.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(domainDir, "user_migrate.go"), []byte(userMigrateSrc), 0o644); err != nil {
		t.Fatalf("write user_migrate.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(domainDir, "job_migrate.go"), []byte(jobMigrateSrc), 0o644); err != nil {
		t.Fatalf("write job_migrate.go: %v", err)
	}

	// Add a custom SQLite provider package inside the sample project so we can
	// test custom --provider-import harness execution end-to-end against a real SQLite file database.
	sqliteDir := filepath.Join(projDir, "internal", "sqliteprovider")
	if err := os.MkdirAll(sqliteDir, 0o755); err != nil {
		t.Fatalf("mkdir sqliteprovider: %v", err)
	}
	sqliteProviderSrc := `package sqliteprovider

import (
	"context"
	"database/sql"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/sqlite"
	_ "modernc.org/sqlite"
)

func init() {
	_ = mkit.RegisterProvider("sqlite", openProvider)
}

func openProvider(ctx context.Context, dsn string) (mkit.Provider, func() error, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	p, err := sqlite.NewProvider(db)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	return p, db.Close, nil
}
`
	if err := os.WriteFile(filepath.Join(sqliteDir, "sqlite.go"), []byte(sqliteProviderSrc), 0o644); err != nil {
		t.Fatalf("write sqlite.go: %v", err)
	}

	return projDir
}

func TestCLI_EndToEndWorkflowWithDSNInferenceAndDBCommands(t *testing.T) {
	projDir := setupSampleProject(t)

	// 1. mkit init with custom migrations directory and NO silent default dialect.
	var stdout, stderr bytes.Buffer
	if err := run([]string{"init", "--dir", "./db/changelogs", "--pkg", "./internal/domain/..."}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit init failed: %v\nstderr: %s", err, stderr.String())
	}
	cfgBytes, err := os.ReadFile(filepath.Join(projDir, "mkit.config.yml"))
	if err != nil {
		t.Fatalf("read mkit.config.yml: %v", err)
	}
	if strings.Contains(string(cfgBytes), "dialect:") {
		t.Fatalf("mkit init should not write a silent default dialect:\n%s", string(cfgBytes))
	}

	// 2. mkit inspect discovers MigrateUsers and MigrateJobs, warns on migrateIgnored,
	// skips non-*_migrate.go files, helpers, and Migrated, and omits YAML unless --verbose is passed.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"inspect"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit inspect failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "example.com/sampleapp/internal/domain.MigrateUsers") ||
		!strings.Contains(stdout.String(), "example.com/sampleapp/internal/domain.MigrateJobs") {
		t.Fatalf("unexpected inspect output:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "MigrateInRegularFile") || strings.Contains(stdout.String(), "Migrated") || strings.Contains(stdout.String(), "addBioColumn") {
		t.Fatalf("inspect should ignore regular files, Migrated, and helpers:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "name: users") || strings.Contains(stdout.String(), "tables:") {
		t.Fatalf("default mkit inspect should not print schema YAML:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "unexported migrator") {
		t.Errorf("expected unexported migrator warning on stderr, got: %s", stderr.String())
	}

	// 2b. mkit inspect --verbose prints both discovered migrators and the collected schema YAML.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"inspect", "--verbose"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit inspect --verbose failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "example.com/sampleapp/internal/domain.MigrateUsers") ||
		!strings.Contains(stdout.String(), "example.com/sampleapp/internal/domain.MigrateJobs") ||
		!strings.Contains(stdout.String(), "name: users") {
		t.Fatalf("unexpected inspect --verbose output:\n%s", stdout.String())
	}

	// 3. mkit generate initial_schema writes ONLY YAML changelog to custom dir (no dialect needed).
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "initial_schema"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit generate init failed: %v\nstderr: %s", err, stderr.String())
	}
	mig1Path := filepath.Join(projDir, "db", "changelogs", "0001_initial_schema.yml")
	if _, err := os.Stat(mig1Path); err != nil {
		t.Fatalf("expected 0001_initial_schema.yml: %v", err)
	}

	// 4. Re-running generate with no changes prints "No schema changes detected."
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "noop"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit generate noop failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "No schema changes detected.") {
		t.Fatalf("expected no-changes message, got: %s", stdout.String())
	}

	// 5. Modify MigrateUsers: rename bio -> about and add phone; interactive prompt selects [1] "about".
	userV2Src := `package domain

import mig "github.com/is-adjekofori/mkit"

func MigrateUsers(t *mig.TableBuilder) {
	t.TableName("users")
	t.Int64Column("id").PrimaryKey().AutoIncrement(false)
	t.StringColumn("email").NotNull().Unique().MaxLen(255)
	t.StringColumn("about").NotNull()
	t.StringColumn("phone").MaxLen(32)
}
`
	if err := os.WriteFile(filepath.Join(projDir, "internal", "domain", "user_migrate.go"), []byte(userV2Src), 0o644); err != nil {
		t.Fatalf("update user_migrate.go: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "rename_bio"}, projDir, strings.NewReader("1\n"), &stdout, &stderr); err != nil {
		t.Fatalf("mkit generate rename_bio failed: %v\nstderr: %s", err, stderr.String())
	}

	// 6. mkit preview without --dialect or --dsn MUST fail (zero silent default).
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0002"}, projDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrUnknownDialect) {
		t.Fatalf("expected ErrUnknownDialect when preview has no dialect or DSN, got %v", err)
	}

	// 6b. mkit preview without a version argument MUST fail.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "--dialect", "postgres"}, projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatalf("expected error when preview has no version argument; stdout=%s", stdout.String())
	}

	// 6c. mkit preview for a non-existent version MUST fail with ErrMissingChangelog.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "9999", "--dialect", "postgres"}, projDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrMissingChangelog) {
		t.Fatalf("expected ErrMissingChangelog for preview 9999, got %v", err)
	}

	// 7. mkit preview with explicit --dialect postgres prints UP SQL only by default.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0002", "--dialect", "postgres"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit preview with --dialect postgres failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "-- [UP] 0002_rename_bio.yml (postgres)") ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" RENAME COLUMN "bio" TO "about";`) ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" ADD COLUMN "phone" VARCHAR(32);`) {
		t.Fatalf("unexpected preview UP output:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "-- [DOWN]") {
		t.Fatalf("preview without --down should not include DOWN SQL:\n%s", stdout.String())
	}

	// 8. mkit preview --down with explicit --dialect postgres includes BOTH UP and DOWN SQL.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0002", "--down", "--dialect", "postgres"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit preview --down failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "-- [UP] 0002_rename_bio.yml (postgres)") ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" ADD COLUMN "phone" VARCHAR(32);`) ||
		!strings.Contains(stdout.String(), "-- [DOWN] 0002_rename_bio.yml (postgres)") ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" DROP COLUMN "phone";`) ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" RENAME COLUMN "about" TO "bio";`) {
		t.Fatalf("unexpected preview --down output:\n%s", stdout.String())
	}

	// 8b. mkit preview --down with explicit --dialect mysql renders MySQL UP and DOWN SQL.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0002", "--down", "--dialect", "mysql"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit preview --down --dialect mysql failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "-- [UP] 0002_rename_bio.yml (mysql)") ||
		!strings.Contains(stdout.String(), "ALTER TABLE `users` RENAME COLUMN `bio` TO `about`;") ||
		!strings.Contains(stdout.String(), "ALTER TABLE `users` ADD COLUMN `phone` VARCHAR(32);") ||
		!strings.Contains(stdout.String(), "-- [DOWN] 0002_rename_bio.yml (mysql)") ||
		!strings.Contains(stdout.String(), "ALTER TABLE `users` DROP COLUMN `phone`;") ||
		!strings.Contains(stdout.String(), "ALTER TABLE `users` RENAME COLUMN `about` TO `bio`;") {
		t.Fatalf("unexpected mysql preview --down output:\n%s", stdout.String())
	}

	// 8c. mkit preview --down with explicit --dialect sqlite renders SQLite UP and DOWN SQL.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0002", "--down", "--dialect", "sqlite"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit preview --down --dialect sqlite failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "-- [UP] 0002_rename_bio.yml (sqlite)") ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" RENAME COLUMN "bio" TO "about";`) ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" ADD COLUMN "phone" TEXT;`) ||
		!strings.Contains(stdout.String(), "-- [DOWN] 0002_rename_bio.yml (sqlite)") ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" DROP COLUMN "phone";`) ||
		!strings.Contains(stdout.String(), `ALTER TABLE "users" RENAME COLUMN "about" TO "bio";`) {
		t.Fatalf("unexpected sqlite preview --down output:\n%s", stdout.String())
	}

	// 9. End-to-end mkit up, status, and down against a real SQLite DB file via
	// --provider-import (zero --driver-import needed!), inferring "sqlite" from the .db DSN!
	dbPath := filepath.Join(projDir, "app.db")
	t.Setenv("TEST_SAMPLE_DSN", dbPath)

	dbFlagsArgs := []string{
		"--dsn-env", "TEST_SAMPLE_DSN",
		"--provider-import", "example.com/sampleapp/internal/sqliteprovider",
	}

	// mkit up applies 0001 and 0002.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"up"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit up failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Applied 0001_initial_schema") ||
		!strings.Contains(stdout.String(), "Applied 0002_rename_bio") {
		t.Fatalf("unexpected mkit up output:\n%s", stdout.String())
	}

	// Verify real SQLite DB has both applied tables and renamed "about" + added "phone" columns.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`INSERT INTO "users" ("email", "about", "phone") VALUES ('hi@test.com', 'bio text', '555');`); err != nil {
		t.Fatalf("insert into migrated sqlite DB failed: %v", err)
	}

	// mkit status shows both migrations as applied.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"status"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit status failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "0001") || !strings.Contains(stdout.String(), "0002") ||
		strings.Count(stdout.String(), "applied") < 2 {
		t.Fatalf("unexpected mkit status output:\n%s", stdout.String())
	}

	// mkit down (default 1 step) rolls back 0002_rename_bio only (renames about -> bio, drops phone).
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"down"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit down failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Rolled back 0002_rename_bio") {
		t.Fatalf("unexpected mkit down output:\n%s", stdout.String())
	}
	var bio string
	if err := db.QueryRow(`SELECT "bio" FROM "users" WHERE "email" = 'hi@test.com';`).Scan(&bio); err != nil {
		t.Fatalf("query rolled-back bio column failed: %v", err)
	}
	if bio != "bio text" {
		t.Fatalf("rolled-back bio = %q, want 'bio text'", bio)
	}
}

func TestCLI_InitDefaultPackagesIsCWD(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if err := run([]string{"init"}, dir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit init failed: %v\nstderr: %s", err, stderr.String())
	}
	cfg, err := loadConfig(dir, "", false)
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	if len(cfg.Packages) != 1 || cfg.Packages[0] != "." {
		t.Fatalf("default Packages = %v, want [\".\"]", cfg.Packages)
	}
}

func TestCLI_CheckOfflineAndDB(t *testing.T) {
	projDir := setupSampleProject(t)

	var stdout, stderr bytes.Buffer
	if err := run([]string{"init", "--dir", "./migrations", "--pkg", "./internal/domain/..."}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit init: %v\nstderr: %s", err, stderr.String())
	}

	// 1. Before generating any changelogs, offline `mkit check` must fail with drift.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"check"}, projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatalf("expected mkit check to fail before generate; stdout=%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), `table "users" exists in migrators`) {
		t.Fatalf("unexpected drift output before generate:\n%s", stderr.String())
	}

	// 2. Generate initial changelog -> offline `mkit check` now passes!
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "init"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit generate init: %v\nstderr: %s", err, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"check"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("expected mkit check to pass after generate: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "OK: migrators match 1 changelog(s)") {
		t.Fatalf("unexpected check OK output:\n%s", stdout.String())
	}

	// 3. `mkit check --db` fails before `mkit up` (pending migration).
	dbPath := filepath.Join(projDir, "check.db")
	t.Setenv("TEST_CHECK_DSN", dbPath)
	dbFlagsArgs := []string{
		"--dsn-env", "TEST_CHECK_DSN",
		"--provider-import", "example.com/sampleapp/internal/sqliteprovider",
	}

	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatalf("expected mkit check --db to fail when migration is pending; stdout=%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "pending migrations (1): 0001_init") {
		t.Fatalf("expected pending migrations report, got:\n%s", stderr.String())
	}

	// 4. Apply migrations -> `mkit check --db` passes!
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"up"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("mkit up: %v\nstderr: %s", err, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("expected mkit check --db to pass after up: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "OK: database, changelogs, and 2 migrator(s) are in sync.") {
		t.Fatalf("unexpected check --db OK output:\n%s", stdout.String())
	}

	// 5. Edit user_migrate.go without generating a changelog:
	// both offline `mkit check --verbose` and `mkit check --db` must catch the drift!
	userPath := filepath.Join(projDir, "internal", "domain", "user_migrate.go")
	origUser, err := os.ReadFile(userPath)
	if err != nil {
		t.Fatalf("read user_migrate.go: %v", err)
	}
	editedUser := strings.Replace(string(origUser), `t.StringColumn("bio")`, "t.StringColumn(\"bio\")\n\tt.StringColumn(\"phone\").MaxLen(32)", 1)
	if err := os.WriteFile(userPath, []byte(editedUser), 0o644); err != nil {
		t.Fatalf("edit user_migrate.go: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"check", "--verbose"}, projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatal("expected mkit check --verbose to fail on migrator edit")
	}
	if !strings.Contains(stderr.String(), `column "phone" (string(32)) exists in migrators`) ||
		!strings.Contains(stderr.String(), "type: add_column") {
		t.Fatalf("unexpected verbose check output:\n%s", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatal("expected mkit check --db to fail on model drift")
	}
	if !strings.Contains(stderr.String(), `column "phone"`) {
		t.Fatalf("expected phone drift in check --db output:\n%s", stderr.String())
	}

	// 6. Restore user.go and hand-edit applied 0001_init.yml (max_len: 255 -> 120):
	// offline check catches drift; --db check catches BOTH checksum mismatch AND model drift!
	if err := os.WriteFile(userPath, origUser, 0o644); err != nil {
		t.Fatalf("restore user.go: %v", err)
	}
	migPath := filepath.Join(projDir, "migrations", "0001_init.yml")
	migBytes, err := os.ReadFile(migPath)
	if err != nil {
		t.Fatalf("read 0001_init.yml: %v", err)
	}
	if err := os.WriteFile(migPath, []byte(strings.Replace(string(migBytes), "max_len: 255", "max_len: 120", 1)), 0o644); err != nil {
		t.Fatalf("tamper 0001_init.yml: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"check"}, projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatal("expected offline mkit check to catch hand-edited YAML drift")
	}
	if !strings.Contains(stderr.String(), "max_len: 120 -> 255") {
		t.Fatalf("expected max_len: 120 -> 255 in offline check:\n%s", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db"}, dbFlagsArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatal("expected mkit check --db to catch checksum mismatch + drift")
	}
	if !strings.Contains(stderr.String(), "checksum mismatches (1): 0001_init") ||
		!strings.Contains(stderr.String(), "max_len: 120 -> 255") {
		t.Fatalf("expected both checksum mismatch and model drift in check --db:\n%s", stderr.String())
	}
}

func TestCLI_BundledProvidersDirectResolution(t *testing.T) {
	if !slices.Contains(sql.Drivers(), "pgx") {
		t.Fatalf("expected bundled pgx driver in sql.Drivers(), got %v", sql.Drivers())
	}
	if !slices.Contains(sql.Drivers(), "mysql") {
		t.Fatalf("expected bundled mysql driver in sql.Drivers(), got %v", sql.Drivers())
	}
	if !slices.Contains(sql.Drivers(), "sqlite") {
		t.Fatalf("expected bundled sqlite driver in sql.Drivers(), got %v", sql.Drivers())
	}
	if !mkit.HasProvider("postgres") || !mkit.HasProvider("postgresql") {
		t.Fatal("expected bundled postgres provider registered in cmd/mkit")
	}
	if !mkit.HasProvider("mysql") {
		t.Fatal("expected bundled mysql provider registered in cmd/mkit")
	}
	if !mkit.HasProvider("sqlite") || !mkit.HasProvider("sqlite3") {
		t.Fatal("expected bundled sqlite provider registered in cmd/mkit")
	}

	// Directory with NO go.mod at all — built-in postgres, mysql, and sqlite resolve directly in-process!
	standaloneDir := t.TempDir()
	plan, err := resolveDBExecution(standaloneDir, "up", 0, false, dbFlags{
		dsn: "postgres://user:pass@localhost:5432/app?sslmode=disable",
	})
	if err != nil {
		t.Fatalf("resolveDBExecution(postgres direct): %v", err)
	}
	if plan.UseHarness {
		t.Fatal("expected UseHarness=false for built-in postgres without custom provider_import")
	}
	if plan.Direct.DialectName != "postgres" {
		t.Fatalf("got dialect=%q, want postgres", plan.Direct.DialectName)
	}

	mysqlPlan, err := resolveDBExecution(standaloneDir, "up", 0, false, dbFlags{
		dsn: "mysql://user:pass@localhost:3306/app",
	})
	if err != nil {
		t.Fatalf("resolveDBExecution(mysql direct): %v", err)
	}
	if mysqlPlan.UseHarness {
		t.Fatal("expected UseHarness=false for built-in mysql without custom provider_import")
	}
	if mysqlPlan.Direct.DialectName != "mysql" {
		t.Fatalf("got dialect=%q, want mysql", mysqlPlan.Direct.DialectName)
	}

	sqlitePlan, err := resolveDBExecution(standaloneDir, "up", 0, true, dbFlags{
		dsn: filepath.Join(standaloneDir, "app.db"),
	})
	if err != nil {
		t.Fatalf("resolveDBExecution(sqlite direct): %v", err)
	}
	if sqlitePlan.UseHarness {
		t.Fatal("expected UseHarness=false for built-in sqlite without custom provider_import")
	}
	if sqlitePlan.Direct.DialectName != "sqlite" || !sqlitePlan.Direct.Force {
		t.Fatalf("got dialect=%q force=%v, want sqlite true", sqlitePlan.Direct.DialectName, sqlitePlan.Direct.Force)
	}

	// Unregistered provider without --provider-import fails clearly.
	if _, err := resolveDBExecution(standaloneDir, "up", 0, false, dbFlags{
		dsn:     "oracle://localhost/app",
		dialect: "oracle",
	}); err == nil || !strings.Contains(err.Error(), "not built into cmd/mkit") {
		t.Fatalf("expected clear error for unregistered provider, got %v", err)
	}

	// Passing an explicit --provider-import switches to the custom harness fallback.
	projDir := setupSampleProject(t)
	plan, err = resolveDBExecution(projDir, "up", 0, true, dbFlags{
		dsn:            filepath.Join(projDir, "app.db"),
		providerImport: "example.com/sampleapp/internal/sqliteprovider",
	})
	if err != nil {
		t.Fatalf("resolveDBExecution(custom provider_import): %v", err)
	}
	if !plan.UseHarness || plan.Harness.DialectName != "sqlite" || !plan.Harness.Force || plan.Harness.ProviderImport != "example.com/sampleapp/internal/sqliteprovider" {
		t.Fatalf("unexpected custom harness plan: %+v", plan)
	}
}

func TestNormalizeMySQLDSN(t *testing.T) {
	t.Run("mysql URL with default port and parseTime", func(t *testing.T) {
		got, err := normalizeMySQLDSN("mysql://root:s3cr3t@localhost/myapp")
		if err != nil {
			t.Fatalf("normalizeMySQLDSN: %v", err)
		}
		if !strings.HasPrefix(got, "root:s3cr3t@tcp(localhost:3306)/myapp") {
			t.Fatalf("got %q, want prefix root:s3cr3t@tcp(localhost:3306)/myapp", got)
		}
		if !strings.Contains(got, "parseTime=true") {
			t.Fatalf("expected parseTime=true in %q", got)
		}
	})

	t.Run("mysql URL with explicit port, special password chars, and query params", func(t *testing.T) {
		got, err := normalizeMySQLDSN("mysql://app:p%40ss%3A1@db.internal:3307/prod?tls=skip-verify&timeout=5s")
		if err != nil {
			t.Fatalf("normalizeMySQLDSN: %v", err)
		}
		if !strings.HasPrefix(got, "app:p@ss:1@tcp(db.internal:3307)/prod") {
			t.Fatalf("got %q", got)
		}
		if !strings.Contains(got, "parseTime=true") || !strings.Contains(got, "tls=skip-verify") || !strings.Contains(got, "timeout=5s") {
			t.Fatalf("expected merged query params in %q", got)
		}
	})

	t.Run("mysql URL respects explicit parseTime=false", func(t *testing.T) {
		got, err := normalizeMySQLDSN("mysql://root:pw@localhost:3306/app?parseTime=false")
		if err != nil {
			t.Fatalf("normalizeMySQLDSN: %v", err)
		}
		if strings.Contains(got, "parseTime=true") {
			t.Fatalf("should respect explicit parseTime=false, got %q", got)
		}
	})

	t.Run("native go-sql-driver DSN adds parseTime=true by default", func(t *testing.T) {
		got, err := normalizeMySQLDSN("app:pw@tcp(127.0.0.1:3306)/mydb?charset=utf8mb4")
		if err != nil {
			t.Fatalf("normalizeMySQLDSN: %v", err)
		}
		if !strings.Contains(got, "parseTime=true") || !strings.Contains(got, "charset=utf8mb4") {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("native DSN respects explicit parseTime=false", func(t *testing.T) {
		got, err := normalizeMySQLDSN("app:pw@tcp(127.0.0.1:3306)/mydb?parseTime=false")
		if err != nil {
			t.Fatalf("normalizeMySQLDSN: %v", err)
		}
		if strings.Contains(got, "parseTime=true") {
			t.Fatalf("should respect explicit parseTime=false, got %q", got)
		}
	})

	t.Run("invalid inputs never echo credentials", func(t *testing.T) {
		cases := []string{
			"",
			"mysql://user:SUPER_SECRET_PW@:badport/db",
			"mysql://user:SUPER_SECRET_PW@/db",
			"mysql://user:SUPER_SECRET_PW@localhost:3306/db?parseTime=notabool",
			"not-a-valid-dsn-SUPER_SECRET_PW",
		}
		for _, raw := range cases {
			_, err := normalizeMySQLDSN(raw)
			if err == nil {
				t.Errorf("expected error for %q, got nil", raw)
				continue
			}
			if strings.Contains(err.Error(), "SUPER_SECRET_PW") {
				t.Errorf("error leaked credential for %q: %v", raw, err)
			}
		}
	})
}

func TestNormalizeSQLiteDSN(t *testing.T) {
	t.Run("in-memory DSNs", func(t *testing.T) {
		for _, raw := range []string{":memory:", "sqlite://:memory:", "sqlite3://:memory:", "file::memory:?cache=shared"} {
			got, inMem, err := normalizeSQLiteDSN(raw)
			if err != nil {
				t.Fatalf("normalizeSQLiteDSN(%q): %v", raw, err)
			}
			if !inMem {
				t.Errorf("normalizeSQLiteDSN(%q): expected inMemory=true", raw)
			}
			if !strings.Contains(got, "foreign_keys") || !strings.Contains(got, "busy_timeout") {
				t.Errorf("normalizeSQLiteDSN(%q) = %q: missing default pragmas", raw, got)
			}
		}
	})

	t.Run("sqlite:// URL schemes and file paths", func(t *testing.T) {
		cases := []struct {
			raw        string
			wantPrefix string
		}{
			{"sqlite:///var/data/app.db", "/var/data/app.db?"},
			{"sqlite://./local.db", "./local.db?"},
			{"sqlite3:///tmp/app.sqlite3?mode=rwc", "/tmp/app.sqlite3?"},
			{"file:app.db?cache=shared", "file:app.db?"},
			{"./plain.db", "./plain.db?"},
		}
		for _, tc := range cases {
			got, inMem, err := normalizeSQLiteDSN(tc.raw)
			if err != nil {
				t.Fatalf("normalizeSQLiteDSN(%q): %v", tc.raw, err)
			}
			if inMem {
				t.Errorf("normalizeSQLiteDSN(%q): unexpected inMemory=true", tc.raw)
			}
			if !strings.HasPrefix(got, tc.wantPrefix) {
				t.Errorf("normalizeSQLiteDSN(%q) = %q, want prefix %q", tc.raw, got, tc.wantPrefix)
			}
			if !strings.Contains(got, "foreign_keys") || !strings.Contains(got, "busy_timeout") {
				t.Errorf("normalizeSQLiteDSN(%q) = %q: missing default pragmas", tc.raw, got)
			}
		}
	})

	t.Run("respects explicit pragma overrides", func(t *testing.T) {
		got, _, err := normalizeSQLiteDSN("app.db?_pragma=foreign_keys(0)&_pragma=busy_timeout(1000)")
		if err != nil {
			t.Fatalf("normalizeSQLiteDSN: %v", err)
		}
		if strings.Contains(got, "foreign_keys%281%29") || strings.Contains(got, "foreign_keys(1)") {
			t.Fatalf("should respect explicit foreign_keys(0), got %q", got)
		}
		if strings.Contains(got, "busy_timeout%285000%29") || strings.Contains(got, "busy_timeout(5000)") {
			t.Fatalf("should respect explicit busy_timeout(1000), got %q", got)
		}
	})

	t.Run("invalid inputs never echo raw DSN", func(t *testing.T) {
		for _, raw := range []string{"", "sqlite://", "sqlite://?mode=rwc", "app.db?bad=%ZZsecretpath"} {
			_, _, err := normalizeSQLiteDSN(raw)
			if err == nil {
				t.Errorf("expected error for %q", raw)
				continue
			}
			if strings.Contains(err.Error(), "secretpath") {
				t.Errorf("error leaked raw DSN: %v", err)
			}
		}
	})

	t.Run("live openBundledSQLite enables PRAGMA foreign_keys on file with spaces and :memory:", func(t *testing.T) {
		spacedDir := filepath.Join(t.TempDir(), "dir with spaces")
		if err := os.MkdirAll(spacedDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		dsns := []string{
			":memory:",
			"sqlite://:memory:",
			filepath.Join(spacedDir, "app.db"),
			"sqlite://" + filepath.Join(spacedDir, "url_app.db"),
		}
		for _, dsn := range dsns {
			norm, inMem, err := normalizeSQLiteDSN(dsn)
			if err != nil {
				t.Fatalf("normalizeSQLiteDSN(%q): %v", dsn, err)
			}
			db, err := sql.Open("sqlite", norm)
			if err != nil {
				t.Fatalf("sql.Open(%q): %v", dsn, err)
			}
			if inMem {
				db.SetMaxOpenConns(1)
			}
			var fk int
			if err := db.QueryRow("PRAGMA foreign_keys;").Scan(&fk); err != nil {
				_ = db.Close()
				t.Fatalf("PRAGMA foreign_keys on %q: %v", dsn, err)
			}
			_ = db.Close()
			if fk != 1 {
				t.Errorf("PRAGMA foreign_keys on %q = %d, want 1", dsn, fk)
			}
		}
	})
}

func TestCLI_DirectInProcessUpDownStatusAndCheckDB(t *testing.T) {
	// 1. Generate changelogs in a Go project, then run direct up/status/down from
	//    a completely standalone directory with NO go.mod (like a Docker image!)
	//    using cmd/mkit's built-in pure-Go SQLite provider and automatic DSN inference.
	projDir := setupSampleProject(t)
	var stdout, stderr bytes.Buffer
	if err := run([]string{"init", "--dir", "./migrations", "--pkg", "./internal/domain/..."}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("init: %v\nstderr: %s", err, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "init"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("generate: %v\nstderr: %s", err, stderr.String())
	}

	// Copy generated YAML into a non-Go container-like directory (zero go.mod!).
	containerDir := t.TempDir()
	migDir := filepath.Join(containerDir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatalf("mkdir migrations: %v", err)
	}
	migRaw, err := os.ReadFile(filepath.Join(projDir, "migrations", "0001_init.yml"))
	if err != nil {
		t.Fatalf("read 0001_init.yml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "0001_init.yml"), migRaw, 0o644); err != nil {
		t.Fatalf("copy 0001_init.yml: %v", err)
	}

	dbPath := filepath.Join(containerDir, "prod.db")
	directArgs := []string{"--dsn", dbPath}

	// Direct status on a fresh DB reports pending and MUST NOT create mkit_migrations.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"status"}, directArgs...), containerDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("direct mkit status (fresh DB) failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "0001") || !strings.Contains(stdout.String(), "pending") {
		t.Fatalf("unexpected direct status output on fresh DB:\n%s", stdout.String())
	}
	// Direct down on a fresh DB fails with ErrNoAppliedMigrations and MUST NOT create mkit_migrations.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"down"}, directArgs...), containerDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrNoAppliedMigrations) {
		t.Fatalf("direct mkit down (fresh DB) = %v, want ErrNoAppliedMigrations", err)
	}
	freshDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open fresh sqlite DB: %v", err)
	}
	var hasTracking bool
	if err := freshDB.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'mkit_migrations');`).Scan(&hasTracking); err != nil {
		_ = freshDB.Close()
		t.Fatalf("query sqlite_master: %v", err)
	}
	_ = freshDB.Close()
	if hasTracking {
		t.Fatal("status and down must not create mkit_migrations on a fresh database")
	}

	// Direct up (no --provider-import, no --dialect, no go.mod!).
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"up"}, directArgs...), containerDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("direct mkit up failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Applied 0001_init") {
		t.Fatalf("unexpected direct up output:\n%s", stdout.String())
	}

	// Direct status.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"status"}, directArgs...), containerDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("direct mkit status failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "0001") || !strings.Contains(stdout.String(), "applied") {
		t.Fatalf("unexpected direct status output:\n%s", stdout.String())
	}

	// Direct down.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"down"}, directArgs...), containerDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("direct mkit down failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "Rolled back 0001_init") {
		t.Fatalf("unexpected direct down output:\n%s", stdout.String())
	}

	// Direct down again when tracking table is empty fails identically with ErrNoAppliedMigrations.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"down"}, directArgs...), containerDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrNoAppliedMigrations) {
		t.Fatalf("second direct mkit down = %v, want ErrNoAppliedMigrations", err)
	}

	// 2. Direct `mkit check --db` against projDir with NO --provider-import / --dialect!
	projDB := filepath.Join(projDir, "direct_check.db")
	projDirectArgs := []string{"--dsn", projDB}

	// Before up -> pending migration caught.
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db"}, projDirectArgs...), projDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrNotSynced) {
		t.Fatalf("expected ErrNotSynced before up, got %v (stderr=%s)", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "pending migrations (1): 0001_init") {
		t.Fatalf("unexpected direct check --db output before up:\n%s", stderr.String())
	}

	// Apply directly, then check --db passes!
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"up"}, projDirectArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("direct up in projDir: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db"}, projDirectArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("expected direct check --db to pass after up: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "OK: database, changelogs, and 2 migrator(s) are in sync.") {
		t.Fatalf("unexpected direct check --db OK output:\n%s", stdout.String())
	}

	// Edit migrator without generating -> direct check --db --verbose catches drift + prints YAML!
	userPath := filepath.Join(projDir, "internal", "domain", "user_migrate.go")
	origUser, err := os.ReadFile(userPath)
	if err != nil {
		t.Fatalf("read user_migrate.go: %v", err)
	}
	if err := os.WriteFile(userPath, []byte(strings.Replace(string(origUser), `t.StringColumn("bio")`, "t.StringColumn(\"bio\")\n\tt.StringColumn(\"nickname\")", 1)), 0o644); err != nil {
		t.Fatalf("edit user_migrate.go: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"check", "--db", "--verbose"}, projDirectArgs...), projDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrNotSynced) {
		t.Fatalf("expected ErrNotSynced on model drift, got %v", err)
	}
	if !strings.Contains(stderr.String(), `column "nickname"`) || !strings.Contains(stderr.String(), "type: add_column") {
		t.Fatalf("unexpected direct check --db --verbose output:\n%s", stderr.String())
	}
}

func TestCLI_GenerateEmptyAndRawSQLPreview(t *testing.T) {
	workDir := t.TempDir()
	var stdout, stderr bytes.Buffer

	// 1. mkit generate --empty --dry-run works without any Go models or go.mod.
	if err := run([]string{"generate", "enable_rls", "--empty", "--dry-run"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("generate --empty --dry-run: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "0001_enable_rls.yml") {
		t.Fatalf("unexpected dry-run output:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(workDir, "migrations", "0001_enable_rls.yml")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write file")
	}

	// 2. mkit generate --empty writes a valid numbered raw_sql template file with transactional: true.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "enable_rls", "--empty"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("generate --empty: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Created empty changelog: 0001_enable_rls.yml") {
		t.Fatalf("unexpected generate --empty output:\n%s", stdout.String())
	}
	mig1 := filepath.Join(workDir, "migrations", "0001_enable_rls.yml")
	mig1Raw, err := os.ReadFile(mig1)
	if err != nil {
		t.Fatalf("expected 0001_enable_rls.yml to exist: %v", err)
	}
	for _, want := range []string{"transactional: true", "- type: raw_sql", "# dialect: postgres", "up: []", "down: []"} {
		if !strings.Contains(string(mig1Raw), want) {
			t.Fatalf("generated --empty file missing %q:\n%s", want, mig1Raw)
		}
	}

	// 3. Populate 0001 with non-transactional reversible raw_sql, 0002 with down: [] no-op, 0003 with irreversible raw_sql.
	if err := os.WriteFile(mig1, []byte(`version: 1
name: enable_rls
transactional: false
operations:
  - type: raw_sql
    dialect: postgres
    up:
      - CREATE INDEX CONCURRENTLY "idx_users_email" ON "users" ("email");
    down:
      - DROP INDEX CONCURRENTLY "idx_users_email";
`), 0o644); err != nil {
		t.Fatalf("write 0001: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "backfill_roles", "--empty"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("generate --empty 0002: %v", err)
	}
	mig2 := filepath.Join(workDir, "migrations", "0002_backfill_roles.yml")
	if err := os.WriteFile(mig2, []byte(`version: 1
name: backfill_roles
operations:
  - type: raw_sql
    up:
      - UPDATE "users" SET "role" = 'member' WHERE "role" IS NULL;
    down: []
`), 0o644); err != nil {
		t.Fatalf("write 0002: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"generate", "prune_legacy", "--empty"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("generate --empty 0003: %v", err)
	}
	mig3 := filepath.Join(workDir, "migrations", "0003_prune_legacy.yml")
	if err := os.WriteFile(mig3, []byte(`version: 1
name: prune_legacy
operations:
  - type: raw_sql
    up:
      - DELETE FROM "legacy_rows";
`), 0o644); err != nil {
		t.Fatalf("write 0003: %v", err)
	}

	// 4. Preview 0001 --down shows non-transactional header and UP + DOWN SQL.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0001", "--dialect", "postgres", "--down"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("preview 0001 --down: %v\nstderr: %s", err, stderr.String())
	}
	out1 := stdout.String()
	for _, want := range []string{
		"-- [UP] 0001_enable_rls.yml (postgres, non-transactional)",
		`CREATE INDEX CONCURRENTLY "idx_users_email" ON "users" ("email");`,
		"-- [DOWN] 0001_enable_rls.yml (postgres, non-transactional)",
		`DROP INDEX CONCURRENTLY "idx_users_email";`,
	} {
		if !strings.Contains(out1, want) {
			t.Errorf("preview 0001 missing %q\nfull output:\n%s", want, out1)
		}
	}

	// 5. Preview 0002 --down prints -- (no-op) for explicit down: [].
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0002", "--dialect", "postgres", "--down"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("preview 0002 --down: %v", err)
	}
	if !strings.Contains(stdout.String(), "-- [DOWN] 0002_backfill_roles.yml (postgres)\n-- (no-op)") {
		t.Fatalf("expected -- (no-op) for 0002 down:\n%s", stdout.String())
	}

	// 6. Preview 0003 (UP only) succeeds cleanly; 0003 --down reports -- IRREVERSIBLE:.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0003", "--dialect", "postgres"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("preview 0003 (UP): %v", err)
	}
	if !strings.Contains(stdout.String(), `DELETE FROM "legacy_rows";`) || strings.Contains(stdout.String(), "IRREVERSIBLE") {
		t.Fatalf("unexpected UP-only preview 0003:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"preview", "0003", "--dialect", "postgres", "--down"}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("preview 0003 --down: %v", err)
	}
	if !strings.Contains(stdout.String(), "-- IRREVERSIBLE:") {
		t.Fatalf("expected -- IRREVERSIBLE: notice in preview 0003 --down:\n%s", stdout.String())
	}
}

func TestCLI_UpAndDownForceBypassChecksum(t *testing.T) {
	// 1. Direct in-process SQLite mode (no go.mod).
	workDir := t.TempDir()
	migDir := filepath.Join(workDir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatalf("mkdir migrations: %v", err)
	}

	mig1Path := filepath.Join(migDir, "0001_init.yml")
	mig1YAML := `version: 1
name: init
operations:
  - type: create_table
    table: users
    table_def:
      name: users
      columns:
        - name: id
          type: int64
          primary_key: true
          auto_increment: true
          not_null: true
        - name: email
          type: string
          not_null: true
`
	mig2Path := filepath.Join(migDir, "0002_add_bio.yml")
	mig2YAML := `version: 1
name: add_bio
operations:
  - type: add_column
    table: users
    column:
      name: bio
      type: string
`
	if err := os.WriteFile(mig1Path, []byte(mig1YAML), 0o644); err != nil {
		t.Fatalf("write 0001: %v", err)
	}
	if err := os.WriteFile(mig2Path, []byte(mig2YAML), 0o644); err != nil {
		t.Fatalf("write 0002: %v", err)
	}

	dbPath := filepath.Join(workDir, "force.db")
	var stdout, stderr bytes.Buffer

	// Apply 0001 only.
	if err := run([]string{"up", "--steps", "1", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("initial up --steps 1: %v\nstderr: %s", err, stderr.String())
	}

	// Tamper with applied 0001_init.yml.
	if err := os.WriteFile(mig1Path, []byte(mig1YAML+"# modified after apply\n"), 0o644); err != nil {
		t.Fatalf("tamper 0001: %v", err)
	}

	// Normal up & down fail with ErrChecksumMismatch.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"up", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrChecksumMismatch) {
		t.Fatalf("up without --force = %v, want ErrChecksumMismatch", err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"down", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); !errors.Is(err, mkit.ErrChecksumMismatch) {
		t.Fatalf("down without --force = %v, want ErrChecksumMismatch", err)
	}

	// `mkit up --force` succeeds and applies 0002.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"up", "--force", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("up --force failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Applied 0002_add_bio") {
		t.Fatalf("unexpected up --force output:\n%s", stdout.String())
	}

	// `mkit down --force 2` (flag BEFORE positional step count) rolls back both 0002 and 0001.
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"down", "--force", "2", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("down --force 2 failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Rolled back 0002_add_bio") || !strings.Contains(stdout.String(), "Rolled back 0001_init") {
		t.Fatalf("unexpected down --force 2 output:\n%s", stdout.String())
	}

	// Re-applying without --force now works cleanly (mismatched row was deleted by rollback).
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"up", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("up after forced rollback failed: %v\nstderr: %s", err, stderr.String())
	}

	// Also verify positional step BEFORE --force (`mkit down 1 --force`).
	if err := os.WriteFile(mig1Path, []byte(mig1YAML+"# modified again\n"), 0o644); err != nil {
		t.Fatalf("tamper 0001 again: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"down", "1", "--force", "--dsn", dbPath}, workDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("down 1 --force failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Rolled back 0002_add_bio") {
		t.Fatalf("unexpected down 1 --force output:\n%s", stdout.String())
	}

	// 2. Custom --provider-import harness mode also forwards --force for up and down.
	projDir := setupSampleProject(t)
	if err := run([]string{"init", "--dir", "./migrations", "--pkg", "./internal/domain/..."}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("init projDir: %v", err)
	}
	if err := run([]string{"generate", "init"}, projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("generate projDir: %v", err)
	}
	projDB := filepath.Join(projDir, "harness_force.db")
	harnessArgs := []string{"--dsn", projDB, "--provider-import", "example.com/sampleapp/internal/sqliteprovider"}

	if err := run(append([]string{"up"}, harnessArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("harness up: %v\nstderr: %s", err, stderr.String())
	}
	projMig1 := filepath.Join(projDir, "migrations", "0001_init.yml")
	origProjMig1, err := os.ReadFile(projMig1)
	if err != nil {
		t.Fatalf("read proj 0001: %v", err)
	}
	if err := os.WriteFile(projMig1, append(origProjMig1, []byte("# edited\n")...), 0o644); err != nil {
		t.Fatalf("tamper proj 0001: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"down"}, harnessArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err == nil {
		t.Fatal("expected harness down without --force to fail on checksum mismatch")
	}

	stdout.Reset()
	stderr.Reset()
	if err := run(append([]string{"down", "--force"}, harnessArgs...), projDir, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("harness down --force failed: %v\nstderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Rolled back 0001_init") {
		t.Fatalf("unexpected harness down --force output:\n%s", stdout.String())
	}
}
