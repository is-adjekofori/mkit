package postgres_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/postgres"
)

type migratorFunc func(t *mkit.TableBuilder)

func (fn migratorFunc) Migrate(t *mkit.TableBuilder) { fn(t) }

type stubResolver struct {
	tableRenames  map[string]string
	columnRenames map[string]map[string]string
}

func (r *stubResolver) ResolveTableRename(oldName string, _ []string) (string, bool, error) {
	if target, ok := r.tableRenames[oldName]; ok {
		return target, true, nil
	}
	return "", false, nil
}

func (r *stubResolver) ResolveColumnRename(table, oldName string, _ []string) (string, bool, error) {
	if cols, ok := r.columnRenames[table]; ok {
		if target, ok := cols[oldName]; ok {
			return target, true, nil
		}
	}
	return "", false, nil
}

func mustCollect(t *testing.T, models ...mkit.Migrator) *mkit.Schema {
	t.Helper()
	s, err := mkit.Collect(models...)
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	return s
}

func TestInitRegistrationAndDSNInference(t *testing.T) {
	pg, err := mkit.DialectByName("postgres")
	if err != nil || pg.Name() != "postgres" {
		t.Fatalf("DialectByName(postgres) = %v, %v", pg, err)
	}
	pgAlias, err := mkit.DialectByName("  PostgreSQL ")
	if err != nil || pgAlias.Name() != "postgres" {
		t.Fatalf("DialectByName(PostgreSQL) = %v, %v", pgAlias, err)
	}
	fromDSN, err := mkit.DialectFromDSN("postgres://user:pass@localhost:5432/app")
	if err != nil || fromDSN.Name() != "postgres" {
		t.Fatalf("DialectFromDSN(postgres://...) = %v, %v", fromDSN, err)
	}
}

func TestQuoteIdentAndColumnTypesViaRenderUp(t *testing.T) {
	pg := postgres.New()

	// Verify identifier escaping (including embedded double quotes) and every column type.
	typeTests := []struct {
		name string
		col  *mkit.Column
		want string
	}{
		{"string text", &mkit.Column{Name: `weird"col`, Type: mkit.TypeString}, `"weird""col" TEXT`},
		{"string varchar", &mkit.Column{Name: "a", Type: mkit.TypeString, MaxLen: 120}, `"a" VARCHAR(120)`},
		{"int", &mkit.Column{Name: "a", Type: mkit.TypeInt}, `"a" INTEGER`},
		{"int64", &mkit.Column{Name: "a", Type: mkit.TypeInt64}, `"a" BIGINT`},
		{"float64", &mkit.Column{Name: "a", Type: mkit.TypeFloat64}, `"a" DOUBLE PRECISION`},
		{"decimal", &mkit.Column{Name: "a", Type: mkit.TypeDecimal, Precision: 10, Scale: 2}, `"a" NUMERIC(10, 2)`},
		{"bool", &mkit.Column{Name: "a", Type: mkit.TypeBool}, `"a" BOOLEAN`},
		{"datetime", &mkit.Column{Name: "a", Type: mkit.TypeDateTime}, `"a" TIMESTAMPTZ`},
		{"date", &mkit.Column{Name: "a", Type: mkit.TypeDate}, `"a" DATE`},
		{"bytes", &mkit.Column{Name: "a", Type: mkit.TypeBytes}, `"a" BYTEA`},
		{"uuid", &mkit.Column{Name: "a", Type: mkit.TypeUUID}, `"a" UUID`},
		{"json", &mkit.Column{Name: "a", Type: mkit.TypeJSON}, `"a" JSONB`},
		{"enum", &mkit.Column{Name: "a", Type: mkit.TypeEnum, EnumValues: []string{"x"}}, `"a" TEXT CONSTRAINT "chk_t_a_enum" CHECK ("a" IN ('x'))`},
		{"custom", &mkit.Column{Name: "a", Type: mkit.TypeCustom, RawType: "INET"}, `"a" INET`},
	}
	for _, tc := range typeTests {
		t.Run(tc.name, func(t *testing.T) {
			cl := &mkit.Changelog{
				Version: mkit.ChangelogVersion,
				Operations: []mkit.Operation{{
					Type:  mkit.OpCreateTable,
					Table: "t",
					TableDef: &mkit.Table{
						Name:    "t",
						Columns: []*mkit.Column{tc.col},
					},
				}},
			}
			stmts, err := pg.RenderUp(cl, &mkit.Schema{Version: mkit.SchemaVersion})
			if err != nil {
				t.Fatalf("RenderUp failed: %v", err)
			}
			if len(stmts) != 1 || !strings.Contains(stmts[0], tc.want) {
				t.Errorf("RenderUp = %v, want substring %q", stmts, tc.want)
			}
		})
	}

	errCols := []*mkit.Column{
		{Name: "a", Type: mkit.TypeString, MaxLen: -1},
		{Name: "a", Type: mkit.TypeDecimal, Precision: 0, Scale: 0},
		{Name: "a", Type: mkit.TypeCustom, RawType: " "},
		{Name: "a", Type: "unknown"},
	}
	for _, col := range errCols {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:  mkit.OpCreateTable,
				Table: "t",
				TableDef: &mkit.Table{
					Name:    "t",
					Columns: []*mkit.Column{col},
				},
			}},
		}
		if _, err := pg.RenderUp(cl, &mkit.Schema{Version: mkit.SchemaVersion}); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Errorf("RenderUp(%+v) err = %v, want ErrInvalidOperation", col, err)
		}
	}
}

