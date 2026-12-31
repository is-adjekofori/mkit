# `mkit` CLI, Configuration & Dialect Reference

## Configuration (`mkit.config.yml`)

All fields are optional; CLI flags override config values. Unknown keys are rejected (`KnownFields`).

```yaml
# Explicit dialect/provider name (e.g. "postgres", "mysql", "sqlite").
# Required for offline "mkit preview"; optional for DB commands when inferable from DSN.
dialect: postgres

# Optional Go import path for a third-party mkit.Provider package.
# Omit for built-in pure-Go PostgreSQL (pgx/v5/stdlib), MySQL (go-sql-driver/mysql),
# and SQLite (modernc.org/sqlite) support.
# provider_import: github.com/acme/mkit-cockroachdb

# Directory storing numbered YAML changelogs (default: ./migrations).
migrations_dir: ./migrations

# File prefix style: "sequential" (0001_name.yml, default) or "timestamp" (YYYYMMDDHHMMSS_name.yml).
numbering: sequential

# Go package patterns scanned for *_migrate.go Migrate* functions (default: ["."]).
packages:
  - ./internal/schema

# Environment variable holding the database DSN (overridable via --dsn).
dsn_env: DATABASE_URL
```

### Dialect Resolution Order

`mkit` never silently defaults to a database engine:
1. `--dialect` CLI flag
2. `dialect` in `mkit.config.yml`
3. Inferred from `--dsn` or `dsn_env` (for DB commands):
   - `postgres://`, `postgresql://` → `postgres`
   - `sqlite://`, `sqlite3://`, `file:`, `:memory:`, `*.db`, `*.sqlite`, `*.sqlite3` → `sqlite`
   - `mysql://`, `@tcp(`, `@unix(` → `mysql`

---

## CLI Commands (`cmd/mkit`)

Flags may appear either before or after positional arguments.

### `mkit init`
Create `mkit.config.yml` and the migrations directory.
- `--config` (default `mkit.config.yml`)
- `--dir` (default `./migrations`)
- `--dialect`
- `--provider-import`
- `--dsn-env`
- `--numbering` (`sequential` or `timestamp`)
- `--pkg` (repeatable or comma-separated; default `.`)
- `--force` (overwrite existing config)

### `mkit inspect`
Scan configured Go packages, list discovered `Migrate*` functions from `*_migrate.go` files, and validate the collected schema (without printing schema YAML by default).
- `--config`, `--pkg`
- `--verbose` — also print the collected schema YAML

### `mkit generate <name>` (aliases: `gen`, `diff`)
Replay existing changelogs, diff against discovered `Migrate*` functions, resolve renames, and write the next `.yml` changelog.
- `--config`, `--dir`, `--numbering`, `--pkg`
- `--empty` — create a numbered `raw_sql` template changelog (`transactional: true`, commented `dialect`, `up: []`, `down: []`) without scanning Go migrators
- `--dry-run` — print YAML to stdout without writing a file
- `--no-prompt` — disable interactive rename prompts (**treats unmatched removals as drops**; do not use when renaming tables/columns)

### `mkit preview <version>`
Render UP SQL offline for a specific changelog version (no database connection). Indicates non-transactional changelogs in the header comment.
- `--config`, `--dir`, `--dialect`
- `--down` — also print inferred DOWN (rollback) SQL (prints `-- (no-op)` for `down: []` and `-- IRREVERSIBLE:` when a `raw_sql` omits `down`)

### `mkit check`
Verify Go migrators match stored YAML changelogs (exits non-zero on drift).
- `--config`, `--dir`, `--pkg`
- `--verbose` — print pending non-interactive YAML diff on drift
- `--db` — also connect to the database and run `Runner.CheckSync`
- DB flags (when `--db` is set): `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

### `mkit up`
Apply pending YAML changelogs in version order.
- `--steps N` — max pending migrations to apply (`0` = all)
- `--force` — bypass checksum verification failures (`ErrChecksumMismatch`) for already-applied migrations (missing files and out-of-order history still fail)
- DB flags: `--config`, `--dir`, `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

