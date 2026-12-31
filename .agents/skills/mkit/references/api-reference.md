# `mkit` Go API Reference

Import paths:
- Core (zero `database/sql` dependency): `github.com/is-adjekofori/mkit`
- PostgreSQL dialect & provider: `github.com/is-adjekofori/mkit/dialect/postgres`
- MySQL 8.0+ dialect & provider: `github.com/is-adjekofori/mkit/dialect/mysql`
- SQLite 3.35+ dialect & provider: `github.com/is-adjekofori/mkit/dialect/sqlite`

---

## Core Migrator Type

```go
type Migrator func(t *TableBuilder)
```

Plain functions such as `func MigrateUsers(t *mkit.TableBuilder)` are directly assignable to `mkit.Migrator` without casting.

---

## Column Types (`*mkit.TableBuilder`)

All column methods return `*mkit.ColumnBuilder`. Columns are nullable by default.

| Method | Canonical Type | PostgreSQL SQL | MySQL 8.0+ SQL | SQLite 3.35+ SQL | Validation / Notes |
| --- | --- | --- | --- | --- | --- |
| `StringColumn(name)` | `string` | `TEXT` / `VARCHAR(n)` | `TEXT` / `VARCHAR(n)` | `TEXT` | Use `.MaxLen(n)` (`n > 0`) for `VARCHAR(n)` (required for MySQL keys/indexes) |
| `IntColumn(name)` | `int` | `INTEGER` | `INT` | `INTEGER` | Supports `.AutoIncrement(strict)` |
| `Int64Column(name)` | `int64` | `BIGINT` | `BIGINT` | `INTEGER` | Supports `.AutoIncrement(strict)` |
| `Float64Column(name)` | `float64` | `DOUBLE PRECISION` | `DOUBLE` | `REAL` | |
| `DecimalColumn(name, p, s)` | `decimal` | `NUMERIC(p, s)` | `DECIMAL(p, s)` | `NUMERIC` | Requires `p > 0`, `0 <= s <= p` |
| `BoolColumn(name)` | `bool` | `BOOLEAN` | `BOOLEAN` | `INTEGER` | |
| `DateTimeColumn(name)` | `datetime` | `TIMESTAMPTZ` | `DATETIME(6)` | `TEXT` | TZ-aware in PG; microsecond in MySQL; ISO-8601 UTC string in SQLite |
| `DateColumn(name)` | `date` | `DATE` | `DATE` | `TEXT` | Calendar date |
| `BytesColumn(name)` | `bytes` | `BYTEA` | `LONGBLOB` | `BLOB` | Binary data |
| `UUIDColumn(name)` | `uuid` | `UUID` | `CHAR(36)` | `TEXT` | |
| `JSONColumn(name)` | `json` | `JSONB` | `JSON` | `TEXT` | |
| `EnumColumn(name, vals...)` | `enum` | `TEXT` + named `CHECK` | `VARCHAR(255)` + named `CHECK` | `TEXT` + named `CHECK` | Requires ≥ 1 unique value; editable cleanly |
| `CustomColumn(name, rawSQL)` | `custom` | `<rawSQL>` verbatim | `<rawSQL>` verbatim | `<rawSQL>` verbatim | Vendor escape hatch (e.g. `INET`, `TEXT[]`, `VECTOR(1536)`) |

---

## Column Modifiers (`*mkit.ColumnBuilder`)

- `.PrimaryKey()` — Marks column as part of PK and implies `.NotNull()`. Cannot mix with table-level `t.PrimaryKey(...)`.
- `.NotNull()` — Marks column `NOT NULL`.
- `.Unique()` — Single-column `UNIQUE` constraint (`uq_<table>_<col>`).
- `.Index()` — Single-column non-unique B-Tree index (`idx_<table>_<col>`). Returns `*ColumnBuilder`.
- `.MaxLen(n)` — `VARCHAR(n)` on `StringColumn` only (`n > 0`).
- `.Default(expr)` — Raw SQL `DEFAULT` expression. Quote string literals (`"'active'"`). Cannot combine with `.AutoIncrement(...)` or `.Generated*()`.
- `.Check(expr)` — Column-level SQL `CHECK` constraint (`chk_<table>_<col>`).
- `.AutoIncrement(strict bool)` — Marks an `IntColumn`/`Int64Column` as auto-incrementing. When `strict` is `true`, requests strict auto-generation that disallows explicit insert values where supported (PostgreSQL `GENERATED ALWAYS` vs `BY DEFAULT AS IDENTITY`; ignored by MySQL `AUTO_INCREMENT` and SQLite `AUTOINCREMENT`). Cannot combine with `.Default(...)` or `.Generated*()`.
- `.GeneratedStored(expr)` — `GENERATED ALWAYS AS (<expr>) STORED`.
- `.GeneratedVirtual(expr)` — `GENERATED ALWAYS AS (<expr>) VIRTUAL` (PostgreSQL 18+, MySQL 5.7+, SQLite 3.31+).
- `.References(refTable, refColumn)` — Declares a FK from this column and returns `*mkit.ForeignKeyBuilder`.

