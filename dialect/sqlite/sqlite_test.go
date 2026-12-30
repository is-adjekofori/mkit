package sqlite_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/sqlite"
	_ "modernc.org/sqlite"
)

func openTestSQLite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("open in-memory sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func execStmts(t *testing.T, db *sql.DB, stmts []string) {
	t.Helper()
	for i, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("statement #%d failed: %v\nSQL:\n%s", i+1, err, stmt)
		}
	}
}

func TestDialectRegistrationAndDSNInference(t *testing.T) {
	for _, name := range []string{"sqlite", "sqlite3", "SQLITE", "SQLITE3"} {
		d, err := mkit.DialectByName(name)
		if err != nil {
			t.Fatalf("DialectByName(%q): %v", name, err)
		}
		if d.Name() != "sqlite" {
			t.Fatalf("DialectByName(%q).Name() = %q, want sqlite", name, d.Name())
		}
	}

	dsns := []string{
		":memory:",
		"sqlite:///tmp/app.db",
		"sqlite3://./local.sqlite3",
		"file:app.db?cache=shared",
		"app.db",
		"/var/lib/data.sqlite",
		"app.sqlite3?_pragma=foreign_keys(1)",
	}
	for _, dsn := range dsns {
		d, err := mkit.DialectFromDSN(dsn)
		if err != nil {
			t.Fatalf("DialectFromDSN(%q): %v", dsn, err)
		}
		if d.Name() != "sqlite" {
			t.Fatalf("DialectFromDSN(%q) = %q, want sqlite", dsn, d.Name())
		}
	}
}

type allTypesUser struct{}

func (allTypesUser) Migrate(t *mkit.TableBuilder) {
	t.TableName("users")
	t.Int64Column("id").PrimaryKey().AutoIncrement(false)
	t.StringColumn("email").NotNull().Unique().MaxLen(255)
	t.StringColumn("bio")
	t.IntColumn("age").Check(`"age" >= 0`)
	t.Float64Column("rating").Default("0.0")
	t.DecimalColumn("balance", 12, 2).NotNull().Default("0")
	t.BoolColumn("active").NotNull().Default("1")
	t.DateTimeColumn("created_at").NotNull().Default("CURRENT_TIMESTAMP")
	t.DateColumn("birth_date")
	t.BytesColumn("avatar")
	t.UUIDColumn("external_id").NotNull().Unique()
	t.JSONColumn("metadata")
	t.EnumColumn("role", "user", "admin", "mod's").NotNull().Default("'user'")
	t.CustomColumn("raw_tag", "TEXT").Default("'none'")
	t.StringColumn("email_lower").GeneratedVirtual(`lower("email")`)
	t.IntColumn("age_plus_one").GeneratedStored(`"age" + 1`)
	t.Unique("", "email", "external_id")
	t.Check("chk_users_balance_nonneg", `"balance" >= 0`)
	t.Index("idx_users_email_active", "email").Where(`"active" = 1`)
	t.UniqueIndex("uidx_users_lower_email").Expr(`lower("email")`).Desc()
}

type allTypesOrder struct{}

func (allTypesOrder) Migrate(t *mkit.TableBuilder) {
	t.TableName("orders")
	t.Int64Column("tenant_id").NotNull()
	t.Int64Column("seq").NotNull()
	t.Int64Column("user_id").NotNull().References("users", "id").OnDelete(mkit.Cascade).OnUpdate(mkit.Restrict)
	t.PrimaryKey("tenant_id", "seq")
	t.Index("", "user_id").Method(mkit.IndexBTree)
}

