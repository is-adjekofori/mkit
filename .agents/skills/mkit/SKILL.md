---
name: mkit
description: >-
  Use when declaring or evolving SQL schemas with github.com/is-adjekofori/mkit,
  writing Migrate* functions in *_migrate.go files, generating/previewing/applying/rolling back
  YAML migration changelogs with the mkit CLI, checking schema drift, or wiring
  mkit.Runner with mkit/dialect/postgres, mkit/dialect/mysql, or
  mkit/dialect/sqlite in a Go application.
---

# `mkit` — Declarative Go Schema & Migration Workflow

`mkit` is a declarative, vendor-agnostic migration toolkit (`github.com/is-adjekofori/mkit`) with built-in PostgreSQL (`dialect/postgres`), MySQL 8.0+ (`dialect/mysql`), and SQLite 3.35+ (`dialect/sqlite`) providers and a pure-Go CLI (`cmd/mkit`).

## Core Rules

1. **Declare current state only in `*_migrate.go` files.** Each table is declared by an exported `Migrate*` function matching `mkit.Migrator` (`func(t *mkit.TableBuilder)`). Never attach `Migrate` methods to domain structs and never write imperative drop/rename steps in Go code.
2. **Changelogs are upward-only YAML.** `mkit` stores numbered `.yml` changelogs (no `.sql` files on disk) and renders upward SQL and inferred rollback SQL on the fly.
3. **Never edit an already-applied YAML changelog.** Applied files are verified by SHA-256 checksum (`ErrChecksumMismatch`). To fix or evolve a schema after applying, update the Go `Migrate*` function and run `mkit generate <name>` (if recovery from an edited applied file is explicitly needed, `mkit down --force` / `mkit up --force` or `mkit.WithForce()` bypasses checksum verification without bypassing missing-file or out-of-order checks).
4. **Keep migrators and unapplied changelogs aligned.** If you hand-edit an *unapplied* YAML changelog in a way that changes the resulting schema, make the matching edit in the Go `Migrate*` function or `mkit check` will report drift.
5. **Columns are nullable by default.** Always call `.NotNull()` or `.PrimaryKey()` when a column must be `NOT NULL`.

## Declaring Tables (`*_migrate.go` & `mkit.Migrator`)

Migrator functions discovered by the CLI follow Go's `*_test.go` convention:
- Must live in a file ending in **`_migrate.go`** (strictly `*_migrate.go`; `migrate.go` and plain `.go` files are ignored) inside an importable **non-`main`** package.
- Must be a top-level (non-method, non-generic) function named **`Migrate`** or **`Migrate<X>...`** (where the character immediately after `Migrate` is not lowercase—e.g. `MigratePosts`, `Migrate_posts`, `Migrate2FA`; names like `Migrated` are ignored) with signature **`func(*mkit.TableBuilder)`**.
- Unexported helper functions in the same file (such as `addTimestamps(t *mkit.TableBuilder)`) are ignored silently.

```go
// internal/schema/posts_migrate.go
package schema

import "github.com/is-adjekofori/mkit"

func MigratePosts(t *mkit.TableBuilder) {
	t.TableName("posts")
	t.Int64Column("id").PrimaryKey().AutoIncrement(true)
	t.Int64Column("user_id").NotNull().References("users", "id").OnDelete(mkit.Cascade)
	t.StringColumn("slug").MaxLen(160).NotNull()
	t.StringColumn("title").MaxLen(200).NotNull()
	t.EnumColumn("status", "draft", "published").NotNull().Default("'draft'")
	t.JSONColumn("metadata")
	t.DecimalColumn("unit_price", 10, 2).NotNull()
	t.IntColumn("quantity").NotNull()
	t.DecimalColumn("line_total", 12, 2).GeneratedStored("unit_price * quantity").NotNull()
	t.DateTimeColumn("created_at").NotNull().Default("now()")
	t.DateTimeColumn("deleted_at")

	// Partial unique index with NULLS NOT DISTINCT (PG 15+)
	t.UniqueIndex("uidx_posts_active_slug", "user_id", "slug").
		NullsNotDistinct().
		Where("deleted_at IS NULL")

	// Multi-column sort order, covering INCLUDE column, and partial predicate
	t.Index("idx_posts_feed").
		Col("user_id").
		Col("created_at").Desc().NullsLast().
		Include("title").
		Where("deleted_at IS NULL")

	// Access method + operator class
	t.Index("idx_posts_meta", "metadata").
		Method(mkit.IndexGIN).
		OpClass("jsonb_path_ops")

	// Expression index (explicit name required)
	t.UniqueIndex("uidx_posts_lower_slug").Expr("lower(slug)")
}
```

For the full list of column types, modifiers, `*IndexBuilder` methods, `Runner` APIs, and error sentinels, read [references/api-reference.md](./references/api-reference.md).