func TestInitialCreateTableUpAndDown(t *testing.T) {
	pg := postgres.New()

	v1 := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
			t.StringColumn("email").NotNull().Unique().MaxLen(255)
			t.EnumColumn("role", "user", "admin", "owner's").NotNull().Default("'user'")
			t.DateTimeColumn("created_at").NotNull().Default("now()")
			t.IntColumn("age").Check("age >= 0")
			t.Check("chk_users_valid", "char_length(email) > 3")
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("jobs")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
			t.Int64Column("client_id").NotNull().Index().References("users", "id").OnDelete(mkit.Cascade).OnUpdate(mkit.NoAction)
			t.StringColumn("title").NotNull()
			t.DecimalColumn("budget", 12, 2)
			t.Unique("uq_jobs_client_title", "client_id", "title")
			t.UniqueIndex("uidx_jobs_title", "title")
		}),
	)

	cl, err := mkit.Diff(nil, v1, nil)
	if err != nil {
		t.Fatalf("Diff failed: %v", err)
	}

	up, err := pg.RenderUp(cl, nil)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}

	wantUp := []string{
		`CREATE TABLE "users" (` + "\n" +
			`    "id" BIGINT GENERATED BY DEFAULT AS IDENTITY NOT NULL,` + "\n" +
			`    "email" VARCHAR(255) NOT NULL CONSTRAINT "uq_users_email" UNIQUE,` + "\n" +
			`    "role" TEXT NOT NULL DEFAULT 'user' CONSTRAINT "chk_users_role_enum" CHECK ("role" IN ('user', 'admin', 'owner''s')),` + "\n" +
			`    "created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),` + "\n" +
			`    "age" INTEGER CONSTRAINT "chk_users_age" CHECK (age >= 0),` + "\n" +
			`    CONSTRAINT "pk_users" PRIMARY KEY ("id"),` + "\n" +
			`    CONSTRAINT "chk_users_valid" CHECK (char_length(email) > 3)` + "\n" +
			`);`,
		`CREATE TABLE "jobs" (` + "\n" +
			`    "id" BIGINT GENERATED BY DEFAULT AS IDENTITY NOT NULL,` + "\n" +
			`    "client_id" BIGINT NOT NULL,` + "\n" +
			`    "title" TEXT NOT NULL,` + "\n" +
			`    "budget" NUMERIC(12, 2),` + "\n" +
			`    CONSTRAINT "pk_jobs" PRIMARY KEY ("id"),` + "\n" +
			`    CONSTRAINT "uq_jobs_client_title" UNIQUE ("client_id", "title"),` + "\n" +
			`    CONSTRAINT "fk_jobs_client_id" FOREIGN KEY ("client_id") REFERENCES "users" ("id") ON DELETE CASCADE ON UPDATE NO ACTION` + "\n" +
			`);`,
		`CREATE INDEX "idx_jobs_client_id" ON "jobs" ("client_id");`,
		`CREATE UNIQUE INDEX "uidx_jobs_title" ON "jobs" ("title");`,
	}

	if !slices.Equal(up, wantUp) {
		t.Fatalf("RenderUp mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n---\n"), strings.Join(wantUp, "\n---\n"))
	}

	down, err := pg.RenderDown(cl, nil)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}

	wantDown := []string{
		`DROP INDEX "uidx_jobs_title";`,
		`DROP INDEX "idx_jobs_client_id";`,
		`DROP TABLE "jobs";`,
		`DROP TABLE "users";`,
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("RenderDown mismatch:\ngot:  %q\nwant: %q", down, wantDown)
	}
}

func TestRenameTableAndColumnConstraintPropagation(t *testing.T) {
	pg := postgres.New()

	prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		t.StringColumn("email").NotNull().Unique()
		t.EnumColumn("role", "user", "admin").NotNull()
		t.IntColumn("score").Check("score >= 0")
	}))
	next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("accounts")
		t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		t.StringColumn("contact_email").NotNull().Unique()
		t.EnumColumn("role", "user", "admin").NotNull()
		t.IntColumn("score").Check("score >= 0")
	}))

	resolver := &stubResolver{
		tableRenames: map[string]string{"users": "accounts"},
		columnRenames: map[string]map[string]string{
			"accounts": {"email": "contact_email"},
		},
	}

	cl, err := mkit.Diff(prev, next, resolver)
	if err != nil {
		t.Fatalf("Diff failed: %v", err)
	}

	up, err := pg.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}
	wantUp := []string{
		`ALTER TABLE "users" RENAME TO "accounts";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "pk_users" TO "pk_accounts";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "uq_users_email" TO "uq_accounts_email";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "chk_users_role_enum" TO "chk_accounts_role_enum";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "chk_users_score" TO "chk_accounts_score";`,
		`ALTER TABLE "accounts" RENAME COLUMN "email" TO "contact_email";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "uq_accounts_email" TO "uq_accounts_contact_email";`,
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("RenderUp mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
	}

	down, err := pg.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		`ALTER TABLE "accounts" RENAME CONSTRAINT "uq_accounts_contact_email" TO "uq_accounts_email";`,
		`ALTER TABLE "accounts" RENAME COLUMN "contact_email" TO "email";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "chk_accounts_score" TO "chk_users_score";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "chk_accounts_role_enum" TO "chk_users_role_enum";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "uq_accounts_email" TO "uq_users_email";`,
		`ALTER TABLE "accounts" RENAME CONSTRAINT "pk_accounts" TO "pk_users";`,
		`ALTER TABLE "accounts" RENAME TO "users";`,
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("RenderDown mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
	}
}