func TestRenderCreateTableAllTypesAndLiveExecution(t *testing.T) {
	schema, err := mkit.Collect(allTypesUser{}, allTypesOrder{})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	cl, err := mkit.Diff(nil, schema, nil)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}

	d := sqlite.New()
	up, err := d.RenderUp(cl, nil)
	if err != nil {
		t.Fatalf("RenderUp: %v", err)
	}
	down, err := d.RenderDown(cl, nil)
	if err != nil {
		t.Fatalf("RenderDown: %v", err)
	}

	joinedUp := strings.Join(up, "\n")
	wantFragments := []string{
		`CREATE TABLE "users"`,
		`"id" INTEGER PRIMARY KEY AUTOINCREMENT`,
		`"email" TEXT NOT NULL CONSTRAINT "uq_users_email" UNIQUE`,
		`"bio" TEXT`,
		`"age" INTEGER CONSTRAINT "chk_users_age" CHECK ("age" >= 0)`,
		`"rating" REAL DEFAULT 0.0`,
		`"balance" NUMERIC NOT NULL DEFAULT 0`,
		`"active" INTEGER NOT NULL DEFAULT 1`,
		`"created_at" TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP`,
		`"birth_date" TEXT`,
		`"avatar" BLOB`,
		`"external_id" TEXT NOT NULL CONSTRAINT "uq_users_external_id" UNIQUE`,
		`"metadata" TEXT`,
		`"role" TEXT NOT NULL DEFAULT 'user' CONSTRAINT "chk_users_role_enum" CHECK ("role" IN ('user', 'admin', 'mod''s'))`,
		`"raw_tag" TEXT DEFAULT 'none'`,
		`"email_lower" TEXT GENERATED ALWAYS AS (lower("email")) VIRTUAL`,
		`"age_plus_one" INTEGER GENERATED ALWAYS AS ("age" + 1) STORED`,
		`CONSTRAINT "chk_users_balance_nonneg" CHECK ("balance" >= 0)`,
		`CREATE INDEX "idx_users_email_active" ON "users" ("email") WHERE "active" = 1;`,
		`CREATE UNIQUE INDEX "uidx_users_lower_email" ON "users" ((lower("email")) DESC);`,
		`CREATE TABLE "orders"`,
		`CONSTRAINT "pk_orders" PRIMARY KEY ("tenant_id", "seq")`,
		`CONSTRAINT "fk_orders_user_id" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON DELETE CASCADE ON UPDATE RESTRICT`,
		`CREATE INDEX "idx_orders_user_id" ON "orders" ("user_id");`,
	}
	for _, want := range wantFragments {
		if !strings.Contains(joinedUp, want) {
			t.Errorf("RenderUp missing %q\nfull SQL:\n%s", want, joinedUp)
		}
	}
	// Single-column AUTOINCREMENT PK must NOT emit a duplicate table-level PRIMARY KEY.
	if strings.Contains(joinedUp, `CONSTRAINT "pk_users" PRIMARY KEY`) {
		t.Errorf("RenderUp emitted duplicate table-level PK for inline AUTOINCREMENT column:\n%s", joinedUp)
	}
	// B-Tree method must NOT emit USING BTREE (invalid in SQLite).
	if strings.Contains(joinedUp, "USING") {
		t.Errorf("SQLite CREATE INDEX must not emit USING clause:\n%s", joinedUp)
	}

	// Execute live against real SQLite!
	db := openTestSQLite(t)
	execStmts(t, db, up)

	// Insert a valid user (omitting id to prove AUTOINCREMENT works) and verify generated cols.
	if _, err := db.Exec(`INSERT INTO "users" ("email", "age", "external_id", "role") VALUES ('Alice@Example.COM', 30, 'uuid-1', 'mod''s');`); err != nil {
		t.Fatalf("insert valid user: %v", err)
	}
	var id int64
	var emailLower string
	var agePlusOne int
	if err := db.QueryRow(`SELECT "id", "email_lower", "age_plus_one" FROM "users";`).Scan(&id, &emailLower, &agePlusOne); err != nil {
		t.Fatalf("select generated columns: %v", err)
	}
	if id != 1 || emailLower != "alice@example.com" || agePlusOne != 31 {
		t.Fatalf("got (%d, %q, %d), want (1, 'alice@example.com', 31)", id, emailLower, agePlusOne)
	}

	// Enum check rejects invalid values.
	if _, err := db.Exec(`INSERT INTO "users" ("email", "external_id", "role") VALUES ('b@x.com', 'uuid-2', 'superuser');`); err == nil {
		t.Fatal("expected CHECK constraint failure for invalid enum value")
	}

	// Expression unique index rejects case-insensitive duplicate email.
	if _, err := db.Exec(`INSERT INTO "users" ("email", "external_id") VALUES ('alice@example.com', 'uuid-3');`); err == nil {
		t.Fatal("expected unique expression index failure for duplicate lowercase email")
	}

	// Foreign key rejects nonexistent user_id.
	if _, err := db.Exec(`INSERT INTO "orders" ("tenant_id", "seq", "user_id") VALUES (1, 1, 999);`); err == nil {
		t.Fatal("expected FK failure for nonexistent user_id")
	}

	// Roll back cleanly in live SQLite.
	execStmts(t, db, down)
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('users', 'orders');`).Scan(&count); err != nil {
		t.Fatalf("check tables dropped: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 remaining tables after RenderDown, got %d", count)
	}
}

func TestAutoIncrementStrictIsIgnoredAndNoOp(t *testing.T) {
	d := sqlite.New()

	s1 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "items",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true, AutoIncrementStrict: false},
			},
		}},
	}
	s2 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "items",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true, AutoIncrementStrict: true},
			},
		}},
	}

	// Creating with AutoIncrement(true) renders standard INTEGER PRIMARY KEY AUTOINCREMENT.
	clCreate, err := mkit.Diff(nil, s2, nil)
	if err != nil {
		t.Fatalf("Diff create: %v", err)
	}
	createStmts, err := d.RenderUp(clCreate, nil)
	if err != nil {
		t.Fatalf("RenderUp create: %v", err)
	}
	if !strings.Contains(createStmts[0], `"id" INTEGER PRIMARY KEY AUTOINCREMENT`) {
		t.Fatalf("unexpected CREATE TABLE SQL:\n%s", createStmts[0])
	}

	// Toggling AutoIncrementStrict alone must produce ZERO statements (no rebuild!).
	clToggle, err := mkit.Diff(s1, s2, nil)
	if err != nil {
		t.Fatalf("Diff toggle: %v", err)
	}
	upToggle, err := d.RenderUp(clToggle, s1)
	if err != nil {
		t.Fatalf("RenderUp toggle: %v", err)
	}
	if len(upToggle) != 0 {
		t.Fatalf("expected 0 SQL statements for strict-only toggle, got %v", upToggle)
	}
	downToggle, err := d.RenderDown(clToggle, s1)
	if err != nil {
		t.Fatalf("RenderDown toggle: %v", err)
	}
	if len(downToggle) != 0 {
		t.Fatalf("expected 0 DOWN SQL statements for strict-only toggle, got %v", downToggle)
	}
}

func TestAlterColumnNoOpsAvoidRebuilds(t *testing.T) {
	d := sqlite.New()

	base := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "docs",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt, PrimaryKey: true, NotNull: true},
				{Name: "title", Type: mkit.TypeString, MaxLen: 100, NotNull: true},
				{Name: "price", Type: mkit.TypeDecimal, Precision: 10, Scale: 2},
			},
		}},
	}
	next := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "docs",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
				{Name: "title", Type: mkit.TypeString, MaxLen: 255, NotNull: true},
				{Name: "price", Type: mkit.TypeDecimal, Precision: 14, Scale: 4},
			},
		}},
	}

	cl, err := mkit.Diff(base, next, nil)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	up, err := d.RenderUp(cl, base)
	if err != nil {
		t.Fatalf("RenderUp: %v", err)
	}
	if len(up) != 0 {
		t.Fatalf("expected zero SQL statements for SQLite-equivalent column edits, got:\n%s", strings.Join(up, "\n"))
	}
	down, err := d.RenderDown(cl, base)
	if err != nil {
		t.Fatalf("RenderDown: %v", err)
	}
	if len(down) != 0 {
		t.Fatalf("expected zero DOWN SQL statements, got:\n%s", strings.Join(down, "\n"))
	}
}

func TestInvalidSQLiteConstructsRejected(t *testing.T) {
	d := sqlite.New()

	t.Run("AutoIncrement on composite PK", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:  mkit.OpCreateTable,
				Table: "t",
				TableDef: &mkit.Table{
					Name:       "t",
					PrimaryKey: []string{"a", "b"},
					Columns: []*mkit.Column{
						{Name: "a", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
						{Name: "b", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
					},
				},
			}},
		}
		if _, err := d.RenderUp(cl, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Fatalf("got %v, want ErrInvalidOperation", err)
		}
	})

	t.Run("AutoIncrement on non-PK column", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:  mkit.OpCreateTable,
				Table: "t",
				TableDef: &mkit.Table{
					Name:       "t",
					PrimaryKey: []string{"id"},
					Columns: []*mkit.Column{
						{Name: "id", Type: mkit.TypeString, PrimaryKey: true, NotNull: true},
						{Name: "seq", Type: mkit.TypeInt64, NotNull: true, AutoIncrement: true},
					},
				},
			}},
		}
		if _, err := d.RenderUp(cl, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Fatalf("got %v, want ErrInvalidOperation", err)
		}
	})

	t.Run("Generated column in PK", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:  mkit.OpCreateTable,
				Table: "t",
				TableDef: &mkit.Table{
					Name:       "t",
					PrimaryKey: []string{"k"},
					Columns: []*mkit.Column{
						{Name: "a", Type: mkit.TypeInt, NotNull: true},
						{Name: "k", Type: mkit.TypeInt, PrimaryKey: true, NotNull: true, Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedStored, Expr: `"a" + 1`}},
					},
				},
			}},
		}
		if _, err := d.RenderUp(cl, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Fatalf("got %v, want ErrInvalidOperation", err)
		}
	})

	baseSchema := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "items",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
				{Name: "name", Type: mkit.TypeString},
				{Name: "tag", Type: mkit.TypeString},
			},
		}},
	}

	unsupportedIndexes := []struct {
		name string
		ix   *mkit.Index
	}{
		{"GIN method", &mkit.Index{Name: "idx_gin", Columns: []string{"name"}, Method: mkit.IndexGIN}},
		{"GiST method", &mkit.Index{Name: "idx_gist", Columns: []string{"name"}, Method: mkit.IndexGiST}},
		{"SPGiST method", &mkit.Index{Name: "idx_spgist", Columns: []string{"name"}, Method: mkit.IndexSPGiST}},
		{"Hash method", &mkit.Index{Name: "idx_hash", Columns: []string{"name"}, Method: mkit.IndexHash}},
		{"BRIN method", &mkit.Index{Name: "idx_brin", Columns: []string{"name"}, Method: mkit.IndexBRIN}},
		{"NULLS FIRST", &mkit.Index{Name: "idx_nf", Keys: []mkit.IndexKey{{Column: "name", Nulls: mkit.NullsFirst}}}},
		{"NULLS LAST", &mkit.Index{Name: "idx_nl", Keys: []mkit.IndexKey{{Column: "name", Nulls: mkit.NullsLast}}}},
		{"OpClass", &mkit.Index{Name: "idx_op", Keys: []mkit.IndexKey{{Column: "name", OpClass: "varchar_pattern_ops"}}}},
		{"Include", &mkit.Index{Name: "idx_inc", Columns: []string{"name"}, Include: []string{"tag"}}},
		{"NullsNotDistinct", &mkit.Index{Name: "idx_nnd", Columns: []string{"name"}, Unique: true, NullsNotDistinct: true}},
	}
	for _, tc := range unsupportedIndexes {
		t.Run("unsupported index: "+tc.name, func(t *testing.T) {
			cl := &mkit.Changelog{
				Version:    mkit.ChangelogVersion,
				Operations: []mkit.Operation{{Type: mkit.OpCreateIndex, Table: "items", Index: tc.ix}},
			}
			if _, err := d.RenderUp(cl, baseSchema); !errors.Is(err, mkit.ErrInvalidOperation) {
				t.Fatalf("expected ErrInvalidOperation for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestNativeAddDropColumnVsRebuild(t *testing.T) {
	d := sqlite.New()

	base := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "accounts",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
				{Name: "name", Type: mkit.TypeString, NotNull: true},
			},
		}},
	}

	db := openTestSQLite(t)
	initCL, err := mkit.Diff(nil, base, nil)
	if err != nil {
		t.Fatalf("Diff init: %v", err)
	}
	initSQL, err := d.RenderUp(initCL, nil)
	if err != nil {
		t.Fatalf("RenderUp init: %v", err)
	}
	execStmts(t, db, initSQL)
	if _, err := db.Exec(`INSERT INTO "accounts" ("name") VALUES ('Acme');`); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	// 1. Native ADD COLUMN: nullable, NOT NULL with constant default, and VIRTUAL generated.
	nativeCols := []*mkit.Column{
		{Name: "nickname", Type: mkit.TypeString},
		{Name: "tier", Type: mkit.TypeString, NotNull: true, Default: "'free'"},
		{Name: "upper_name", Type: mkit.TypeString, Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedVirtual, Expr: `upper("name")`}},
	}
	cur := base
	for _, col := range nativeCols {
		cl := &mkit.Changelog{
			Version:    mkit.ChangelogVersion,
			Operations: []mkit.Operation{{Type: mkit.OpAddColumn, Table: "accounts", Column: col}},
		}
		up, err := d.RenderUp(cl, cur)
		if err != nil {
			t.Fatalf("RenderUp native add %s: %v", col.Name, err)
		}
		if len(up) != 1 || !strings.HasPrefix(up[0], `ALTER TABLE "accounts" ADD COLUMN `) {
			t.Fatalf("expected single native ADD COLUMN for %s, got:\n%s", col.Name, strings.Join(up, "\n"))
		}
		execStmts(t, db, up)

		down, err := d.RenderDown(cl, cur)
		if err != nil {
			t.Fatalf("RenderDown native add %s: %v", col.Name, err)
		}
		if len(down) != 1 || down[0] != `ALTER TABLE "accounts" DROP COLUMN "`+col.Name+`";` {
			t.Fatalf("expected single native DROP COLUMN for %s, got:\n%s", col.Name, strings.Join(down, "\n"))
		}
		execStmts(t, db, down)
	}

	// 2. Rebuild-required ADD COLUMN: Unique, CURRENT_TIMESTAMP default, expression default, STORED generated.
	rebuildCols := []*mkit.Column{
		{Name: "slug", Type: mkit.TypeString, Unique: true},
		{Name: "created_at", Type: mkit.TypeDateTime, NotNull: true, Default: "CURRENT_TIMESTAMP"},
		{Name: "code", Type: mkit.TypeString, Default: `(lower('ABC'))`},
		{Name: "name_len", Type: mkit.TypeInt, Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedStored, Expr: `length("name")`}},
	}
	for _, col := range rebuildCols {
		cl := &mkit.Changelog{
			Version:    mkit.ChangelogVersion,
			Operations: []mkit.Operation{{Type: mkit.OpAddColumn, Table: "accounts", Column: col}},
		}
		up, err := d.RenderUp(cl, cur)
		if err != nil {
			t.Fatalf("RenderUp rebuild add %s: %v", col.Name, err)
		}
		if !strings.Contains(up[0], "SQLite table rebuild") {
			t.Fatalf("expected table rebuild for %s, got:\n%s", col.Name, strings.Join(up, "\n"))
		}
		execStmts(t, db, up)

		// Verify existing row survived!
		var name string
		if err := db.QueryRow(`SELECT "name" FROM "accounts";`).Scan(&name); err != nil || name != "Acme" {
			t.Fatalf("after adding %s: got name=%q err=%v, want 'Acme'", col.Name, name, err)
		}

		// Roll back cleanly too!
		down, err := d.RenderDown(cl, cur)
		if err != nil {
			t.Fatalf("RenderDown rebuild add %s: %v", col.Name, err)
		}
		execStmts(t, db, down)
		if err := db.QueryRow(`SELECT "name" FROM "accounts";`).Scan(&name); err != nil || name != "Acme" {
			t.Fatalf("after rolling back %s: got name=%q err=%v, want 'Acme'", col.Name, name, err)
		}
	}
}

func TestDropColumnWithCheckOrPartialIndexUsesRebuild(t *testing.T) {
	d := sqlite.New()

	base := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "posts",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
				{Name: "status", Type: mkit.TypeEnum, EnumValues: []string{"draft", "live"}, NotNull: true, Default: "'draft'"},
				{Name: "score", Type: mkit.TypeInt, Check: `"score" >= 0`},
				{Name: "plain", Type: mkit.TypeString},
			},
		}},
	}

	db := openTestSQLite(t)
	initCL, _ := mkit.Diff(nil, base, nil)
	initSQL, err := d.RenderUp(initCL, nil)
	if err != nil {
		t.Fatalf("RenderUp init: %v", err)
	}
	execStmts(t, db, initSQL)
	if _, err := db.Exec(`INSERT INTO "posts" ("status", "score", "plain") VALUES ('live', 10, 'hello');`); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	// Dropping enum column must rebuild (SQLite rejects DROP COLUMN on CHECK-constrained columns).
	clDropEnum := &mkit.Changelog{
		Version:    mkit.ChangelogVersion,
		Operations: []mkit.Operation{{Type: mkit.OpDropColumn, Table: "posts", ColumnName: "status"}},
	}
	upEnum, err := d.RenderUp(clDropEnum, base)
	if err != nil {
		t.Fatalf("RenderUp drop enum: %v", err)
	}
	if !strings.Contains(upEnum[0], "SQLite table rebuild") {
		t.Fatalf("expected rebuild when dropping enum column, got:\n%s", strings.Join(upEnum, "\n"))
	}
	execStmts(t, db, upEnum)

	downEnum, err := d.RenderDown(clDropEnum, base)
	if err != nil {
		t.Fatalf("RenderDown drop enum: %v", err)
	}
	if !strings.Contains(downEnum[0], "-- WARNING:") {
		t.Fatalf("expected WARNING on rollback of drop column:\n%s", downEnum[0])
	}
	execStmts(t, db, downEnum)

	// Dropping plain column uses native ALTER TABLE DROP COLUMN.
	clDropPlain := &mkit.Changelog{
		Version:    mkit.ChangelogVersion,
		Operations: []mkit.Operation{{Type: mkit.OpDropColumn, Table: "posts", ColumnName: "plain"}},
	}
	upPlain, err := d.RenderUp(clDropPlain, base)
	if err != nil {
		t.Fatalf("RenderUp drop plain: %v", err)
	}
	if len(upPlain) != 1 || upPlain[0] != `ALTER TABLE "posts" DROP COLUMN "plain";` {
		t.Fatalf("expected native DROP COLUMN for plain col, got:\n%s", strings.Join(upPlain, "\n"))
	}
	execStmts(t, db, upPlain)
}

func TestRenameTableAndRenameColumnLive(t *testing.T) {
	d := sqlite.New()

	s1 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "people",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
				{Name: "status", Type: mkit.TypeEnum, EnumValues: []string{"a", "b"}, NotNull: true},
			},
		}},
	}

	db := openTestSQLite(t)
	initCL, _ := mkit.Diff(nil, s1, nil)
	initSQL, _ := d.RenderUp(initCL, nil)
	execStmts(t, db, initSQL)
	if _, err := db.Exec(`INSERT INTO "people" ("status") VALUES ('a');`); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	cl := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{Type: mkit.OpRenameTable, From: "people", To: "members"},
			{Type: mkit.OpRenameColumn, Table: "members", From: "status", To: "state"},
		},
	}

	up, err := d.RenderUp(cl, s1)
	if err != nil {
		t.Fatalf("RenderUp: %v", err)
	}
	if len(up) != 2 ||
		up[0] != `ALTER TABLE "people" RENAME TO "members";` ||
		up[1] != `ALTER TABLE "members" RENAME COLUMN "status" TO "state";` {
		t.Fatalf("unexpected rename UP SQL:\n%s", strings.Join(up, "\n"))
	}
	execStmts(t, db, up)

	// Confirm SQLite updated the enum CHECK constraint to the renamed column.
	if _, err := db.Exec(`INSERT INTO "members" ("state") VALUES ('invalid');`); err == nil {
		t.Fatal("expected CHECK constraint to enforce on renamed column 'state'")
	}

	down, err := d.RenderDown(cl, s1)
	if err != nil {
		t.Fatalf("RenderDown: %v", err)
	}
	execStmts(t, db, down)

	var st string
	if err := db.QueryRow(`SELECT "status" FROM "people";`).Scan(&st); err != nil || st != "a" {
		t.Fatalf("after rollback: status=%q err=%v, want 'a'", st, err)
	}
}

func TestAlterColumnAndMultiStepPKTransitionsLive(t *testing.T) {
	d := sqlite.New()

	// Start with single AUTOINCREMENT PK + regular col + generated col.
	s1 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "records",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: true},
				{Name: "tenant_id", Type: mkit.TypeInt64, NotNull: true},
				{Name: "val", Type: mkit.TypeInt, NotNull: true},
				{Name: "doubled", Type: mkit.TypeInt, Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedStored, Expr: `"val" * 2`}},
			},
			Indexes: []*mkit.Index{{Name: "idx_records_tenant", Columns: []string{"tenant_id"}}},
		}},
	}
	// Transition to composite PK (id, tenant_id) with AutoIncrement removed, and turn 'doubled' back into a regular column!
	s2 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "records",
			PrimaryKey: []string{"id", "tenant_id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true, AutoIncrement: false},
				{Name: "tenant_id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
				{Name: "val", Type: mkit.TypeInt, NotNull: true},
				{Name: "doubled", Type: mkit.TypeInt, NotNull: true},
			},
			Indexes: []*mkit.Index{{Name: "idx_records_tenant", Columns: []string{"tenant_id"}}},
		}},
	}

	db := openTestSQLite(t)
	cl1, err := mkit.Diff(nil, s1, nil)
	if err != nil {
		t.Fatalf("Diff s1: %v", err)
	}
	sql1, err := d.RenderUp(cl1, nil)
	if err != nil {
		t.Fatalf("RenderUp s1: %v", err)
	}
	execStmts(t, db, sql1)
	if _, err := db.Exec(`INSERT INTO "records" ("tenant_id", "val") VALUES (7, 21);`); err != nil {
		t.Fatalf("seed record: %v", err)
	}

	cl2, err := mkit.Diff(s1, s2, nil)
	if err != nil {
		t.Fatalf("Diff s1->s2: %v", err)
	}
	up2, err := d.RenderUp(cl2, s1)
	if err != nil {
		t.Fatalf("RenderUp s1->s2: %v", err)
	}
	execStmts(t, db, up2)

	// Verify previously generated column preserved its computed value (42) and index survived!
	var doubled int
	if err := db.QueryRow(`SELECT "doubled" FROM "records" WHERE "id" = 1 AND "tenant_id" = 7;`).Scan(&doubled); err != nil || doubled != 42 {
		t.Fatalf("got doubled=%d err=%v, want 42", doubled, err)
	}
	var idxExists int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_records_tenant';`).Scan(&idxExists); err != nil || idxExists != 1 {
		t.Fatalf("expected idx_records_tenant to survive rebuild, count=%d err=%v", idxExists, err)
	}

	// Roll back s1->s2 and verify AUTOINCREMENT PK + generated column are restored cleanly!
	down2, err := d.RenderDown(cl2, s1)
	if err != nil {
		t.Fatalf("RenderDown s1->s2: %v", err)
	}
	execStmts(t, db, down2)

	if _, err := db.Exec(`INSERT INTO "records" ("tenant_id", "val") VALUES (9, 5);`); err != nil {
		t.Fatalf("insert after rollback to AUTOINCREMENT PK failed: %v", err)
	}
	var newID, newDoubled int
	if err := db.QueryRow(`SELECT "id", "doubled" FROM "records" WHERE "tenant_id" = 9;`).Scan(&newID, &newDoubled); err != nil {
		t.Fatalf("select after rollback: %v", err)
	}
	if newID <= 1 || newDoubled != 10 {
		t.Fatalf("got (id=%d, doubled=%d), want (id>1, doubled=10)", newID, newDoubled)
	}
}