### `mkit down [steps]`
Roll back the last `steps` applied migrations in reverse order (default `1`).
- Note: `steps` is a **positional** positive integer (`mkit down 2`), not a `--steps` flag.
- `--force` — bypass checksum verification failures (`ErrChecksumMismatch`) for already-applied migrations
- Fails with `ErrNoAppliedMigrations` when zero migrations are applied.
- DB flags: `--config`, `--dir`, `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

### `mkit status`
Print `VERSION / NAME / STATE / APPLIED AT` table (strictly read-only; never creates a tracking table on a fresh DB).
- DB flags: `--config`, `--dir`, `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

---

## Migrator Discovery Rules (`*_migrate.go`)

Mirrors Go's `*_test.go` convention:
- Only files ending in **`_migrate.go`** (strictly `*_migrate.go`; `migrate.go` and plain `.go` files are ignored) are scanned.
- Only top-level (non-method, non-generic) exported functions named **`Migrate`** or **`Migrate<X>...`** (where the rune after `Migrate` is not lowercase—e.g. `MigrateUsers`, `Migrate_users`, `Migrate2FA`; names like `Migrated` are ignored) with signature **`func(*mkit.TableBuilder)`** are discovered.
- Must reside in an importable **non-`main`** package inside the target Go module.
- Unexported helper functions (e.g. `addTimestamps(t *mkit.TableBuilder)`) are ignored silently; unexported `migrate*(t *mkit.TableBuilder)` functions and malformed `Migrate*` signatures emit non-fatal warnings.

---

## Editing YAML Changelogs

- **Before applying:** Changelogs are plain YAML decoded with strict `KnownFields`. Hand-edits are allowed before applying, but any schema-changing edit must be mirrored in the Go `Migrate*` function (verify with `mkit check`).
- **After applying:** Never edit an applied file. `Runner` compares each file's SHA-256 checksum against the DB record and rejects mismatches (`ErrChecksumMismatch`). Generate a new changelog instead.

---

## PostgreSQL Dialect (`dialect/postgres`) Notes

- **Quoting & Naming:** All identifiers are double-quoted. Deterministic constraint names: `pk_<table>`, `uq_<table>_<col>`, `chk_<table>_<col>`, `chk_<table>_<col>_enum` (automatically renamed when parent tables/columns are renamed).
- **Enums:** Rendered as `TEXT` + named `CHECK` constraint so enum values evolve cleanly inside regular transactions.
- **AutoIncrement & generated columns:**
  - `.AutoIncrement(false)` → `GENERATED BY DEFAULT AS IDENTITY`; `.AutoIncrement(true)` → `GENERATED ALWAYS AS IDENTITY`. Switching `false` ↔ `true` emits `SET GENERATED ALWAYS` / `SET GENERATED BY DEFAULT` in place.
  - `STORED` (PG 12+), `VIRTUAL` (PG 18+).
  - Editing expression on same storage kind & base type → `ALTER COLUMN ... SET EXPRESSION AS (<expr>)` (**PG 17+**).
  - Removing generation → `ALTER COLUMN ... DROP EXPRESSION` (**PG 13+**, preserves data).
  - Non-in-place transitions (regular/identity → generated expression, `STORED` ↔ `VIRTUAL`, or changing both base type and expression) emit a `-- WARNING:` and recreate the column (`DROP COLUMN` + `ADD COLUMN`), automatically dropping and recreating surviving dependent FKs, indexes (including `Keys`/`Include` references), uniques, and PKs.
- **Indexes:**
  - Clause order: `CREATE [UNIQUE] INDEX "name" ON "table" [USING method] (<keys>) [INCLUDE (...)] [NULLS NOT DISTINCT] [WHERE predicate];`
  - Expression keys are wrapped in parentheses: `((lower(email)))`, `((price * quantity) DESC)`.
  - `NULLS NOT DISTINCT` requires **PG 15+**.
  - Capability checks enforced at render time:
    - `UNIQUE`, `ASC`/`DESC`, `NULLS FIRST`/`LAST`: `btree` only.
    - `INCLUDE`: `btree`, `gist`, `spgist` only (rejected on `gin`, `hash`, `brin`).