func TestAlterColumnGranularity(t *testing.T) {
	pg := postgres.New()

	t.Run("toggle NotNull only does not emit TYPE", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("bio")
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("bio").NotNull()
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if !slices.Equal(up, []string{`ALTER TABLE "users" ALTER COLUMN "bio" SET NOT NULL;`}) {
			t.Fatalf("up = %q", up)
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if !slices.Equal(down, []string{`ALTER TABLE "users" ALTER COLUMN "bio" DROP NOT NULL;`}) {
			t.Fatalf("down = %q", down)
		}
	})

	t.Run("change MaxLen only emits TYPE without USING note", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.StringColumn("code").MaxLen(16)
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.StringColumn("code").MaxLen(64)
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if !slices.Equal(up, []string{`ALTER TABLE "users" ALTER COLUMN "code" TYPE VARCHAR(64);`}) {
			t.Fatalf("up = %q", up)
		}
		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if !slices.Equal(down, []string{`ALTER TABLE "users" ALTER COLUMN "code" TYPE VARCHAR(16);`}) {
			t.Fatalf("down = %q", down)
		}
	})

	t.Run("change base ColumnType drops default and check before TYPE and includes USING note", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("metrics")
			t.StringColumn("val").Default("'0'").Check("val <> ''")
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("metrics")
			t.IntColumn("val").NotNull().Default("0").Check("val >= 0")
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "metrics" ALTER COLUMN "val" DROP DEFAULT;`,
			`ALTER TABLE "metrics" DROP CONSTRAINT "chk_metrics_val";`,
			"-- NOTE: verify USING cast if table has existing rows\n" + `ALTER TABLE "metrics" ALTER COLUMN "val" TYPE INTEGER;`,
			`ALTER TABLE "metrics" ALTER COLUMN "val" SET DEFAULT 0;`,
			`ALTER TABLE "metrics" ALTER COLUMN "val" SET NOT NULL;`,
			`ALTER TABLE "metrics" ADD CONSTRAINT "chk_metrics_val" CHECK (val >= 0);`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			`ALTER TABLE "metrics" ALTER COLUMN "val" DROP DEFAULT;`,
			`ALTER TABLE "metrics" DROP CONSTRAINT "chk_metrics_val";`,
			"-- NOTE: verify USING cast if table has existing rows\n" + `ALTER TABLE "metrics" ALTER COLUMN "val" TYPE TEXT;`,
			`ALTER TABLE "metrics" ALTER COLUMN "val" SET DEFAULT '0';`,
			`ALTER TABLE "metrics" ALTER COLUMN "val" DROP NOT NULL;`,
			`ALTER TABLE "metrics" ADD CONSTRAINT "chk_metrics_val" CHECK (val <> '');`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})

	t.Run("toggle AutoIncrement and NotNull respects identity ordering", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("events")
			t.Int64Column("seq")
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("events")
			t.Int64Column("seq").NotNull().AutoIncrement(false)
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "events" ALTER COLUMN "seq" SET NOT NULL;`,
			`ALTER TABLE "events" ALTER COLUMN "seq" ADD GENERATED BY DEFAULT AS IDENTITY;`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %q, want %q", up, wantUp)
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			`ALTER TABLE "events" ALTER COLUMN "seq" DROP IDENTITY IF EXISTS;`,
			`ALTER TABLE "events" ALTER COLUMN "seq" DROP NOT NULL;`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %q, want %q", down, wantDown)
		}
	})

	t.Run("evolve enum values and toggle unique", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("orders")
			t.EnumColumn("status", "pending", "paid").NotNull()
			t.StringColumn("ref").Unique()
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("orders")
			t.EnumColumn("status", "pending", "paid", "refunded").NotNull()
			t.StringColumn("ref")
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "orders" DROP CONSTRAINT "chk_orders_status_enum";`,
			`ALTER TABLE "orders" ADD CONSTRAINT "chk_orders_status_enum" CHECK ("status" IN ('pending', 'paid', 'refunded'));`,
			`ALTER TABLE "orders" DROP CONSTRAINT "uq_orders_ref";`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			`ALTER TABLE "orders" ADD CONSTRAINT "uq_orders_ref" UNIQUE ("ref");`,
			`ALTER TABLE "orders" DROP CONSTRAINT "chk_orders_status_enum";`,
			`ALTER TABLE "orders" ADD CONSTRAINT "chk_orders_status_enum" CHECK ("status" IN ('pending', 'paid'));`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})
}

func TestDropTableAndDropColumnRollbackWarnings(t *testing.T) {
	pg := postgres.New()

	prev := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
			t.StringColumn("legacy_code").MaxLen(32).Default("'n/a'")
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("temp_logs")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("msg").NotNull()
			t.Index("idx_temp_logs_msg", "msg")
		}),
	)
	next := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		}),
	)

	cl, err := mkit.Diff(prev, next, nil)
	if err != nil {
		t.Fatalf("Diff failed: %v", err)
	}

	up, err := pg.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}
	wantUp := []string{
		`DROP TABLE "temp_logs";`,
		`ALTER TABLE "users" DROP COLUMN "legacy_code";`,
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("up = %q, want %q", up, wantUp)
	}

	down, err := pg.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		"-- WARNING: rolling back dropped column \"users\".\"legacy_code\" restores the schema but not previously deleted data\n" +
			`ALTER TABLE "users" ADD COLUMN "legacy_code" VARCHAR(32) DEFAULT 'n/a';`,
		"-- WARNING: rolling back dropped table \"temp_logs\" restores the schema but not previously deleted data\n" +
			`CREATE TABLE "temp_logs" (` + "\n" +
			`    "id" BIGINT NOT NULL,` + "\n" +
			`    "msg" TEXT NOT NULL,` + "\n" +
			`    CONSTRAINT "pk_temp_logs" PRIMARY KEY ("id")` + "\n" +
			`);`,
		`CREATE INDEX "idx_temp_logs_msg" ON "temp_logs" ("msg");`,
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n---\n"), strings.Join(wantDown, "\n---\n"))
	}
}

func TestAllConstraintOperationsUpAndDown(t *testing.T) {
	pg := postgres.New()

	prev := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("email").NotNull()
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.Int64Column("user_id").NotNull().References("users", "id").ConstraintName("fk_items_user").OnDelete(mkit.Restrict)
			t.StringColumn("sku").NotNull()
			t.IntColumn("qty").NotNull()
			t.Unique("uq_items_sku", "sku")
			t.Check("chk_items_qty", "qty >= 0")
			t.Index("idx_items_user", "user_id")
		}),
	)

	next := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("email").NotNull()
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").NotNull()
			t.Int64Column("user_id").NotNull().References("users", "id").ConstraintName("fk_items_user").OnDelete(mkit.Cascade)
			t.StringColumn("sku").NotNull()
			t.IntColumn("qty").NotNull()
			t.PrimaryKey("id", "sku")
			t.Unique("uq_items_sku", "user_id", "sku")
			t.Check("chk_items_qty", "qty > 0")
			t.UniqueIndex("idx_items_user", "user_id", "sku")
		}),
	)

	cl, err := mkit.Diff(prev, next, nil)
	if err != nil {
		t.Fatalf("Diff failed: %v", err)
	}

	up, err := pg.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}
	wantUp := []string{
		`DROP INDEX "idx_items_user";`,
		`ALTER TABLE "items" DROP CONSTRAINT "fk_items_user";`,
		`ALTER TABLE "items" DROP CONSTRAINT "uq_items_sku";`,
		`ALTER TABLE "items" DROP CONSTRAINT "chk_items_qty";`,
		`ALTER TABLE "items" DROP CONSTRAINT "pk_items";`,
		`CREATE UNIQUE INDEX "idx_items_user" ON "items" ("user_id", "sku");`,
		`ALTER TABLE "items" ADD CONSTRAINT "fk_items_user" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON DELETE CASCADE;`,
		`ALTER TABLE "items" ADD CONSTRAINT "uq_items_sku" UNIQUE ("user_id", "sku");`,
		`ALTER TABLE "items" ADD CONSTRAINT "chk_items_qty" CHECK (qty > 0);`,
		`ALTER TABLE "items" ADD CONSTRAINT "pk_items" PRIMARY KEY ("id", "sku");`,
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
	}

	down, err := pg.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		`ALTER TABLE "items" DROP CONSTRAINT "pk_items";`,
		`ALTER TABLE "items" DROP CONSTRAINT "chk_items_qty";`,
		`ALTER TABLE "items" DROP CONSTRAINT "uq_items_sku";`,
		`ALTER TABLE "items" DROP CONSTRAINT "fk_items_user";`,
		`DROP INDEX "idx_items_user";`,
		`ALTER TABLE "items" ADD CONSTRAINT "pk_items" PRIMARY KEY ("id");`,
		`ALTER TABLE "items" ADD CONSTRAINT "chk_items_qty" CHECK (qty >= 0);`,
		`ALTER TABLE "items" ADD CONSTRAINT "uq_items_sku" UNIQUE ("sku");`,
		`ALTER TABLE "items" ADD CONSTRAINT "fk_items_user" FOREIGN KEY ("user_id") REFERENCES "users" ("id") ON DELETE RESTRICT;`,
		`CREATE INDEX "idx_items_user" ON "items" ("user_id");`,
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
	}
}

func TestValidationErrors(t *testing.T) {
	pg := postgres.New()

	if _, err := pg.RenderUp(nil, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Errorf("RenderUp(nil) err = %v, want ErrInvalidOperation", err)
	}
	if _, err := pg.RenderDown(nil, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Errorf("RenderDown(nil) err = %v, want ErrInvalidOperation", err)
	}

	badCL := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{{
			Type:  mkit.OpCreateTable,
			Table: "bad",
			TableDef: &mkit.Table{
				Name: "bad",
				Columns: []*mkit.Column{{
					Name:          "id",
					Type:          mkit.TypeInt64,
					AutoIncrement: true,
					Default:       "1",
				}},
			},
		}},
	}
	if _, err := pg.RenderUp(badCL, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Errorf("AutoIncrement+Default RenderUp err = %v, want ErrInvalidOperation", err)
	}
}

func TestGeneratedColumns_CreateAndAlterTransitions(t *testing.T) {
	pg := postgres.New()

	t.Run("CREATE TABLE with stored, virtual, and identity columns", func(t *testing.T) {
		next, err := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("order_items")
			t.Int64Column("id").PrimaryKey().AutoIncrement(true)
			t.IntColumn("seq").AutoIncrement(false)
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()
			t.StringColumn("tier").GeneratedVirtual("CASE WHEN qty >= 10 THEN 'bulk' ELSE 'standard' END")
		}))
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		cl, err := mkit.Diff(nil, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, nil)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantCreate := strings.Join([]string{
			`CREATE TABLE "order_items" (`,
			`    "id" BIGINT GENERATED ALWAYS AS IDENTITY NOT NULL,`,
			`    "seq" INTEGER GENERATED BY DEFAULT AS IDENTITY,`,
			`    "price" NUMERIC(10, 2) NOT NULL,`,
			`    "qty" INTEGER NOT NULL,`,
			`    "total" NUMERIC(12, 2) GENERATED ALWAYS AS (price * qty) STORED NOT NULL,`,
			`    "tier" TEXT GENERATED ALWAYS AS (CASE WHEN qty >= 10 THEN 'bulk' ELSE 'standard' END) VIRTUAL,`,
			`    CONSTRAINT "pk_order_items" PRIMARY KEY ("id")`,
			`);`,
		}, "\n")
		if !slices.Equal(up, []string{wantCreate}) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), wantCreate)
		}
	})

	t.Run("PG 17+ SET EXPRESSION AS and symmetric RenderDown", func(t *testing.T) {
		prev, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()
		}))
		next, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty * 1.1").NotNull()
		}))
		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "items" ALTER COLUMN "total" SET EXPRESSION AS (price * qty * 1.1);`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %v, want %v", up, wantUp)
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			`ALTER TABLE "items" ALTER COLUMN "total" SET EXPRESSION AS (price * qty);`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %v, want %v", down, wantDown)
		}
	})

	t.Run("DROP EXPRESSION upward and warned recreate with index preservation on RenderDown", func(t *testing.T) {
		prev, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("first_name").NotNull()
			t.StringColumn("last_name").NotNull()
			t.StringColumn("full_name").GeneratedStored("first_name || ' ' || last_name").NotNull().Index()
			t.Unique("uq_users_full_name", "full_name")
		}))
		next, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("first_name").NotNull()
			t.StringColumn("last_name").NotNull()
			t.StringColumn("full_name").NotNull().Index()
			t.Unique("uq_users_full_name", "full_name")
		}))
		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "users" ALTER COLUMN "full_name" DROP EXPRESSION;`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %v, want %v", up, wantUp)
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			"-- WARNING: PostgreSQL cannot convert a column to a generated column in place for \"users\".\"full_name\"; recreating column (existing values will be recomputed)\n" +
				`DROP INDEX "idx_users_full_name";`,
			`ALTER TABLE "users" DROP CONSTRAINT "uq_users_full_name";`,
			`ALTER TABLE "users" DROP COLUMN "full_name";`,
			`ALTER TABLE "users" ADD COLUMN "full_name" TEXT GENERATED ALWAYS AS (first_name || ' ' || last_name) STORED NOT NULL;`,
			`ALTER TABLE "users" ADD CONSTRAINT "uq_users_full_name" UNIQUE ("full_name");`,
			`CREATE INDEX "idx_users_full_name" ON "users" ("full_name");`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})

	t.Run("AutoIncrement(false) to AutoIncrement(true) switches SET GENERATED ALWAYS in place", func(t *testing.T) {
		prev, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		}))
		next, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(true)
		}))
		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{`ALTER TABLE "users" ALTER COLUMN "id" SET GENERATED ALWAYS;`}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %v, want %v", up, wantUp)
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{`ALTER TABLE "users" ALTER COLUMN "id" SET GENERATED BY DEFAULT;`}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %v, want %v", down, wantDown)
		}
	})

	t.Run("STORED to VIRTUAL recreates column with storage-switch warning", func(t *testing.T) {
		prev, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.IntColumn("a").NotNull()
			t.IntColumn("b").GeneratedStored("a * 2").NotNull()
		}))
		next, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.IntColumn("a").NotNull()
			t.IntColumn("b").GeneratedVirtual("a * 2").NotNull()
		}))
		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if len(up) != 2 || !strings.Contains(up[0], "STORED and VIRTUAL") || !strings.Contains(up[1], "GENERATED ALWAYS AS (a * 2) VIRTUAL NOT NULL") {
			t.Fatalf("unexpected up statements:\n%s", strings.Join(up, "\n"))
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if len(down) != 2 || !strings.Contains(down[1], "GENERATED ALWAYS AS (a * 2) STORED NOT NULL") {
			t.Fatalf("unexpected down statements:\n%s", strings.Join(down, "\n"))
		}
	})

	t.Run("GeneratedStored to AutoIncrement(true) runs DROP EXPRESSION + ADD IDENTITY in place", func(t *testing.T) {
		prev, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("events")
			t.Int64Column("id").PrimaryKey()
			t.Int64Column("seq").GeneratedStored("id * 10")
		}))
		next, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("events")
			t.Int64Column("id").PrimaryKey()
			t.Int64Column("seq").AutoIncrement(true)
		}))
		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "events" ALTER COLUMN "seq" DROP EXPRESSION;`,
			`ALTER TABLE "events" ALTER COLUMN "seq" SET NOT NULL;`,
			`ALTER TABLE "events" ALTER COLUMN "seq" ADD GENERATED ALWAYS AS IDENTITY;`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if len(down) != 2 || !strings.Contains(down[0], `DROP COLUMN "seq"`) || !strings.Contains(down[1], `GENERATED ALWAYS AS (id * 10) STORED`) {
			t.Fatalf("unexpected down:\n%s", strings.Join(down, "\n"))
		}
	})

	t.Run("DROP COLUMN rollback restores generated column definition", func(t *testing.T) {
		prev, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.IntColumn("a").NotNull()
			t.IntColumn("doubled").GeneratedStored("a * 2").NotNull()
		}))
		next, _ := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.IntColumn("a").NotNull()
		}))
		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		down, err := pg.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if len(down) != 1 || !strings.Contains(down[0], `ADD COLUMN "doubled" INTEGER GENERATED ALWAYS AS (a * 2) STORED NOT NULL;`) {
			t.Fatalf("unexpected down:\n%s", strings.Join(down, "\n"))
		}
	})
}

