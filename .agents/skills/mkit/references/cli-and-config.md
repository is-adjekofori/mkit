# `mkit` CLI, Configuration & PostgreSQL Reference

## Configuration (`mkit.config.yml`)

All fields are optional; CLI flags override config values. Unknown keys are rejected (`KnownFields`).

```yaml
# Explicit dialect/provider name (e.g. "postgres").
# Required for offline "mkit preview"; optional for DB commands when inferable from DSN.
dialect: postgres

# Optional Go import path for a third-party mkit.Provider package.
# Omit for built-in PostgreSQL support (cmd/mkit bundles pgx/v5/stdlib).
# provider_import: github.com/acme/mkit-sqlite

# Directory storing numbered YAML changelogs (default: ./migrations).
migrations_dir: ./migrations

# File prefix style: "sequential" (0001_name.yml, default) or "timestamp" (YYYYMMDDHHMMSS_name.yml).
numbering: sequential

# Go package patterns scanned for exported mkit.Migrator structs (default: ["."]).
packages:
  - ./internal/models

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
Scan configured Go packages, list discovered `Migrator` models, and validate the collected schema (without printing schema YAML by default).
- `--config`, `--pkg`
- `--verbose` — also print the collected schema YAML

### `mkit generate <name>` (aliases: `gen`, `diff`)
Replay existing changelogs, diff against Go models, resolve renames, and write the next `.yml` changelog.
- `--config`, `--dir`, `--numbering`, `--pkg`
- `--empty` — create a numbered `raw_sql` template changelog (`transactional: true`, commented `dialect`, `up: []`, `down: []`) without scanning Go models
- `--dry-run` — print YAML to stdout without writing a file
- `--no-prompt` — disable interactive rename prompts (**treats unmatched removals as drops**; do not use when renaming tables/columns)

### `mkit preview <version>`
Render UP SQL offline for a specific changelog version (no database connection). Indicates non-transactional changelogs in the header comment.
- `--config`, `--dir`, `--dialect`
- `--down` — also print inferred DOWN (rollback) SQL (prints `-- (no-op)` for `down: []` and `-- IRREVERSIBLE:` when a `raw_sql` omits `down`)

### `mkit check`
Verify Go models match stored YAML changelogs (exits non-zero on drift).
- `--config`, `--dir`, `--pkg`
- `--verbose` — print pending non-interactive YAML diff on drift
- `--db` — also connect to the database and run `Runner.CheckSync`
- DB flags (when `--db` is set): `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

### `mkit up`
Apply pending YAML changelogs in version order.
- `--steps N` — max pending migrations to apply (`0` = all)
- DB flags: `--config`, `--dir`, `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

### `mkit down [steps]`
Roll back the last `steps` applied migrations in reverse order (default `1`).
- Note: `steps` is a **positional** positive integer (`mkit down 2`), not a `--steps` flag.
- Fails with `ErrNoAppliedMigrations` when zero migrations are applied.
- DB flags: `--config`, `--dir`, `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

### `mkit status`
Print `VERSION / NAME / STATE / APPLIED AT` table (strictly read-only; never creates a tracking table on a fresh DB).
- DB flags: `--config`, `--dir`, `--dialect`, `--provider-import`, `--dsn`, `--dsn-env`

---

## Model Discovery Rules

- Must be an **exported struct** (`User`, not `user`).
- Must reside in an importable **non-`main`** package inside the target Go module.
- Both value receivers (`func (User) Migrate(*mkit.TableBuilder)`) and pointer receivers (`func (*User) Migrate(*mkit.TableBuilder)`) are discovered.

---

## Editing YAML Changelogs

- **Before applying:** Changelogs are plain YAML decoded with strict `KnownFields`. Hand-edits are allowed before applying, but any schema-changing edit must be mirrored in the Go `Migrator` model (verify with `mkit check`).
- **After applying:** Never edit an applied file. `Runner` compares each file's SHA-256 checksum against the DB record and rejects mismatches (`ErrChecksumMismatch`). Generate a new changelog instead.

---

## PostgreSQL Dialect (`mkit/postgres`) Notes

- **Quoting & Naming:** All identifiers are double-quoted. Deterministic constraint names: `pk_<table>`, `uq_<table>_<col>`, `chk_<table>_<col>`, `chk_<table>_<col>_enum` (automatically renamed when parent tables/columns are renamed).
- **Enums:** Rendered as `TEXT` + named `CHECK` constraint so enum values evolve cleanly inside regular transactions.
- **Generated columns:**
  - `STORED` (PG 12+), `VIRTUAL` (PG 18+).
  - Editing expression on same storage kind & base type → `ALTER COLUMN ... SET EXPRESSION AS (<expr>)` (**PG 17+**).
  - Removing generation → `ALTER COLUMN ... DROP EXPRESSION` (**PG 13+**, preserves data).
  - Switching identity `ALWAYS` ↔ `BY DEFAULT` → `SET GENERATED ALWAYS` / `SET GENERATED BY DEFAULT` in place.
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