## Standard Workflows

### 1. First-Time Project Setup

1. Install the CLI if missing: `go install github.com/is-adjekofori/mkit/cmd/mkit@latest`.
2. Initialize config and migrations folder:
   ```bash
   mkit init --pkg ./internal/schema --dsn-env DATABASE_URL --dialect postgres
   ```
3. Verify migrator discovery:
   ```bash
   mkit inspect
   ```
4. Generate and inspect the initial changelog:
   ```bash
   mkit generate initial_schema
   mkit preview 0001 --down
   ```

### 2. Evolving an Existing Schema

1. Update the `Migrate*` function(s) in your `*_migrate.go` file(s) to reflect the desired target schema.
2. Inspect detected drift against existing YAML changelogs (no DB required):
   ```bash
   mkit check --verbose
   ```
3. Generate the next changelog:
   - **If you renamed a table or column:** run `mkit generate <name>` interactively so the user can confirm the rename (or inspect `--dry-run` first). **Do not** pass `--no-prompt` when a rename is intended—`--no-prompt` turns renames into `DROP` + `ADD` and destroys existing data.
   - **If only adding/modifying/intentionally dropping objects:** `mkit generate <name> --no-prompt` is safe in non-interactive shells.
4. Preview both upward and rollback SQL offline before touching any database:
   ```bash
   mkit preview <version> --down
   ```
   Check the rendered SQL carefully for any `-- NOTE:` (e.g., `USING` cast on type change) or `-- WARNING:` (e.g., column recreation or destructive rollback).
5. Apply only after confirming the target database with the user:
   ```bash
   mkit status
   mkit up
   ```

### 3. Custom `raw_sql` & Non-Transactional Migrations

Use `type: raw_sql` for data backfills, RLS policies, extensions, views, triggers, or statements a database forbids inside a transaction (for example, PostgreSQL `CREATE INDEX CONCURRENTLY` / `VACUUM` or SQLite `PRAGMA` / `VACUUM`):

- **Standalone:** run `mkit generate <name> --empty` (skips Go migrator scanning; generates a `raw_sql` skeleton with `transactional: true`, commented `dialect`, and `up: []`/`down: []`). Fill in at least one statement under `up:` (unfilled `up: []` is rejected by `mkit check` / `mkit up`), set `down:` as needed, and change `transactional: false` only for statements forbidden inside transactions.
- **Inline:** insert a `type: raw_sql` operation between generated operations before applying (e.g., `add_column` nullable → `raw_sql` `UPDATE` backfill → `alter_column` `not_null: true`).
- **Rollback (`down`):** `down: [...]` runs those SQL statements; `down: []` is an explicit reversible no-op; omitting `down` marks the migration **irreversible** (`mkit down` fails with `ErrIrreversibleMigration`).
- **Non-transactional (`transactional: false`):** Vendor-agnostic changelog setting honored by any `Provider` (including `dialect/postgres`, `dialect/mysql`, and `dialect/sqlite`, which run statements outside `BEGIN ... COMMIT` on a single pinned connection).
- **Do not** use `raw_sql` to create/alter/drop tables or columns managed by `Migrator` functions (`Replay` treats `raw_sql` as a schema no-op).

### 4. Rolling Back Migrations

1. Preview the exact rollback SQL first: `mkit preview <version> --down`.
2. Confirm with the user before mutating a database, then run:
   ```bash
   mkit down        # rolls back 1 step (default)
   mkit down 2      # rolls back N steps (positional argument, NOT --steps)
   ```

### 5. Embedding Migrations & Drift Tests in Go Code

- Open a `*sql.DB`, wrap it with `postgres.NewProvider(db)` (`github.com/is-adjekofori/mkit/dialect/postgres`), `mysql.NewProvider(db)` (`github.com/is-adjekofori/mkit/dialect/mysql`), or `sqlite.NewProvider(db)` (`github.com/is-adjekofori/mkit/dialect/sqlite`), and construct a runner with `mkit.NewRunner(provider, "./migrations", migrators...)` (for a folder on disk; `""` defaults to `"./migrations"`) or embed `migrations/*.yml` with `//go:embed` and call `mkit.NewRunnerFS(provider, migFS, migrators...)`.
- Call `runner.Up(ctx)` to apply pending migrations and `runner.CheckSync(ctx)` at startup to verify DB ↔ changelogs ↔ migrators.
- Add an offline `go test` drift guard using `mkit.CheckDriftDir(dir, migrators...)` (no DB required).

For complete CLI flags, `mkit.config.yml` options, dialect resolution, and PostgreSQL / MySQL / SQLite dialect behavior, read [references/cli-and-config.md](./references/cli-and-config.md).

## Critical Guardrails & Gotchas