func TestRender_AdvancedIndexes(t *testing.T) {
	pg := postgres.New()

	t.Run("partial, covering, ordered, opclass, method, expression, and NULLS NOT DISTINCT", func(t *testing.T) {
		schema, err := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("posts")
			t.Int64Column("id").PrimaryKey()
			t.Int64Column("user_id").NotNull()
			t.StringColumn("email")
			t.StringColumn("title").NotNull()
			t.JSONColumn("metadata")
			t.CustomColumn("geo", "point")
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DateTimeColumn("created_at").NotNull()
			t.DateTimeColumn("deleted_at")

			t.Index("idx_posts_feed").
				Col("user_id").
				Col("created_at").Desc().NullsLast().
				Include("title").
				Where("deleted_at IS NULL")

			t.UniqueIndex("uidx_posts_active_email", "user_id", "email").
				Include("title").
				NullsNotDistinct().
				Where("deleted_at IS NULL")

			t.Index("idx_posts_meta", "metadata").
				Method(mkit.IndexGIN).
				OpClass("jsonb_path_ops")

			t.Index("idx_posts_geo", "geo").
				Method(mkit.IndexGiST).
				Include("title")

			t.Index("idx_posts_hash_email", "email").
				Method(mkit.IndexHash)

			t.Index("idx_posts_brin_created", "created_at").
				Method(mkit.IndexBRIN)

			t.Index("idx_posts_spgist_geo", "geo").
				Method(mkit.IndexSPGiST).
				Include("title")

			t.Index("idx_posts_explicit_btree", "title").
				Method(mkit.IndexBTree).
				Asc().NullsFirst()

			t.UniqueIndex("uidx_posts_lower_email").
				Col("user_id").
				Expr("lower(email)").OpClass("varchar_pattern_ops")

			t.Index("idx_posts_total").
				Expr("price * qty").Desc()
		}))
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}

		cl, err := mkit.Diff(nil, schema, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, nil)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}

		wantStmts := []string{
			`CREATE INDEX "idx_posts_brin_created" ON "posts" USING brin ("created_at");`,
			`CREATE INDEX "idx_posts_explicit_btree" ON "posts" USING btree ("title" ASC NULLS FIRST);`,
			`CREATE INDEX "idx_posts_feed" ON "posts" ("user_id", "created_at" DESC NULLS LAST) INCLUDE ("title") WHERE deleted_at IS NULL;`,
			`CREATE INDEX "idx_posts_geo" ON "posts" USING gist ("geo") INCLUDE ("title");`,
			`CREATE INDEX "idx_posts_hash_email" ON "posts" USING hash ("email");`,
			`CREATE INDEX "idx_posts_meta" ON "posts" USING gin ("metadata" jsonb_path_ops);`,
			`CREATE INDEX "idx_posts_spgist_geo" ON "posts" USING spgist ("geo") INCLUDE ("title");`,
			`CREATE INDEX "idx_posts_total" ON "posts" ((price * qty) DESC);`,
			`CREATE UNIQUE INDEX "uidx_posts_active_email" ON "posts" ("user_id", "email") INCLUDE ("title") NULLS NOT DISTINCT WHERE deleted_at IS NULL;`,
			`CREATE UNIQUE INDEX "uidx_posts_lower_email" ON "posts" ("user_id", (lower(email)) varchar_pattern_ops);`,
		}

		// up[0] is CREATE TABLE "posts"; up[1:] are sorted CREATE INDEX statements.
		gotIdx := up[1:]
		if !slices.Equal(gotIdx, wantStmts) {
			t.Fatalf("index DDL mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(gotIdx, "\n"), strings.Join(wantStmts, "\n"))
		}

		// RenderDown of dropping an advanced index must restore the exact CREATE INDEX statement.
		dropCL := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{
				{Type: mkit.OpDropIndex, Table: "posts", Name: "idx_posts_feed"},
			},
		}
		down, err := pg.RenderDown(dropCL, schema)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			`CREATE INDEX "idx_posts_feed" ON "posts" ("user_id", "created_at" DESC NULLS LAST) INCLUDE ("title") WHERE deleted_at IS NULL;`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %v, want %v", down, wantDown)
		}
	})

	t.Run("PostgreSQL capability rejections", func(t *testing.T) {
		base, err := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("docs")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("title")
			t.JSONColumn("meta")
		}))
		if err != nil {
			t.Fatalf("Collect base: %v", err)
		}

		cases := []struct {
			name    string
			ix      *mkit.Index
			wantMsg string
		}{
			{
				name: "unique GIN index",
				ix: &mkit.Index{
					Name:    "uidx_docs_meta",
					Columns: []string{"meta"},
					Unique:  true,
					Method:  mkit.IndexGIN,
				},
				wantMsg: "only supports UNIQUE indexes with the btree access method",
			},
			{
				name: "DESC on GIN index",
				ix: &mkit.Index{
					Name:   "idx_docs_meta_desc",
					Keys:   []mkit.IndexKey{{Column: "meta", Order: mkit.SortDesc}},
					Method: mkit.IndexGIN,
				},
				wantMsg: "only supports ASC/DESC and NULLS ordering with the btree access method",
			},
			{
				name: "NULLS LAST on Hash index",
				ix: &mkit.Index{
					Name:   "idx_docs_title_nulls",
					Keys:   []mkit.IndexKey{{Column: "title", Nulls: mkit.NullsLast}},
					Method: mkit.IndexHash,
				},
				wantMsg: "only supports ASC/DESC and NULLS ordering with the btree access method",
			},
			{
				name: "INCLUDE on GIN index",
				ix: &mkit.Index{
					Name:    "idx_docs_meta_inc",
					Columns: []string{"meta"},
					Method:  mkit.IndexGIN,
					Include: []string{"title"},
				},
				wantMsg: `access method "gin" does not support INCLUDE columns`,
			},
			{
				name: "INCLUDE on Hash index",
				ix: &mkit.Index{
					Name:    "idx_docs_hash_inc",
					Columns: []string{"meta"},
					Method:  mkit.IndexHash,
					Include: []string{"title"},
				},
				wantMsg: `access method "hash" does not support INCLUDE columns`,
			},
			{
				name: "INCLUDE on BRIN index",
				ix: &mkit.Index{
					Name:    "idx_docs_brin_inc",
					Columns: []string{"meta"},
					Method:  mkit.IndexBRIN,
					Include: []string{"title"},
				},
				wantMsg: `access method "brin" does not support INCLUDE columns`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cl := &mkit.Changelog{
					Version: mkit.ChangelogVersion,
					Operations: []mkit.Operation{{
						Type:  mkit.OpCreateIndex,
						Table: "docs",
						Index: tc.ix,
					}},
				}
				_, err := pg.RenderUp(cl, base)
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantMsg)
				}
				if !errors.Is(err, mkit.ErrInvalidOperation) {
					t.Errorf("error %v does not wrap ErrInvalidOperation", err)
				}
				if !strings.Contains(err.Error(), tc.wantMsg) {
					t.Errorf("error = %q, want substring %q", err.Error(), tc.wantMsg)
				}
			})
		}
	})

	t.Run("recreating generated column preserves dependent Keys and Include indexes", func(t *testing.T) {
		prev, err := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).NotNull()

			t.Index("idx_items_total_desc").
				Col("total").Desc().NullsLast().
				Where("qty > 0")
			t.Index("idx_items_price_inc_total", "price").
				Include("total")
		}))
		if err != nil {
			t.Fatalf("Collect prev: %v", err)
		}

		next, err := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()

			t.Index("idx_items_total_desc").
				Col("total").Desc().NullsLast().
				Where("qty > 0")
			t.Index("idx_items_price_inc_total", "price").
				Include("total")
		}))
		if err != nil {
			t.Fatalf("Collect next: %v", err)
		}

		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}

		up, err := pg.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}

		wantUp := []string{
			"-- WARNING: PostgreSQL cannot convert a column to a generated column in place for \"items\".\"total\"; recreating column (existing values will be recomputed)\n" +
				`DROP INDEX "idx_items_price_inc_total";`,
			`DROP INDEX "idx_items_total_desc";`,
			`ALTER TABLE "items" DROP COLUMN "total";`,
			`ALTER TABLE "items" ADD COLUMN "total" NUMERIC(12, 2) GENERATED ALWAYS AS (price * qty) STORED NOT NULL;`,
			`CREATE INDEX "idx_items_price_inc_total" ON "items" ("price") INCLUDE ("total");`,
			`CREATE INDEX "idx_items_total_desc" ON "items" ("total" DESC NULLS LAST) WHERE qty > 0;`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}
	})
}

