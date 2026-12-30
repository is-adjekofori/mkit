# mkit/dialect/sqlite

`mkit/dialect/sqlite` provides the **SQLite 3.35+** [`mkit.Dialect`](../../README.md#extending-mkit-custom-dialects--providers) (offline SQL renderer) and [`mkit.Provider`](../../README.md#programmatic-go-api) (live executor) for [`mkit`](../../README.md).

Importing this package automatically registers the `"sqlite"` dialect (and alias `"sqlite3"`) with `mkit.RegisterDialect`.

> For the full schema builder, YAML changelog workflow, and `cmd/mkit` CLI guide, see [`README.md`](../../README.md).

## Usage

`mkit/dialect/sqlite` depends only on the Go standard library's `database/sql` — it is completely driver-agnostic and works with any SQLite `database/sql` driver (such as pure-Go `modernc.org/sqlite`, `github.com/mattn/go-sqlite3`, or `github.com/ncruces/go-sqlite3`).

### Live Provider (`Runner`)

```go
package main

import (
	"context"
	"database/sql"
	"log"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/sqlite"
	_ "modernc.org/sqlite"
)

func main() {
	db, err := sql.Open("sqlite", "./app.db?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	provider, err := sqlite.NewProvider(db)
	if err != nil {
		log.Fatal(err)
	}

	runner, err := mkit.NewRunner(provider, "./migrations")
	if err != nil {
		log.Fatal(err)
	}

	if _, err := runner.Up(context.Background()); err != nil {
		log.Fatal(err)
	}
}
```

### Offline Dialect (`Preview` / `RenderUp` / `RenderDown`)

```go
preview, err := mkit.PreviewDir("./migrations", sqlite.New(), "0001")
```

---

## SQLite 3.35+ Conventions

### Type Mapping

| `TableBuilder` Method          | SQLite SQL                | Notes                                                                         |
| ------------------------------ | ------------------------- | ----------------------------------------------------------------------------- |
| `StringColumn(name)`           | `TEXT`                    | Bounded `.MaxLen(n)` also maps to `TEXT` so length edits never rebuild tables |
| `IntColumn(name)`              | `INTEGER`                 | Signed up to 64-bit                                                           |
| `Int64Column(name)`            | `INTEGER`                 | Signed up to 64-bit                                                           |
| `Float64Column(name)`          | `REAL`                    | IEEE 754 8-byte float                                                         |
| `DecimalColumn(name, p, s)`    | `NUMERIC`                 | Validates `p > 0`, `0 <= s <= p`                                              |
| `BoolColumn(name)`             | `INTEGER`                 | Canonical `0`/`1` storage (accepts `TRUE`/`FALSE` defaults)                   |
| `DateTimeColumn(name)`         | `TEXT`                    | ISO-8601 / RFC3339 UTC strings                                                |
| `DateColumn(name)`             | `TEXT`                    | ISO-8601 date strings                                                         |
| `BytesColumn(name)`            | `BLOB`                    | Binary data                                                                   |
| `UUIDColumn(name)`             | `TEXT`                    |                                                                               |
| `JSONColumn(name)`             | `TEXT`                    | Native SQLite JSON1 compatible                                                |
| `EnumColumn(name, vals...)`    | `TEXT` + named `CHECK`    | Editable cleanly via table rebuild when values change                         |
| `CustomColumn(rawType)`        | `<rawType>` verbatim      |                                                                               |

### DDL, Table Rebuilds & Compatibility Notes

- **Baseline version:** Targets **SQLite 3.35+** (`RENAME COLUMN` requires 3.25+, `GENERATED` columns require 3.31+, `DROP COLUMN` requires 3.35+).
- **Quoting:** All identifiers are double-quoted (`"ident"`).
- **Auto-increment:** Single-column integer primary keys with `.AutoIncrement(false)` or `.AutoIncrement(true)` render inline as `"id" INTEGER PRIMARY KEY AUTOINCREMENT` (omitting a duplicate table-level `PRIMARY KEY`). Because SQLite has no strict identity mode blocking explicit inserts, `AutoIncrementStrict` is accepted and ignored (toggling it alone produces zero SQL and zero rebuilds). `AutoIncrement` on composite primary keys or non-PK columns is rejected with `ErrInvalidOperation`.
- **Generated columns:** `.GeneratedStored(expr)` and `.GeneratedVirtual(expr)` are supported; generated columns cannot be part of a primary key (`ErrInvalidOperation`).
- **Native `ALTER TABLE` vs Automatic Table Rebuilds:**
  - Native in-place DDL is used for `CREATE TABLE`, `DROP TABLE`, `RENAME TABLE`, `RENAME COLUMN`, `CREATE INDEX`, `DROP INDEX`, and any `ADD COLUMN` / `DROP COLUMN` permitted natively by SQLite.
  - Operations SQLite's `ALTER TABLE` cannot apply in place (`ALTER COLUMN`, `SET/DROP PRIMARY KEY`, `ADD/DROP UNIQUE`, `ADD/DROP CHECK`, `ADD/DROP FOREIGN KEY`, and restricted `ADD COLUMN` / `DROP COLUMN` such as `UNIQUE`, `CHECK`/`Enum`, `STORED` generated columns, or non-constant defaults like `CURRENT_TIMESTAMP`) automatically use SQLite's standard temporary-table rebuild sequence (`CREATE TABLE "__mkit_new_..."` → `INSERT INTO ... SELECT ...` → `DROP TABLE` → `ALTER TABLE ... RENAME TO` → recreate indexes).
  - SQLite-equivalent column edits (such as changing `String.MaxLen`, `Int` ↔ `Int64`, `Decimal` precision/scale, or toggling `AutoIncrementStrict`) emit **zero** SQL statements and never trigger a rebuild.
- **Foreign-key-safe rebuilds (`Provider`):**
  - When a migration includes a table rebuild and `PRAGMA foreign_keys` is enabled on the connection, `Provider` pins a single `*sql.Conn`, disables `PRAGMA foreign_keys = OFF` *before* `BEGIN`, executes the rebuild inside the transaction, verifies integrity with `PRAGMA foreign_key_check` prior to `COMMIT` (rolling back atomically on any violation), and restores `PRAGMA foreign_keys = ON` after the transaction completes.
  - This guarantees parent-table rebuilds never fail or trigger `ON DELETE CASCADE` on child tables.
- **Indexes:**
  - Supports single/composite columns, `ASC`/`DESC` ordering, expression keys (`((lower("email")))`), partial `WHERE` predicates, and default / `IndexBTree` (omitting `USING`).
  - Unsupported SQLite index options (`Include`, `NullsNotDistinct`, `NullsFirst`/`NullsLast`, `OpClass`, and `GIN`/`GiST`/`SPGiST`/`Hash`/`BRIN` methods) fail loudly with `ErrInvalidOperation`.
- **Raw SQL (`raw_sql`) & `transactional: false`:**
  - Optional `dialect` guard accepts `""`, `"sqlite"`, or `"sqlite3"` (case-insensitive); omitted `down` returns `ErrIrreversibleMigration`; `down: []` is an explicit no-op.
  - `transactional: false` executes statements sequentially outside a transaction on a single pinned `*sql.Conn` (for example, `VACUUM;` or `PRAGMA` statements forbidden inside transactions).
- **Tracking table (`"mkit_migrations"`):**
  - Strictly read-only on `LoadApplied` (queries `sqlite_master` and returns `(nil, nil)` if absent).
  - Lazily created on the first applied migration via `ApplyUp`.