func TestTableConstraintRebuildsAndSelfReferencingFK(t *testing.T) {
	d := sqlite.New()

	s1 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "categories",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
				{Name: "parent_id", Type: mkit.TypeInt64},
				{Name: "name", Type: mkit.TypeString, NotNull: true},
			},
			ForeignKeys: []*mkit.ForeignKey{{
				Name:      "fk_categories_parent_id",
				Column:    "parent_id",
				RefTable:  "categories",
				RefColumn: "id",
			}},
		}},
	}
	s2 := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{{
			Name:       "categories",
			PrimaryKey: []string{"id"},
			Columns: []*mkit.Column{
				{Name: "id", Type: mkit.TypeInt64, PrimaryKey: true, NotNull: true},
				{Name: "parent_id", Type: mkit.TypeInt64},
				{Name: "name", Type: mkit.TypeString, NotNull: true},
			},
			Uniques: []*mkit.UniqueConstraint{{Name: "uq_categories_parent_name", Columns: []string{"parent_id", "name"}}},
			Checks:  []*mkit.CheckConstraint{{Name: "chk_categories_name_nonempty", Expr: `length("name") > 0`}},
			ForeignKeys: []*mkit.ForeignKey{{
				Name:      "fk_categories_parent_id",
				Column:    "parent_id",
				RefTable:  "categories",
				RefColumn: "id",
			}},
		}},
	}

	// Use sqlite.Provider so PRAGMA foreign_keys bracketing protects the self-referencing rebuild!
	db := openTestSQLite(t)
	prov, err := sqlite.NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	cl1, _ := mkit.Diff(nil, s1, nil)
	if _, err := prov.ApplyUp(t.Context(), cl1, nil, mkit.AppliedRecord{Version: "0001", Name: "init", Checksum: "c1"}); err != nil {
		t.Fatalf("ApplyUp 0001: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO "categories" ("id", "parent_id", "name") VALUES (1, NULL, 'Root'), (2, 1, 'Child');`); err != nil {
		t.Fatalf("seed categories: %v", err)
	}

	cl2, err := mkit.Diff(s1, s2, nil)
	if err != nil {
		t.Fatalf("Diff s1->s2: %v", err)
	}
	if _, err := prov.ApplyUp(t.Context(), cl2, s1, mkit.AppliedRecord{Version: "0002", Name: "constraints", Checksum: "c2"}); err != nil {
		t.Fatalf("ApplyUp 0002: %v", err)
	}

	// Verify self-referencing FK + new CHECK + new UNIQUE all enforce!
	if _, err := db.Exec(`INSERT INTO "categories" ("id", "parent_id", "name") VALUES (3, 999, 'Orphan');`); err == nil {
		t.Fatal("expected self-referencing FK failure")
	}
	if _, err := db.Exec(`INSERT INTO "categories" ("id", "parent_id", "name") VALUES (3, 1, '');`); err == nil {
		t.Fatal("expected CHECK constraint failure for empty name")
	}
	if _, err := db.Exec(`INSERT INTO "categories" ("id", "parent_id", "name") VALUES (3, 1, 'Child');`); err == nil {
		t.Fatal("expected UNIQUE constraint failure for duplicate (parent_id, name)")
	}

	// Verify temp table collision avoidance.
	collisionSchema := &mkit.Schema{
		Version: mkit.SchemaVersion,
		Tables: []*mkit.Table{
			s1.Tables[0],
			{Name: "__mkit_new_categories", Columns: []*mkit.Column{{Name: "id", Type: mkit.TypeInt}}},
		},
	}
	upCollision, err := d.RenderUp(cl2, collisionSchema)
	if err != nil {
		t.Fatalf("RenderUp with temp-table name collision: %v", err)
	}
	if !strings.Contains(upCollision[0], `"__mkit_new_categories_1"`) {
		t.Fatalf("expected collision-avoided temp table name __mkit_new_categories_1:\n%s", upCollision[0])
	}

	// Roll back 0002 cleanly.
	if _, err := prov.ApplyDown(t.Context(), cl2, s1, "0002"); err != nil {
		t.Fatalf("ApplyDown 0002: %v", err)
	}
}