- **Tracking table (`"mkit_migrations"`):**
  - Strictly read-only on `LoadApplied` / `status` / `check --db` / `down` / `up` with 0 pending migrations.
  - Lazily created inside the same transaction as the first applied migration (or on the pinned connection when `transactional: false`).
- **Raw SQL (`type: raw_sql`) & `transactional: false`:**
  - Optional `dialect` guard accepts `""`, `"postgres"`, or `"postgresql"` (case-insensitive); other values fail with `ErrInvalidOperation`.
  - `down: [...]` runs rollback SQL in listed order; `down: []` is an explicit no-op; omitted `down` fails rollback with `ErrIrreversibleMigration`.
  - Setting top-level `transactional: false` executes statements sequentially outside `BEGIN ... COMMIT` on a single pinned `*sql.Conn` (only updating `"mkit_migrations"` after all statements succeed).
- **Safety comments in rendered SQL:**
  - Base-type changes emit `-- NOTE: verify USING cast if table has existing rows`.
  - Inferred rollbacks of `drop_table` / `drop_column` emit `-- WARNING:` noting schema is restored without deleted row data.

---

## MySQL 8.0+ Dialect (`dialect/mysql`) Notes

- **Quoting & Table Engine:** All identifiers are backtick-quoted (`` `ident` ``). `CREATE TABLE` appends `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;`.
- **DSNs (`cmd/mkit`):** Built-in pure-Go `go-sql-driver/mysql` accepts both `mysql://user:pass@host:3306/db` URLs and native `user:pass@tcp(host:3306)/db` DSNs (`parseTime=true` is enabled automatically unless explicitly overridden).
- **Key-length guards:** Unbounded `TEXT` (`StringColumn` without `.MaxLen(n)`), `LONGBLOB` (`BytesColumn`), and `JSON` (`JSONColumn`) are rejected with `ErrInvalidOperation` in PKs, unique constraints, FKs, and plain index keys. Always set `.MaxLen(n)` on indexed/keyed string columns, and use `.Expr(...)` or a generated column for JSON indexing.
- **AutoIncrement & generated columns:**
  - Both `.AutoIncrement(false)` and `.AutoIncrement(true)` render `AUTO_INCREMENT`; strict-only changes emit zero SQL statements.
  - `STORED` and `VIRTUAL` generated columns are supported; expression changes with unchanged storage kind use `MODIFY COLUMN` in place.
  - Switching `STORED` ↔ `VIRTUAL` or converting regular ↔ generated emits a `-- WARNING:` and recreates the column, preserving dependent FKs, indexes, uniques, and PKs.
- **Constraints & drops:**
  - Column-level `UNIQUE`, enum `CHECK`, and `CHECK` constraints are emitted as named table-level clauses (`uq_<table>_<col>`, `chk_<table>_<col>_enum`, `chk_<table>_<col>`).
  - Dropping or renaming a column drops dependent `CHECK` constraints first; `DROP UNIQUE` uses `DROP INDEX`; `DROP PRIMARY KEY` strips `AUTO_INCREMENT` first if present; `DROP INDEX` includes `ON <table>`.
- **Indexes:**
  - Supports B-Tree (default / `USING BTREE`), `USING HASH`, `ASC`/`DESC` (B-Tree only), and functional/expression indexes (`((lower(email)))`).
  - Rejects `WHERE`, `INCLUDE`, `NULLS NOT DISTINCT`, `NULLS FIRST`/`LAST`, `OpClass`, `GIN`/`GiST`/`SPGiST`/`BRIN`, and `ASC`/`DESC` on `HASH` with `ErrInvalidOperation`.