func TestRender_RawSQL(t *testing.T) {
	pg := postgres.New()
	base, err := mkit.Collect(migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("first_name").NotNull()
		t.StringColumn("last_name").NotNull()
	}))
	if err != nil {
		t.Fatalf("Collect base: %v", err)
	}

	t.Run("standalone RLS with postgres and postgresql dialect aliases", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{
				{
					Type:    mkit.OpRawSQL,
					Dialect: "postgres",
					Up: []string{
						`ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;`,
						`CREATE POLICY "users_tenant" ON "users" USING (true);`,
					},
					Down: []string{
						`DROP POLICY IF EXISTS "users_tenant" ON "users";`,
						`ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;`,
					},
				},
				{
					Type:    mkit.OpRawSQL,
					Dialect: "PostgreSQL",
					Up:      []string{`CREATE EXTENSION IF NOT EXISTS "pgcrypto";`},
					Down:    []string{`DROP EXTENSION IF EXISTS "pgcrypto";`},
				},
			},
		}

		up, err := pg.RenderUp(cl, base)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;`,
			`CREATE POLICY "users_tenant" ON "users" USING (true);`,
			`CREATE EXTENSION IF NOT EXISTS "pgcrypto";`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := pg.RenderDown(cl, base)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		// Operations execute in reverse order; each op's down list runs in its declared order.
		wantDown := []string{
			`DROP EXTENSION IF EXISTS "pgcrypto";`,
			`DROP POLICY IF EXISTS "users_tenant" ON "users";`,
			`ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})

	t.Run("inline backfill with explicit down: [] no-op", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{
				{
					Type:   mkit.OpAddColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "display_name", Type: mkit.TypeString},
				},
				{
					Type: mkit.OpRawSQL,
					Up:   []string{`UPDATE "users" SET "display_name" = "first_name" || ' ' || "last_name";`},
					Down: []string{},
				},
				{
					Type:   mkit.OpAlterColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "display_name", Type: mkit.TypeString, NotNull: true},
				},
			},
		}

		up, err := pg.RenderUp(cl, base)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			`ALTER TABLE "users" ADD COLUMN "display_name" TEXT;`,
			`UPDATE "users" SET "display_name" = "first_name" || ' ' || "last_name";`,
			`ALTER TABLE "users" ALTER COLUMN "display_name" SET NOT NULL;`,
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := pg.RenderDown(cl, base)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			`ALTER TABLE "users" ALTER COLUMN "display_name" DROP NOT NULL;`,
			`ALTER TABLE "users" DROP COLUMN "display_name";`,
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})

	t.Run("omitted down returns ErrIrreversibleMigration", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type: mkit.OpRawSQL,
				Up:   []string{`DELETE FROM "users" WHERE "id" = 0;`},
			}},
		}
		if _, err := pg.RenderUp(cl, base); err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if _, err := pg.RenderDown(cl, base); !errors.Is(err, mkit.ErrIrreversibleMigration) {
			t.Fatalf("RenderDown = %v, want ErrIrreversibleMigration", err)
		}
	})

	t.Run("dialect guard rejects non-postgres dialect", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:    mkit.OpRawSQL,
				Dialect: "sqlite",
				Up:      []string{`PRAGMA foreign_keys = ON;`},
				Down:    []string{},
			}},
		}
		if _, err := pg.RenderUp(cl, base); !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), `targets dialect "sqlite"`) {
			t.Fatalf("RenderUp(sqlite) = %v, want ErrInvalidOperation mentioning sqlite", err)
		}
		if _, err := pg.RenderDown(cl, base); !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), `targets dialect "sqlite"`) {
			t.Fatalf("RenderDown(sqlite) = %v, want ErrInvalidOperation mentioning sqlite", err)
		}
	})
}