- **SQL quoting in `.Default(...)`:** String literals must include SQL single quotes (`Default("'active'")`, not `Default("active")`). SQL functions/literals do not (`Default("now()")`, `Default("false")`, `Default("0")`).
- **AutoIncrement & generated column exclusions:** Never combine `.Default(...)` with `.AutoIncrement(strict)` or `.GeneratedStored` / `.GeneratedVirtual`. Never combine `.AutoIncrement(strict)` with `.Generated*()`. `AutoIncrement(strict bool)` only applies to `IntColumn` and `Int64Column` (pass `false` for standard auto-increment or `true` for strict generation where the database supports it).
- **Index rules:**
  - Expression indexes (`.Expr(...)`) **require** an explicit non-empty name; column-only indexes may pass `""` for deterministic default naming (`idx_<table>_<cols>` / `uidx_<table>_<cols>`).
  - Key modifiers (`.Asc()`, `.Desc()`, `.NullsFirst()`, `.NullsLast()`, `.OpClass(...)`) apply to the **most recently added key** and must follow a positional column, `.Col(...)`, or `.Expr(...)`.
  - `.NullsNotDistinct()` is only valid on `UniqueIndex(...)`.
  - `.Include(...)` columns must exist on the table and cannot duplicate a plain key column (including a column used inside an `.Expr(...)` is allowed).
- **PostgreSQL limits (`dialect/postgres`):**
  - `UNIQUE`, `ASC`/`DESC`, and `NULLS FIRST`/`LAST` require B-Tree (default or `IndexBTree`).
  - `INCLUDE` is supported on `btree`, `gist`, and `spgist`—rejected on `gin`, `hash`, and `brin`.
  - Version requirements: `STORED` (PG 12+), `DROP EXPRESSION` (PG 13+), `NULLS NOT DISTINCT` (PG 15+), `SET EXPRESSION AS` (PG 17+), `VIRTUAL` generated columns (PG 18+).
- **MySQL 8.0+ limits (`dialect/mysql`):**
  - Unbounded `TEXT` (`StringColumn` without `.MaxLen(n)`), `LONGBLOB` (`BytesColumn`), and `JSON` (`JSONColumn`) columns are rejected in primary keys, unique constraints, foreign keys, and plain index keys—always set `.MaxLen(n)` on indexed/keyed string columns, and use `.Expr(...)` or a generated column to index JSON fields.
  - PostgreSQL-only index clauses (`Where`, `Include`, `NullsNotDistinct`, `NullsFirst`/`NullsLast`, `OpClass`, `GIN`/`GiST`/`SPGiST`/`BRIN`, and `ASC`/`DESC` on `HASH`) are rejected loudly with `ErrInvalidOperation`.
  - `AutoIncrement(true)` is accepted and renders standard `AUTO_INCREMENT` (MySQL has no strict identity mode).
  - MySQL implicitly commits transactions on DDL statements, so multi-statement DDL migrations are not rolled back atomically by the server on mid-migration failure.
- **SQLite 3.35+ limits (`dialect/sqlite`):**
  - `AutoIncrement(strict)` is only valid on a single-column integer primary key (renders inline `INTEGER PRIMARY KEY AUTOINCREMENT`; `strict` is accepted and ignored); composite PKs or non-PK columns with `AutoIncrement` and generated columns in a PK are rejected with `ErrInvalidOperation`.
  - Unsupported index clauses (`Include`, `NullsNotDistinct`, `NullsFirst`/`NullsLast`, `OpClass`, and `GIN`/`GiST`/`SPGiST`/`Hash`/`BRIN` methods) are rejected loudly with `ErrInvalidOperation` (partial `WHERE`, expression keys, and `ASC`/`DESC` are supported).
  - Operations SQLite's `ALTER TABLE` cannot apply in place (`ALTER COLUMN`, PK/Unique/Check/FK changes, and restricted column adds/drops) automatically use temporary-table rebuilds; `sqlite.Provider` brackets rebuilds with `PRAGMA foreign_keys = OFF` and `PRAGMA foreign_key_check` on a pinned `*sql.Conn` so child FKs are protected and violations roll back atomically.
- **No silent default dialect:** `mkit preview` requires `--dialect` or `dialect` in `mkit.config.yml`. DB commands infer dialect from `--dsn`/`dsn_env` if `dialect` is omitted.
- **No live DB mutations without confirmation:** Never run `mkit up` or `mkit down` against a live database unless the user explicitly asks you to apply or roll back.

## Verification Checklist

Before finishing any schema or migration change, verify:
1. `mkit check` exits cleanly with zero drift between Go migrators and YAML changelogs.
2. `mkit preview <new_version> --down` succeeds and prints valid, expected UP and DOWN SQL.
3. `go test ./...` builds and passes (including any `CheckDriftDir` tests).