---

## Table-Level Constraints (`*mkit.TableBuilder`)

- `t.TableName(name)` — Required SQL table name.
- `t.PrimaryKey(cols...)` — Composite primary key (marks all referenced columns `NOT NULL`; cannot mix with column `.PrimaryKey()`).
- `t.Unique(name, cols...)` — Table-level `UNIQUE` constraint (empty `name` → `uq_<table>_<cols>`).
- `t.Check(name, expr)` — Table-level `CHECK` constraint (empty `name` → `chk_<table>_<n>`).
- `t.ForeignKey(col, refTable, refCol) *ForeignKeyBuilder` — Table-level FK (empty constraint name → `fk_<table>_<col>`).
- `t.Index(name, cols...) *IndexBuilder` — Non-unique index.
- `t.UniqueIndex(name, cols...) *IndexBuilder` — Unique index.

### Foreign Keys (`*mkit.ForeignKeyBuilder`)

- `.OnDelete(action ReferentialAction)` / `.OnUpdate(action ReferentialAction)`
- `.ConstraintName(name string)`
- Actions: `mkit.NoAction`, `mkit.Restrict`, `mkit.Cascade`, `mkit.SetNull`, `mkit.SetDefault`.
- Cross-table validation: target table must be registered and target column must exist; self-referencing FKs are allowed, while multi-table FK cycles return `ErrInvalidSchema`.

### Indexes (`*mkit.IndexBuilder`)

Key modifiers apply to the **most recently added key** (positional column, `.Col`, or `.Expr`):

- `.Col(name string)` — Append a column key.
- `.Expr(expr string)` — Append a raw SQL expression key. Requires an explicit index name.
- `.Asc()` / `.Desc()` — Set `ASC` / `DESC` sort direction on the last key.
- `.NullsFirst()` / `.NullsLast()` — Set `NULLS FIRST` / `NULLS LAST` on the last key.
- `.OpClass(name string)` — Set operator class (e.g. `"jsonb_path_ops"`, `"varchar_pattern_ops"`) on the last key.
- `.Method(method IndexMethod)` — Set index access method:
  - `mkit.IndexBTree` (`"btree"`, equivalent to unset during diff/drift)
  - `mkit.IndexGIN` (`"gin"`)
  - `mkit.IndexGiST` (`"gist"`)
  - `mkit.IndexSPGiST` (`"spgist"`)
  - `mkit.IndexHash` (`"hash"`)
  - `mkit.IndexBRIN` (`"brin"`)
- `.Include(cols ...string)` — Append covering non-key columns (`INCLUDE (...)`). Must exist on the table, contain no duplicates, and not overlap plain key columns (may include a column used inside an `.Expr(...)`).
- `.Where(predicate string)` — Set a partial index predicate (`WHERE <predicate>`).
- `.NullsNotDistinct()` — Set `NULLS NOT DISTINCT` on a `UniqueIndex` (PostgreSQL 15+).

Index names must be unique across the entire schema.

---

## Programmatic Runner, Drift & Preview API

### Live Execution & Sync Verification (`*mkit.Runner`)