func TestRawSQLDialectGuardAndIrreversible(t *testing.T) {
	d := sqlite.New()

	for _, target := range []string{"", "sqlite", "sqlite3", "SQLITE"} {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:    mkit.OpRawSQL,
				Dialect: target,
				Up:      mkit.SQLStatements{"CREATE VIEW v_test AS SELECT 1;"},
				Down:    mkit.SQLStatements{"DROP VIEW v_test;"},
			}},
		}
		up, err := d.RenderUp(cl, nil)
		if err != nil || len(up) != 1 || up[0] != "CREATE VIEW v_test AS SELECT 1;" {
			t.Fatalf("RenderUp(%q) = %v, %v", target, up, err)
		}
		down, err := d.RenderDown(cl, nil)
		if err != nil || len(down) != 1 || down[0] != "DROP VIEW v_test;" {
			t.Fatalf("RenderDown(%q) = %v, %v", target, down, err)
		}
	}

	// Foreign dialect guard rejected.
	for _, target := range []string{"postgres", "mysql"} {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:    mkit.OpRawSQL,
				Dialect: target,
				Up:      mkit.SQLStatements{"SELECT 1;"},
			}},
		}
		if _, err := d.RenderUp(cl, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Fatalf("RenderUp(%q) = %v, want ErrInvalidOperation", target, err)
		}
	}

	// Omitted Down (nil) is irreversible; explicit empty Down ([]) is a no-op.
	clIrrev := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{{
			Type: mkit.OpRawSQL,
			Up:   mkit.SQLStatements{"DELETE FROM legacy;"},
		}},
	}
	if _, err := d.RenderDown(clIrrev, nil); !errors.Is(err, mkit.ErrIrreversibleMigration) {
		t.Fatalf("RenderDown(nil down) = %v, want ErrIrreversibleMigration", err)
	}

	clNoop := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{{
			Type: mkit.OpRawSQL,
			Up:   mkit.SQLStatements{"UPDATE users SET role = 'member';"},
			Down: mkit.SQLStatements{},
		}},
	}
	down, err := d.RenderDown(clNoop, nil)
	if err != nil || len(down) != 0 {
		t.Fatalf("RenderDown(empty down) = %v, %v; want nil, nil", down, err)
	}
}
