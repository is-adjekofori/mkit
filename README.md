# mkit (Migration Kit)

[![Go Reference](https://pkg.go.dev/badge/github.com/is-adjekofori/mkit.svg)](https://pkg.go.dev/github.com/is-adjekofori/mkit)
[![CI](https://github.com/is-adjekofori/mkit/actions/workflows/ci.yml/badge.svg)](https://github.com/is-adjekofori/mkit/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/github/go-mod/go-version/is-adjekofori/mkit)](go.mod)
[![License](https://img.shields.io/github/license/is-adjekofori/mkit)](LICENSE)

`mkit` is a declarative, vendor-agnostic SQL schema and migration toolkit for Go.

Instead of hand-writing imperative migration scripts or maintaining a full ORM, each table's **current** schema is declared as a plain Go `Migrate*` function inside a `*_migrate.go` file (mirroring Go's `*_test.go` convention). `mkit` diffs your migrators against versioned, human-editable YAML changelogs, prompts interactively to disambiguate renames from drops, and renders/applies vendor SQL on the fly.

## How It Works

1. **Declare current state in `*_migrate.go` files** — Write exported `Migrate*` functions matching `mkit.Migrator` (`func(t *mkit.TableBuilder)`). Domain structs stay pure Go with zero `mkit` coupling, and you never write `Drop` or `Rename` steps in Go code.
2. **Generate upward YAML changelogs** — `mkit generate <name>` replays existing YAML changelogs to reconstruct the previous schema, diffs it against your migrators, asks interactively about potential table/column renames, and writes the next numbered `.yml` changelog.
3. **Review, edit, and preview offline** — Changelogs are readable, editable YAML files containing upward operations only. Use `mkit preview <version> [--down]` to inspect the rendered upward SQL and inferred rollback SQL without connecting to a database.
4. **Apply and verify on the fly** — Apply pending migrations or check for drift using the `mkit` CLI or by embedding `mkit.Runner` in your application. All SQL rendering, transactions, and migration-history tracking are completely isolated behind vendor `mkit.Provider` implementations.

### Package Layout

| Package                                                                  | Responsibility                                                                                                                                                             |
| ------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `github.com/is-adjekofori/mkit`                                          | Core schema builder, diff/replay engine, YAML store, drift detection, `Runner`, `Dialect`, and `Provider` contracts. Contains **zero** SQL or `database/sql` dependencies. |
| [`github.com/is-adjekofori/mkit/dialect/postgres`](./dialect/postgres)   | PostgreSQL `Dialect` (offline SQL renderer) and SQL-driver-free `Provider` over standard `*sql.DB`.                                                                        |
| [`github.com/is-adjekofori/mkit/dialect/mysql`](./dialect/mysql)         | MySQL 8.0+ `Dialect` (offline SQL renderer) and SQL-driver-free `Provider` over standard `*sql.DB`.                                                                        |
| [`github.com/is-adjekofori/mkit/dialect/sqlite`](./dialect/sqlite)       | SQLite 3.35+ `Dialect` (offline SQL renderer with automatic table rebuilds) and SQL-driver-free `Provider` over standard `*sql.DB`.                                        |
| `github.com/is-adjekofori/mkit/cmd/mkit`                                 | Developer CLI with built-in pure-Go PostgreSQL (`pgx/v5/stdlib`), MySQL (`go-sql-driver/mysql`), and SQLite (`modernc.org/sqlite`) execution, plus optional `--provider-import`. |

---

## Installation

Add `mkit` to your Go module:

```bash
go get github.com/is-adjekofori/mkit
```

Install the `mkit` CLI:

```bash
go install github.com/is-adjekofori/mkit/cmd/mkit@latest
```

---

## Quick Start

### 1. Initialize your project

Run `mkit init` at your repository root to create `mkit.config.yml` and your migrations directory:

```bash
mkit init --pkg ./internal/schema --dsn-env DATABASE_URL
```

This creates `./migrations` and a starter `mkit.config.yml`:

```yaml
# mkit configuration — https://github.com/is-adjekofori/mkit
migrations_dir: ./migrations
numbering: sequential
packages:
  - ./internal/schema
dsn_env: DATABASE_URL
```

### 2. Declare `Migrate*` functions in `*_migrate.go` files

Write exported `Migrate*` functions matching `func(t *mkit.TableBuilder)` inside any `*_migrate.go` file in a non-`main` package (for example, `internal/schema/users_migrate.go` or alongside your domain files):

```go
// internal/schema/users_migrate.go
package schema

import "github.com/is-adjekofori/mkit"

func MigrateUsers(t *mkit.TableBuilder) {
	t.TableName("users")
	t.Int64Column("id").PrimaryKey().AutoIncrement(false)
	t.StringColumn("email").MaxLen(255).NotNull().Unique()
	t.EnumColumn("role", "member", "admin").NotNull().Default("'member'")
	t.DateTimeColumn("created_at").NotNull().Default("now()")
}

func MigratePosts(t *mkit.TableBuilder) {
	t.TableName("posts")
	t.Int64Column("id").PrimaryKey().AutoIncrement(false)
	t.Int64Column("user_id").NotNull().
		References("users", "id").
		OnDelete(mkit.Cascade)
	t.StringColumn("title").MaxLen(200).NotNull()
	t.BoolColumn("published").NotNull().Default("false")
	t.DateTimeColumn("created_at").NotNull().Default("now()")

	t.Index("", "user_id", "published")
}
```

**Migrator discovery rules for the CLI (mirrors Go's `*_test.go` convention):**

- Only files ending in **`_migrate.go`** (strictly `*_migrate.go`) are scanned.
- Only top-level (non-method, non-generic) exported functions named **`Migrate`** or **`Migrate<X>...`** (where the character immediately after `Migrate` is not lowercase—e.g. `MigrateUsers`, `Migrate_users`, `Migrate2FA`; names like `Migrated` are ignored) with signature **`func(*mkit.TableBuilder)`** are discovered.
- Unexported helper functions in the same file (for example, `func addTimestamps(t *mkit.TableBuilder)`) are ignored silently.
- Files must live in an importable **non-`main`** package inside your Go module.
- Columns are **nullable by default** unless `.NotNull()` or `.PrimaryKey()` is called.

### 3. Inspect and generate your first changelog

Verify that `mkit` discovers and validates your migrators (add `--verbose` to also print the collected schema YAML):

```bash
mkit inspect
```

Generate the first YAML changelog:

```bash
mkit generate initial_schema
# Created changelog: 0001_initial_schema.yml (3 operations)
```

This writes `migrations/0001_initial_schema.yml`:

```yaml
# Generated by mkit — upward-only declarative schema changelog.
# ...
version: 1
name: initial_schema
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
        # ...
  - type: create_table
    table: posts
    table_def:
      # ...
  - type: create_index
    table: posts
    index:
      name: idx_posts_user_id_published
      columns:
        - user_id
        - published
```

### 4. Preview SQL offline

Inspect the exact SQL that will run for a specific version — no database connection required:

```bash
# Show UP SQL (pass --dialect postgres, --dialect mysql, or --dialect sqlite)
mkit preview 0001 --dialect postgres

# Show both UP and inferred DOWN (rollback) SQL
mkit preview 0001 --dialect postgres --down
```

_(If you set `dialect: postgres`, `dialect: mysql`, or `dialect: sqlite` in `mkit.config.yml`, you can omit `--dialect`.)_

### 5. Apply, check status, and roll back

Point `DATABASE_URL` (or pass `--dsn`) at your PostgreSQL, MySQL, or SQLite database:

```bash
export DATABASE_URL="postgres://postgres:postgres@localhost:5432/myapp?sslmode=disable"
# or for MySQL:
# export DATABASE_URL="mysql://root:secret@localhost:3306/myapp"
# or for SQLite:
# export DATABASE_URL="./myapp.db"

mkit status     # shows 0001_initial_schema as pending (read-only)
mkit up         # applies all pending changelogs in order
mkit status     # shows 0001_initial_schema as applied
mkit down       # rolls back the most recent migration (default: 1 step)
```

Because `cmd/mkit` bundles pure-Go drivers for PostgreSQL (`pgx/v5/stdlib`), MySQL (`go-sql-driver/mysql`), and SQLite (`modernc.org/sqlite`), `up`, `down`, `status`, and `check --db` work out of the box for all three engines with zero CGO and no driver configuration.

---

## Declaring Schemas (`TableBuilder` API)

### Column Types

All column methods on `*mkit.TableBuilder` return a `*mkit.ColumnBuilder` for fluent chaining.

| Builder Method               | Canonical Type | PostgreSQL SQL        | MySQL 8.0+ SQL           | SQLite 3.35+ SQL     | Notes                                                                |
| ---------------------------- | -------------- | --------------------- | ------------------------ | -------------------- | -------------------------------------------------------------------- |
| `StringColumn(name)`         | `string`       | `TEXT` / `VARCHAR(n)` | `TEXT` / `VARCHAR(n)`    | `TEXT`               | Use `.MaxLen(n)` for `VARCHAR(n)` (required on MySQL key columns)    |
| `IntColumn(name)`            | `int`          | `INTEGER`             | `INT`                    | `INTEGER`            | Supports `.AutoIncrement(strict)`                                    |
| `Int64Column(name)`          | `int64`        | `BIGINT`              | `BIGINT`                 | `INTEGER`            | Supports `.AutoIncrement(strict)`                                    |
| `Float64Column(name)`        | `float64`      | `DOUBLE PRECISION`    | `DOUBLE`                 | `REAL`               |                                                                      |
| `DecimalColumn(name, p, s)`  | `decimal`      | `NUMERIC(p, s)`       | `DECIMAL(p, s)`          | `NUMERIC`            | Requires `p > 0`, `0 <= s <= p`                                      |
| `BoolColumn(name)`           | `bool`         | `BOOLEAN`             | `BOOLEAN`                | `INTEGER`            |                                                                      |
| `DateTimeColumn(name)`       | `datetime`     | `TIMESTAMPTZ`         | `DATETIME(6)`            | `TEXT`               | TZ-aware on PG, microsecond on MySQL, ISO-8601 UTC string on SQLite  |
| `DateColumn(name)`           | `date`         | `DATE`                | `DATE`                   | `TEXT`               | Calendar date                                                        |
| `BytesColumn(name)`          | `bytes`        | `BYTEA`               | `LONGBLOB`               | `BLOB`               | Binary data                                                          |
| `UUIDColumn(name)`           | `uuid`         | `UUID`                | `CHAR(36)`               | `TEXT`               |                                                                      |
| `JSONColumn(name)`           | `json`         | `JSONB`               | `JSON`                   | `TEXT`               |                                                                      |
| `EnumColumn(name, vals...)`  | `enum`         | `TEXT` + `CHECK`      | `VARCHAR(255)` + `CHECK` | `TEXT` + `CHECK`     | Editable without rebuilding enum types; requires ≥ 1 unique value    |
| `CustomColumn(name, rawSQL)` | `custom`       | `<rawSQL>` verbatim   | `<rawSQL>` verbatim      | `<rawSQL>` verbatim  | Escape hatch for vendor-specific types (e.g. `INET`, `VECTOR(1536)`) |

### Column Modifiers (`*ColumnBuilder`)

```go
t.StringColumn("slug").
	MaxLen(120).
	NotNull().
	Unique().
	Index().
	Default("'untitled'").
	Check("char_length(slug) > 0")
```

- `.PrimaryKey()` — Marks the column as the table's primary key and implies `.NotNull()`.
- `.AutoIncrement(strict bool)` — Marks an `IntColumn` or `Int64Column` as auto-incrementing. When `strict` is `true`, requests strict auto-generation that disallows explicit insert values where supported (for example, `GENERATED ALWAYS AS IDENTITY` vs `GENERATED BY DEFAULT AS IDENTITY` in PostgreSQL; dialects whose engine lacks a strict mode, such as MySQL `AUTO_INCREMENT` and SQLite `AUTOINCREMENT`, ignore `strict`). Cannot be combined with `.Default(...)` or `.Generated*()`.
- `.GeneratedStored(expr)` — Declares a stored generated column (`GENERATED ALWAYS AS (<expr>) STORED`). Cannot be combined with `.Default(...)` or `.AutoIncrement(...)`.
- `.GeneratedVirtual(expr)` — Declares a virtual generated column (`GENERATED ALWAYS AS (<expr>) VIRTUAL`, supported on PostgreSQL 18+, SQLite 3.31+, and MySQL 5.7+). Cannot be combined with `.Default(...)` or `.AutoIncrement(...)`.
- `.NotNull()` — Marks the column `NOT NULL` (columns are nullable by default).
- `.Unique()` — Adds a single-column `UNIQUE` constraint (`uq_<table>_<col>`).
- `.Index()` — Adds a single-column non-unique index (`idx_<table>_<col>`).
- `.Default(expr)` — Raw SQL `DEFAULT` expression. String literals must include SQL single quotes (e.g. `"'active'"`), while SQL functions/keywords do not (e.g. `"now()"`, `"true"`, `"0"`).
- `.MaxLen(n)` — Maximum character length for `StringColumn` (`n > 0`).
- `.Check(expr)` — Column-level SQL `CHECK` expression.
- `.References(refTable, refColumn)` — Adds a foreign key from this column and returns a `*mkit.ForeignKeyBuilder`.

Example using generated columns:

```go
func MigrateOrderItems(t *mkit.TableBuilder) {
	t.TableName("order_items")
	t.Int64Column("id").PrimaryKey().AutoIncrement(true)
	t.DecimalColumn("unit_price", 10, 2).NotNull()
	t.IntColumn("quantity").NotNull()
	t.DecimalColumn("line_total", 12, 2).GeneratedStored("unit_price * quantity").NotNull().Index()
	t.StringColumn("tier").MaxLen(32).GeneratedVirtual("CASE WHEN quantity >= 10 THEN 'bulk' ELSE 'standard' END")
}
```

### Foreign Keys (`*ForeignKeyBuilder`)

Declare foreign keys inline via `.References(...)` or at the table level via `t.ForeignKey(column, refTable, refColumn)`:

```go
t.Int64Column("author_id").
	References("users", "id").
	OnDelete(mkit.SetNull).
	OnUpdate(mkit.Cascade).
	ConstraintName("fk_posts_author")
```

Available referential actions: `mkit.NoAction`, `mkit.Restrict`, `mkit.Cascade`, `mkit.SetNull`, `mkit.SetDefault`.

### Table-Level Constraints & Indexes (`*IndexBuilder`)

Passing an empty name (`""`) generates a deterministic default name (for column-only indexes; expression indexes require an explicit name):

```go
func MigrateMemberships(t *mkit.TableBuilder) {
	t.TableName("memberships")
	t.Int64Column("org_id").NotNull().References("orgs", "id").OnDelete(mkit.Cascade)
	t.Int64Column("user_id").NotNull().References("users", "id").OnDelete(mkit.Cascade)
	t.IntColumn("seat_number").NotNull()
	t.StringColumn("invite_code").MaxLen(64)
	t.JSONColumn("metadata")
	t.DateTimeColumn("created_at").NotNull()
	t.DateTimeColumn("deleted_at")

	t.PrimaryKey("org_id", "user_id")                                 // composite PK (marks columns NOT NULL)
	t.Unique("", "org_id", "seat_number")                             // default: uq_memberships_org_id_seat_number
	t.Check("", "seat_number > 0")                                    // default: chk_memberships_1
	t.Index("", "user_id")                                            // default: idx_memberships_user_id
	t.UniqueIndex("uidx_memberships_invite", "org_id", "invite_code").
		NullsNotDistinct().
		Where("deleted_at IS NULL")

	// Multi-column sort order, covering columns (INCLUDE), and partial predicate:
	t.Index("idx_memberships_feed").
		Col("org_id").
		Col("created_at").Desc().NullsLast().
		Include("seat_number").
		Where("deleted_at IS NULL")

	// Access method (GIN/GiST/SPGiST/Hash/BRIN/BTree) and operator class:
	t.Index("idx_memberships_meta", "metadata").
		Method(mkit.IndexGIN).
		OpClass("jsonb_path_ops")

	// Expression index (explicit name required):
	t.UniqueIndex("uidx_memberships_lower_invite").
		Expr("lower(invite_code)")
}
```

Available `*IndexBuilder` methods:
- `.Col(name)` / `.Expr(sqlExpr)` — Append column or raw SQL expression keys.
- `.Asc()` / `.Desc()` / `.NullsFirst()` / `.NullsLast()` / `.OpClass(name)` — Apply sort order, NULL ordering, or operator class to the most recently added key.
- `.Method(mkit.IndexMethod)` — Set access method (`IndexBTree`, `IndexGIN`, `IndexGiST`, `IndexSPGiST`, `IndexHash`, `IndexBRIN`).
- `.Include(cols...)` — Append non-key covering columns (`INCLUDE (...)`).
- `.Where(predicate)` — Set a partial (filtered) index predicate (`WHERE ...`).
- `.NullsNotDistinct()` — Treat `NULL` values as equal in a unique index (`NULLS NOT DISTINCT`).

**Schema validation (`mkit.Collect`) guarantees:**

- Every foreign key references a registered table and existing column.
- Tables are topologically sorted (parents before children); self-referencing FKs are allowed, while multi-table FK cycles return `ErrInvalidSchema`.
- Column-level `.PrimaryKey()` and table-level `t.PrimaryKey(...)` cannot be mixed on the same table.
- Index names are unique across the entire schema, expression indexes have explicit names, `NullsNotDistinct()` is only used on unique indexes, and `Include` columns exist and do not duplicate plain key columns.

---

## Evolving Schemas, Renames, and Editing YAML

### Interactive Rename Detection

Because Go migrators only declare their current state, removing column `full_name` and adding `display_name` is inherently ambiguous (was it a rename or a drop + add?).

Whenever `mkit generate` sees both removed and newly added table or column names, it asks interactively:

```text
Table "users": column "full_name" is no longer present, and new columns were found.
Was column "full_name" dropped or renamed?
  [0] Dropped (DROP COLUMN "full_name")
  [1] Renamed to "display_name"
Choice [0]: 1
```

In non-interactive scripts or CI, pass `--no-prompt` to skip prompts and treat unmatched removals as drops.

### Rules for Editing YAML Changelogs

Generated YAML files include a reminder header with these rules:

- **Before applying:** You may review and hand-edit the YAML file (for example, adjusting a default or constraint). `mkit` decodes YAML with strict field checking (`KnownFields`), so typos are caught immediately on load or replay.
- **After applying:** **Do not edit** a changelog that has already been applied to a database. `mkit` stores a SHA-256 checksum of each file's bytes and fails with `ErrChecksumMismatch` if an applied file is modified. Instead, update your Go `Migrator` function and run `mkit generate <name>` to create a new migration.
- **Keep migrators and changelogs aligned:** If a pre-apply edit changes the resulting schema, make the matching change in your Go `Migrator` function. Otherwise `mkit check` / `Runner.CheckSync` will report drift, and the next `mkit generate` will emit corrective operations.

### Custom `raw_sql` & Non-Transactional Migrations

For data backfills, Row-Level Security (RLS) policies, extensions, triggers, views, or statements PostgreSQL forbids inside a transaction, you can use `type: raw_sql` either **standalone** or **inline** between generated schema operations:

```bash
# Create a numbered raw_sql template (defaults to transactional: true) without scanning Go migrators:
mkit generate enable_users_rls --empty
```

```yaml
version: 1
name: enable_users_rls
transactional: true # set to false for statements forbidden in transactions (e.g. CONCURRENTLY / VACUUM)
operations:
  - type: raw_sql
    # dialect: postgres # optional dialect guard
    up:
      - ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;
      - |
        CREATE POLICY "users_tenant_isolation" ON "users"
        USING (tenant_id = current_setting('app.tenant_id')::bigint);
    down:
      - DROP POLICY IF EXISTS "users_tenant_isolation" ON "users";
      - ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;
```

- **Inline backfills:** Insert a `raw_sql` operation between generated operations before applying (for example, `add_column` nullable → `raw_sql` `UPDATE` backfill → `alter_column` `not_null: true`). `mkit.Replay` treats `raw_sql` as a schema no-op, so `mkit check` reports zero drift.
- **Rollback semantics (`down`):**
  - `down: [...]` — runs those statements on rollback.
  - `down: []` — explicit reversible no-op on rollback.
  - `down` omitted — marks the migration **irreversible** (`mkit down` / `Runner.Down` fail with `ErrIrreversibleMigration`; `mkit preview <version>` still renders UP SQL and `--down` prints `-- IRREVERSIBLE:`).
- **Rule:** Do not use `raw_sql` to create, alter, or drop tables/columns managed by your Go `Migrator` functions, since `Replay` does not parse raw SQL into schema state.

### Numbering Styles

- `sequential` _(default)_ — `0001_init.yml`, `0002_add_posts.yml`. Clean and compact for solo projects and small teams.
- `timestamp` — `20261225033000_init.yml` (UTC `YYYYMMDDHHMMSS`). Helpful on larger teams to avoid version collisions across parallel feature branches.

Configure via `numbering: timestamp` in `mkit.config.yml` or `--numbering timestamp` on `mkit init` / `mkit generate`.

---

## Configuration (`mkit.config.yml`)

All fields are optional; CLI flags always override values from `mkit.config.yml`. Unknown YAML keys are rejected to catch typos early.

```yaml
# Explicit dialect/provider name (e.g. "postgres", "mysql", "sqlite").
# Required for offline "mkit preview"; optional for DB commands when inferable from DSN.
dialect: postgres

# Optional Go import path for a third-party mkit.Provider package.
# Omit for built-in PostgreSQL, MySQL, and SQLite support.
# provider_import: github.com/acme/mkit-cockroachdb

# Directory storing numbered YAML changelogs (default: ./migrations).
migrations_dir: ./migrations

# File prefix style: "sequential" (default) or "timestamp".
numbering: sequential

# Go package patterns scanned for *_migrate.go Migrate* functions (default: ["."]).
packages:
  - ./internal/schema
  - ./internal/billing/schema

# Environment variable holding the database DSN (overridable via --dsn).
dsn_env: DATABASE_URL
```

### Dialect Resolution

`mkit` never silently falls back to a default database engine. For database commands (`up`, `down`, `status`, `check --db`), the dialect/provider is resolved in this order:

1. `--dialect` CLI flag
2. `dialect` in `mkit.config.yml`
3. Inferred from `--dsn` / `dsn_env`:
   - `postgres://`, `postgresql://` → `postgres`
   - `sqlite://`, `sqlite3://`, `file:`, `:memory:`, `*.db`, `*.sqlite`, `*.sqlite3` → `sqlite`
   - `mysql://`, `@tcp(`, `@unix(` → `mysql`

Raw DSNs are never printed in error messages or written to temporary harness files (they are passed strictly via environment variables when a custom provider harness is used).

---

## CLI Reference (`cmd/mkit`)

| Command                  | Purpose                                                                          | Touches DB?      | Runs Go migrators? |
| ------------------------ | -------------------------------------------------------------------------------- | ---------------- | ------------------ |
| `mkit init`              | Create `mkit.config.yml` and migrations directory                                | No               | No                 |
| `mkit inspect`           | List discovered `Migrator` functions and validate schema (`--verbose` prints schema YAML) | No               | Yes                |
| `mkit generate <name>`   | Diff migrators against changelogs and write next YAML file (`--empty` creates a `raw_sql` template; aliases: `gen`, `diff`) | No               | Yes (unless `--empty`) |
| `mkit preview <version>` | Print rendered UP SQL (`--down` also prints inferred DOWN SQL)                   | No               | No                 |
| `mkit check`             | Verify Go migrators match stored YAML changelogs (non-zero exit on drift)        | Only with `--db` | Yes                |
| `mkit up`                | Apply pending YAML changelogs (`--steps N` to limit, `--force` to bypass checksum mismatches) | Yes              | No                 |
| `mkit down [steps]`      | Roll back last `N` applied migrations (default `1`, `--force` to bypass checksum mismatches)  | Yes              | No                 |
| `mkit status`            | Print `VERSION / NAME / STATE / APPLIED AT` table                                | Yes (read-only)  | No                 |

### Common CLI Workflows

```bash
# Preview what a new migration would contain without writing a file
mkit generate add_user_bio --dry-run

# CI check: fail if Go migrators drifted from YAML changelogs (no DB required)
mkit check --verbose

# Full sync check against a live database (DB <-> Changelogs AND Changelogs <-> Migrators)
mkit check --db --dsn "$DATABASE_URL"

# Apply only the next 1 pending migration
mkit up --steps 1

# Roll back the last 2 migrations
mkit down 2

# Bypass checksum mismatch failures for already-applied migrations (use carefully)
mkit down --force
mkit up --force

# Use a non-default config file or migrations directory
mkit status --config ./configs/mkit.yml --dir ./db/migrations
```

### Read-Only Safety & Lazy Tracking Table

- `mkit status`, `mkit check --db`, `mkit down`, and `mkit up` (when 0 migrations are pending) are strictly read-only and **never** create a tracking table in an empty database.
- `mkit status` on a fresh database simply reports all YAML changelogs as `pending`.
- `mkit down` when 0 migrations are applied fails with `ErrNoAppliedMigrations`.
- Built-in providers lazily create their internal `mkit_migrations` table on the first pending migration applied by `up` (atomically inside the migration transaction in PostgreSQL and SQLite; note that MySQL implicitly commits on DDL statements).

---

## Programmatic Go API

You can embed YAML changelogs directly in your application binary with `//go:embed` and run migrations or startup integrity checks via `mkit.Runner`.

### Running Migrations & Startup Sync Checks

```go
package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"log"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"

	"myapp/internal/schema"
)

//go:embed migrations/*.yml
var migrationsFS embed.FS

func main() {
	ctx := context.Background()

	db, err := sql.Open("pgx", "postgres://postgres:postgres@localhost:5432/myapp?sslmode=disable")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	// 1. Wrap your *sql.DB in a dialect provider (driver-agnostic).
	//    For MySQL, import github.com/is-adjekofori/mkit/dialect/mysql and call mysql.NewProvider(db).
	//    For SQLite, import github.com/is-adjekofori/mkit/dialect/sqlite and call sqlite.NewProvider(db).
	provider, err := postgres.NewProvider(db)
	if err != nil {
		log.Fatal(err)
	}

	// 2. Point Runner at the embedded migrations directory (or use mkit.NewRunner(provider, "./migrations", ...) for a folder on disk).
	migFS, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		log.Fatal(err)
	}

	runner, err := mkit.NewRunnerFS(provider, migFS, schema.MigrateUsers, schema.MigratePosts)
	if err != nil {
		log.Fatal(err)
	}
	// You can also register additional migrators later:
	// runner.Register(schema.MigrateComments)

	// 3. Apply all pending migrations (or use runner.UpN(ctx, 1) / runner.Down(ctx, 1);
	//    pass mkit.WithForce() to bypass ErrChecksumMismatch on already-applied files).
	applied, err := runner.Up(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, m := range applied {
		log.Printf("applied %s_%s (%d statements)", m.Version, m.Name, len(m.Statements))
	}

	// 4. Verify DB, YAML changelogs, and Go migrators are all in sync.
	//    Use runner.CheckDBSync(ctx) if you only want to verify DB <-> changelogs.
	if err := runner.CheckSync(ctx); err != nil {
		var syncErr *mkit.SyncError
		if errors.As(err, &syncErr) {
			log.Printf("pending=%d drift=%v", len(syncErr.Pending), syncErr.Drift.HasDrift())
		}
		if errors.Is(err, mkit.ErrPendingMigrations) {
			log.Fatal("database has unapplied migrations")
		}
		log.Fatal(err)
	}
}
```

### Offline Drift Test in `go test`

Catch ungenerated schema changes or out-of-sync hand-edited YAML files right inside `go test ./...` — no database needed:

```go
package schema_test

import (
	"testing"

	"github.com/is-adjekofori/mkit"
	"myapp/internal/schema"
)

func TestMigrationsInSync(t *testing.T) {
	report, err := mkit.CheckDriftDir("../../migrations",
		schema.MigrateUsers,
		schema.MigratePosts,
	)
	if err != nil {
		t.Fatalf("check schema drift: %v", err)
	}
	if err := report.Err(); err != nil {
		t.Fatalf("migrators drifted from YAML changelogs:\n%v", err)
	}
}
```

### Offline SQL Preview & Low-Level Primitives

- `mkit.Preview(migFS, postgres.New(), "0001")` / `mkit.PreviewDir("./migrations", postgres.New(), "0001")` / `runner.Preview("0001")` — Returns `*mkit.MigrationPreview` containing both `.Up` and `.Down` SQL slices without opening a DB connection.
- `mkit.Collect(migrators...)` — Validates and normalizes `Migrator` functions into a `*mkit.Schema`.
- `mkit.Diff(prev, next, resolver)` — Produces an upward `*mkit.Changelog` (pass `mkit.NewPromptResolver(os.Stdin, os.Stdout)` for interactive rename resolution or `nil` for non-interactive drops).
- `mkit.Apply(base, cl)` / `mkit.Replay(changelogs...)` — Applies changelogs in memory to validate or reconstruct schema state.
- `mkit.Generate(dir, name, migrators, resolver, opts)` — Programmatic equivalent of `mkit generate`.

---

## Extending `mkit`: Custom Dialects & Providers

`mkit` separates database integration into two clean interfaces:

- **`mkit.Dialect`** (offline, stateless):

  ```go
  type Dialect interface {
      Name() string
      RenderUp(cl *Changelog, prev *Schema) ([]string, error)
      RenderDown(cl *Changelog, prev *Schema) ([]string, error)
  }
  ```

  Register a dialect with `mkit.RegisterDialect(d, aliases...)` so `mkit.DialectByName` and `mkit.DialectFromDSN` can resolve it.

- **`mkit.Provider`** (live execution + applied history persistence):
  ```go
  type Provider interface {
      Dialect
      LoadApplied(ctx context.Context) ([]AppliedRecord, error)
      ApplyUp(ctx context.Context, cl *Changelog, prev *Schema, record AppliedRecord) ([]string, error)
      ApplyDown(ctx context.Context, cl *Changelog, prev *Schema, version string) ([]string, error)
  }
  ```
  Providers completely own connections, transactions, and how/where applied migration records are stored. Core `mkit` never constructs SQL or touches `database/sql`.

To use a custom third-party provider with the `mkit` CLI:

1. Register a `mkit.ProviderConstructor` inside your provider package's `init()`:
   ```go
   func init() {
       _ = mkit.RegisterProvider("cockroachdb", openCockroachProvider)
   }
   ```
2. Pass `--provider-import` (or set `provider_import` in `mkit.config.yml`):
   ```bash
   mkit up --dialect cockroachdb --provider-import github.com/acme/mkit-cockroachdb --dsn "$DATABASE_URL"
   ```
   When `provider_import` is set, `cmd/mkit` runs an ephemeral harness inside your Go module that blank-imports your provider package and opens it via `mkit.OpenProvider`.

---

## Error Reference

All exported errors can be checked with `errors.Is`:

| Error Sentinel           | When It Occurs                                                                                                                                                                    |
| ------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ErrInvalidSchema`       | Invalid `Migrator` declaration (missing table name, duplicate columns/indexes, unknown FK target, circular FK dependency) or `Runner.CheckSync` called with no registered migrators. |
| `ErrNoChanges`           | `Diff` or `Generate` found no schema differences between existing changelogs and migrators.                                                                                          |
| `ErrInvalidOperation`    | Malformed YAML changelog, invalid hand-edited operation during `Apply`/`Replay`, invalid step count (`<= 0`), or unsupported column/operation option.                             |
| `ErrUnknownDialect`      | Dialect name not registered or cannot be inferred from the DSN.                                                                                                                   |
| `ErrUnknownProvider`     | Provider name not registered when calling `OpenProvider`.                                                                                                                         |
| `ErrChecksumMismatch`    | An already-applied YAML changelog was modified on disk after execution.                                                                                                           |
| `ErrMissingChangelog`    | Requested version does not exist in `Preview`, or a version recorded in the DB is missing from the changelog filesystem.                                                          |
| `ErrNoAppliedMigrations` | `Runner.Down` called when zero migrations have been applied.                                                                                                                      |
| `ErrMigrationFailed`       | Provider failed while executing DDL, committing a transaction, querying history, or detected out-of-order applied history.                                                        |
| `ErrIrreversibleMigration` | Attempting to render or run a rollback for a changelog containing an irreversible `raw_sql` operation (omitted `down`).                                                           |
| `ErrNotSynced`           | Always wrapped by `*SyncError` returned from `Runner.CheckSync` / `Runner.CheckDBSync`.                                                                                           |
| `ErrPendingMigrations`   | Wrapped by `*SyncError` when unapplied YAML changelogs exist.                                                                                                                     |
| `ErrSchemaDrift`         | Returned by `DriftReport.Err()` and wrapped by `*SyncError` when Go migrators differ from replayed YAML changelogs.                                                                  |

---

## AI Agent Skill

This repository ships a ready-to-use Agent Skill for `mkit` at [`/.agents/skills/mkit/`](./.agents/skills/mkit/SKILL.md) (with workflows, guardrails, and API/CLI references) so AI coding agents know `mkit`'s declarative `Migrator` API, fluent `*IndexBuilder`, generated columns, CLI commands, and migration safety rules out of the box.

Install it into your project or machine with:

```bash
npx skills add is-adjekofori/mkit
```