```go
provider, err := postgres.NewProvider(db) // or mysql.NewProvider(db) / sqlite.NewProvider(db); db is any *sql.DB

// Folder on disk ("" defaults to "./migrations"):
runner, err := mkit.NewRunner(provider, "./migrations", schema.MigrateUsers, schema.MigratePosts)

// Or embedded //go:embed filesystem:
//go:embed migrations/*.yml
var migrationsFS embed.FS
migFS, err := fs.Sub(migrationsFS, "migrations")
runner, err := mkit.NewRunnerFS(provider, migFS, schema.MigrateUsers, schema.MigratePosts)
// Optional chaining: runner.Register(schema.MigrateComments)

applied, err := runner.Up(ctx)       // apply all pending migrations (pass mkit.WithForce() to bypass checksum mismatches)
applied, err := runner.UpN(ctx, 1)   // apply at most N pending migrations (accepts ...mkit.RunOption)
rolled, err  := runner.Down(ctx, 1)  // roll back last N applied migrations (accepts ...mkit.RunOption)
rows, err    := runner.Status(ctx)   // read-only status (applied/pending/checksum_mismatch/missing_file)
prev, err    := runner.Preview("0001") // offline UP + DOWN SQL for version "0001"

err = runner.CheckSync(ctx)   // verify DB <-> changelogs AND changelogs <-> migrators
err = runner.CheckDBSync(ctx) // verify DB <-> changelogs only (no migrators required)
```

`CheckSync` / `CheckDBSync` return `*mkit.SyncError` wrapping `ErrNotSynced` (plus `ErrPendingMigrations` and/or `ErrSchemaDrift` as applicable).

### Offline Drift Check (`go test`)

```go
report, err := mkit.CheckDriftDir("../../migrations", schema.MigrateUsers, schema.MigratePosts)
// Or from an fs.FS: mkit.CheckDrift(migFS, schema.MigrateUsers, schema.MigratePosts)
if err != nil {
	t.Fatal(err)
}
if err := report.Err(); err != nil { // wraps mkit.ErrSchemaDrift
	t.Fatal(err)
}
```

### Low-Level Primitives

- `mkit.Preview(migFS, dialect, version)` / `mkit.PreviewDir(dir, dialect, version)` (pass `postgres.New()`, `mysql.New()`, or `sqlite.New()`) → `*mkit.MigrationPreview` (`.Up`, `.Down`, `.DownErr`, `.Transactional`, `.Filename`, `.Version`, `.Name`).
- `mkit.Collect(migrators...)` → `(*mkit.Schema, error)`
- `mkit.Diff(prev, next, resolver)` → `(*mkit.Changelog, error)` (`nil` resolver treats unmatched removals as drops; `mkit.NewPromptResolver(os.Stdin, os.Stdout)` prompts interactively).
- `mkit.Apply(base, cl)` / `mkit.Replay(changelogs...)` / `mkit.StepChangelog(cl, prev)`
- `mkit.Generate(dir, name, migrators, resolver, opts)` / `mkit.GenerateEmpty(dir, name, opts)`

---

## Exported Error Sentinels (`errors.Is`)

| Sentinel | Meaning |
| --- | --- |
| `ErrInvalidSchema` | Invalid `Migrator` declaration or `Runner.CheckSync` with no migrators registered |
| `ErrNoChanges` | `Diff` / `Generate` found no differences between changelogs and migrators |
| `ErrInvalidOperation` | Invalid YAML changelog operation, bad step count (`<= 0`), or unsupported dialect option |
| `ErrUnknownDialect` | Dialect name not registered or cannot be inferred from DSN |
| `ErrUnknownProvider` | Provider name not registered when opening via `OpenProvider` |
| `ErrChecksumMismatch` | An already-applied YAML changelog was modified on disk |
| `ErrMissingChangelog` | Version not found in `Preview`, or applied DB version missing from filesystem |
| `ErrNoAppliedMigrations` | `Runner.Down` called when zero migrations have been applied |
| `ErrMigrationFailed` | Provider failed executing DDL, committing transaction, or validating history order |
| `ErrIrreversibleMigration` | Rollback rendered or executed for a changelog with an irreversible `raw_sql` operation (omitted `down`) |
| `ErrNotSynced` | Always wrapped by `*SyncError` from `CheckSync` / `CheckDBSync` |
| `ErrPendingMigrations` | Wrapped by `*SyncError` when unapplied changelogs exist |
| `ErrSchemaDrift` | Returned by `DriftReport.Err()` and wrapped by `*SyncError` on migrator/changelog drift |
