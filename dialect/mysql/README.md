# mkit/dialect/mysql

`mkit/dialect/mysql` provides the **MySQL 8.0+** [`mkit.Dialect`](../../README.md#extending-mkit-custom-dialects--providers) (offline SQL renderer) and [`mkit.Provider`](../../README.md#programmatic-go-api) (live executor) for [`mkit`](../../README.md).

Importing this package automatically registers the `"mysql"` dialect with `mkit.RegisterDialect`.

> For the full schema builder, YAML changelog workflow, and `cmd/mkit` CLI guide, see [`README.md`](../../README.md).

## Usage

`mkit/dialect/mysql` depends only on the Go standard library's `database/sql` — it is completely driver-agnostic and works with any MySQL driver (such as `github.com/go-sql-driver/mysql`).

### Live Provider (`Runner`)

```go
package main

import (
	"context"
	"database/sql"
	"log"
	"os"

	_ "github.com/go-sql-driver/mysql"
	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/mysql"
)

func main() {
	db, err := sql.Open("mysql", os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	provider, err := mysql.NewProvider(db)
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
preview, err := mkit.PreviewDir("./migrations", mysql.New(), "0001")
```

---

## MySQL 8.0+ Conventions

### Type Mapping

| `TableBuilder` Method        | MySQL 8.0+ SQL                       |
| ---------------------------- | ------------------------------------ |
| `StringColumn(name)`         | `TEXT`                               |
| `StringColumn(name).MaxLen(n)` | `VARCHAR(n)`                       |
| `IntColumn(name)`            | `INT`                                |
| `Int64Column(name)`          | `BIGINT`                             |
| `Float64Column(name)`        | `DOUBLE`                             |
| `DecimalColumn(name, p, s)`  | `DECIMAL(p, s)`                      |
| `BoolColumn(name)`           | `BOOLEAN`                            |
| `DateTimeColumn(name)`       | `DATETIME(6)`                        |
| `DateColumn(name)`           | `DATE`                               |
| `BytesColumn(name)`          | `LONGBLOB`                           |
| `UUIDColumn(name)`           | `CHAR(36)`                           |
| `JSONColumn(name)`           | `JSON`                               |
| `EnumColumn(name, vals...)`  | `VARCHAR(255)` + named `CHECK`       |
| `CustomColumn(rawType)`      | `<rawType>` verbatim                 |

### DDL, Constraints & Compatibility Notes

- **Baseline version:** Targets **MySQL 8.0+** (enforced `CHECK` constraints require 8.0.16+, functional/expression indexes require 8.0.13+, `RENAME COLUMN` and `DESC` index sorting require 8.0+).
- **Quoting & engine:** All identifiers are backtick-quoted (`` `ident` ``). Tables are created with `ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`.
- **Auto-increment:** Both `.AutoIncrement(false)` and `.AutoIncrement(true)` render `AUTO_INCREMENT` (MySQL has no strict identity mode that blocks explicit inserts, so `AutoIncrementStrict` is ignored).
- **Generated columns:** `.GeneratedStored(expr)` renders `GENERATED ALWAYS AS (<expr>) STORED` and `.GeneratedVirtual(expr)` renders `GENERATED ALWAYS AS (<expr>) VIRTUAL`. Updating an expression with the same storage kind uses `MODIFY COLUMN`; converting between regular/auto-increment and generated or switching `STORED` ↔ `VIRTUAL` emits a `-- WARNING:` and recreates the column while preserving surviving dependent constraints and indexes.
- **Key-length enforcement:** MySQL rejects unbounded `TEXT`, `LONGBLOB`, and `JSON` columns in primary keys, `UNIQUE` constraints, foreign keys, and plain index keys. `dialect/mysql` rejects them at render time with `ErrInvalidOperation` — call `.MaxLen(n)` (for example, `.MaxLen(255)`) on indexed/unique/PK string columns, or use `.Expr(...)` for JSON functional indexes.
- **Indexes:**
  - Supports single/composite columns, `ASC`/`DESC` ordering, expression keys (`((lower(email)))`), and `USING BTREE` / `USING HASH` (`ASC`/`DESC` is rejected on `HASH`).
  - PostgreSQL-only clauses (`Where`, `Include`, `NullsNotDistinct`, `NullsFirst`/`NullsLast`, `OpClass`, and `GIN`/`GiST`/`SPGiST`/`BRIN` methods) fail loudly at render time with `ErrInvalidOperation`.
- **Enums:** Rendered as `VARCHAR(255)` with a named `CHECK` constraint (`chk_<table>_<col>_enum`) so values can be evolved cleanly and indexed without MySQL `ENUM` quirks.
- **Transactions & implicit DDL commits:** MySQL implicitly commits active transactions whenever DDL (`CREATE TABLE`, `ALTER TABLE`, `DROP TABLE`, `CREATE INDEX`, `DROP INDEX`) runs. `Provider` still wraps transactional changelogs in `BeginTx`/`Commit` (keeping pure-DML `raw_sql` backfills atomic) and executes `transactional: false` changelogs outside a transaction on a single pinned `*sql.Conn`.
- **Raw SQL (`raw_sql`):** Optional `dialect` guard accepts `""`, `"mysql"`, or `"mariadb"` (case-insensitive); omitted `down` returns `ErrIrreversibleMigration`; `down: []` is an explicit no-op.
- **Tracking table (`` `mkit_migrations` ``):**
  - Strictly read-only on `LoadApplied` (queries `information_schema.tables` in `DATABASE()` and returns `(nil, nil)` if absent).
  - Lazily created on the first applied migration via `ApplyUp`.