- **Raw SQL (`type: raw_sql`) & transactions:**
  - Optional `dialect` guard accepts `""`, `"mysql"`, or `"mariadb"` (case-insensitive).
  - `LoadApplied` checks `information_schema.tables` using `DATABASE()` and `?` placeholders (strictly read-only); `mkit_migrations` is created lazily on the first `ApplyUp`.
  - MySQL implicitly commits transactions on DDL statements; `transactional: false` runs statements sequentially on a single pinned `*sql.Conn` without `BEGIN`/`COMMIT`.

---

## SQLite 3.35+ Dialect (`dialect/sqlite`) Notes

- **Quoting & Types:** Double-quoted identifiers (`"ident"`). `StringColumn` (bounded or unbounded) maps to `TEXT`, `Int`/`Int64`/`Bool` to `INTEGER`, `Float64` to `REAL`, `Decimal` to `NUMERIC`, `Bytes` to `BLOB`, and `DateTime`/`Date`/`UUID`/`JSON`/`Enum` to `TEXT`.
- **DSNs (`cmd/mkit`):** Built-in pure-Go `modernc.org/sqlite` accepts `:memory:`, `sqlite://...`, `sqlite3://...`, `file:...`, and plain `.db`/`.sqlite`/`.sqlite3` paths, enabling `_pragma=foreign_keys(1)` and `_pragma=busy_timeout(5000)` by default unless overridden.
- **AutoIncrement & generated columns:**
  - Single-column integer primary keys with `.AutoIncrement(false)` or `.AutoIncrement(true)` render inline `INTEGER PRIMARY KEY AUTOINCREMENT` (`strict` is accepted and ignored; toggling `strict` alone emits zero SQL). Composite PKs or non-PK columns with `AutoIncrement` and generated columns in a PK are rejected with `ErrInvalidOperation`.
  - Both `STORED` and `VIRTUAL` generated columns are supported (SQLite 3.31+).
- **Native `ALTER TABLE` vs Automatic Table Rebuilds:**
  - Native DDL is emitted for `CREATE TABLE`, `DROP TABLE`, `RENAME TABLE`, `RENAME COLUMN`, `CREATE INDEX`, `DROP INDEX`, and SQLite-permitted `ADD COLUMN` / `DROP COLUMN`.
  - Unsupported in-place mutations (`ALTER COLUMN`, PK/Unique/Check/FK changes, and restricted column adds/drops such as `UNIQUE`, `CHECK`/`Enum`, `STORED` generated columns, or non-constant defaults) automatically render SQLite's temporary-table rebuild sequence (`CREATE TABLE "__mkit_new_..."` → `INSERT INTO ... SELECT ...` → `DROP TABLE` → `ALTER TABLE ... RENAME TO` → recreate indexes).
  - SQLite-equivalent column edits (`String.MaxLen`, `Int` ↔ `Int64`, `Decimal` precision/scale, `AutoIncrementStrict`) emit zero SQL and avoid unnecessary rebuilds.
  - `Provider` pins a single `*sql.Conn` for rebuilds, toggles `PRAGMA foreign_keys = OFF` outside the transaction when enabled, runs `PRAGMA foreign_key_check` prior to `COMMIT` (rolling back atomically on violation), and restores `PRAGMA foreign_keys = ON`.
- **Indexes:**
  - Supports column/expression keys, `ASC`/`DESC`, partial `WHERE` predicates, and default / `IndexBTree` (omits `USING`).
  - Rejects `INCLUDE`, `NULLS NOT DISTINCT`, `NULLS FIRST`/`LAST`, `OpClass`, and `GIN`/`GiST`/`SPGiST`/`Hash`/`BRIN` methods with `ErrInvalidOperation`.
- **Raw SQL (`type: raw_sql`) & transactions:**
  - Optional `dialect` guard accepts `""`, `"sqlite"`, or `"sqlite3"` (case-insensitive).
  - `LoadApplied` queries `sqlite_master` (strictly read-only); `"mkit_migrations"` is created lazily on the first `ApplyUp`.
  - DDL is fully transactional in SQLite; `transactional: false` runs statements outside a transaction on a single pinned `*sql.Conn` (for `VACUUM;`, `PRAGMA`, etc.).
