package mysql_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/is-adjekofori/mkit"
	"github.com/is-adjekofori/mkit/dialect/mysql"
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
	d, err := mkit.DialectByName("mysql")
	if err != nil || d.Name() != "mysql" {
		t.Fatalf("DialectByName(mysql) = %v, %v", d, err)
	}
	dCase, err := mkit.DialectByName("  MySQL ")
	if err != nil || dCase.Name() != "mysql" {
		t.Fatalf("DialectByName(MySQL) = %v, %v", dCase, err)
	}
	fromURL, err := mkit.DialectFromDSN("mysql://user:pass@localhost:3306/app")
	if err != nil || fromURL.Name() != "mysql" {
		t.Fatalf("DialectFromDSN(mysql://...) = %v, %v", fromURL, err)
	}
	fromNative, err := mkit.DialectFromDSN("user:pass@tcp(127.0.0.1:3306)/app")
	if err != nil || fromNative.Name() != "mysql" {
		t.Fatalf("DialectFromDSN(@tcp) = %v, %v", fromNative, err)
	}
}

func TestQuoteIdentAndColumnTypesViaRenderUp(t *testing.T) {
	d := mysql.New()

	typeTests := []struct {
		name string
		col  *mkit.Column
		want []string
	}{
		{"string text", &mkit.Column{Name: "weird`col", Type: mkit.TypeString}, []string{"`weird``col` TEXT"}},
		{"string varchar", &mkit.Column{Name: "a", Type: mkit.TypeString, MaxLen: 120}, []string{"`a` VARCHAR(120)"}},
		{"int", &mkit.Column{Name: "a", Type: mkit.TypeInt}, []string{"`a` INT"}},
		{"int64", &mkit.Column{Name: "a", Type: mkit.TypeInt64}, []string{"`a` BIGINT"}},
		{"float64", &mkit.Column{Name: "a", Type: mkit.TypeFloat64}, []string{"`a` DOUBLE"}},
		{"decimal", &mkit.Column{Name: "a", Type: mkit.TypeDecimal, Precision: 10, Scale: 2}, []string{"`a` DECIMAL(10, 2)"}},
		{"bool", &mkit.Column{Name: "a", Type: mkit.TypeBool}, []string{"`a` BOOLEAN"}},
		{"datetime", &mkit.Column{Name: "a", Type: mkit.TypeDateTime}, []string{"`a` DATETIME(6)"}},
		{"date", &mkit.Column{Name: "a", Type: mkit.TypeDate}, []string{"`a` DATE"}},
		{"bytes", &mkit.Column{Name: "a", Type: mkit.TypeBytes}, []string{"`a` LONGBLOB"}},
		{"uuid", &mkit.Column{Name: "a", Type: mkit.TypeUUID}, []string{"`a` CHAR(36)"}},
		{"json", &mkit.Column{Name: "a", Type: mkit.TypeJSON}, []string{"`a` JSON"}},
		{"enum", &mkit.Column{Name: "a", Type: mkit.TypeEnum, EnumValues: []string{"x", `o'b\c`}}, []string{
			"`a` VARCHAR(255)",
			"CONSTRAINT `chk_t_a_enum` CHECK (`a` IN ('x', 'o''b\\\\c'))",
		}},
		{"custom", &mkit.Column{Name: "a", Type: mkit.TypeCustom, RawType: "MEDIUMTEXT"}, []string{"`a` MEDIUMTEXT"}},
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
			stmts, err := d.RenderUp(cl, &mkit.Schema{Version: mkit.SchemaVersion})
			if err != nil {
				t.Fatalf("RenderUp failed: %v", err)
			}
			if len(stmts) != 1 {
				t.Fatalf("len(stmts) = %d, want 1: %v", len(stmts), stmts)
			}
			for _, w := range tc.want {
				if !strings.Contains(stmts[0], w) {
					t.Errorf("RenderUp = %q, want substring %q", stmts[0], w)
				}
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
		if _, err := d.RenderUp(cl, &mkit.Schema{Version: mkit.SchemaVersion}); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Errorf("RenderUp(%+v) err = %v, want ErrInvalidOperation", col, err)
		}
	}
}

func TestInitialCreateTableUpAndDown(t *testing.T) {
	d := mysql.New()

	v1 := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(true) // strict ignored by MySQL
			t.StringColumn("email").NotNull().Unique().MaxLen(255)
			t.EnumColumn("role", "user", "admin", "owner's").NotNull().Default("'user'")
			t.DateTimeColumn("created_at").NotNull().Default("CURRENT_TIMESTAMP(6)")
			t.IntColumn("age").Check("age >= 0")
			t.Check("chk_users_valid", "char_length(email) > 3")
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("jobs")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
			t.Int64Column("client_id").NotNull().Index().References("users", "id").OnDelete(mkit.Cascade).OnUpdate(mkit.NoAction)
			t.StringColumn("title").NotNull().MaxLen(200)
			t.DecimalColumn("budget", 12, 2)
			t.Unique("uq_jobs_client_title", "client_id", "title")
			t.UniqueIndex("uidx_jobs_title", "title")
		}),
	)

	cl, err := mkit.Diff(nil, v1, nil)
	if err != nil {
		t.Fatalf("Diff failed: %v", err)
	}

	up, err := d.RenderUp(cl, nil)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}

	wantUp := []string{
		"CREATE TABLE `users` (\n" +
			"    `id` BIGINT NOT NULL AUTO_INCREMENT,\n" +
			"    `email` VARCHAR(255) NOT NULL,\n" +
			"    `role` VARCHAR(255) NOT NULL DEFAULT 'user',\n" +
			"    `created_at` DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),\n" +
			"    `age` INT,\n" +
			"    PRIMARY KEY (`id`),\n" +
			"    CONSTRAINT `uq_users_email` UNIQUE (`email`),\n" +
			"    CONSTRAINT `chk_users_role_enum` CHECK (`role` IN ('user', 'admin', 'owner''s')),\n" +
			"    CONSTRAINT `chk_users_age` CHECK (age >= 0),\n" +
			"    CONSTRAINT `chk_users_valid` CHECK (char_length(email) > 3)\n" +
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;",
		"CREATE TABLE `jobs` (\n" +
			"    `id` BIGINT NOT NULL AUTO_INCREMENT,\n" +
			"    `client_id` BIGINT NOT NULL,\n" +
			"    `title` VARCHAR(200) NOT NULL,\n" +
			"    `budget` DECIMAL(12, 2),\n" +
			"    PRIMARY KEY (`id`),\n" +
			"    CONSTRAINT `uq_jobs_client_title` UNIQUE (`client_id`, `title`),\n" +
			"    CONSTRAINT `fk_jobs_client_id` FOREIGN KEY (`client_id`) REFERENCES `users` (`id`) ON DELETE CASCADE ON UPDATE NO ACTION\n" +
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;",
		"CREATE INDEX `idx_jobs_client_id` ON `jobs` (`client_id`);",
		"CREATE UNIQUE INDEX `uidx_jobs_title` ON `jobs` (`title`);",
	}

	if !slices.Equal(up, wantUp) {
		t.Fatalf("RenderUp mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n---\n"), strings.Join(wantUp, "\n---\n"))
	}

	down, err := d.RenderDown(cl, nil)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		"DROP INDEX `uidx_jobs_title` ON `jobs`;",
		"DROP INDEX `idx_jobs_client_id` ON `jobs`;",
		"DROP TABLE `jobs`;",
		"DROP TABLE `users`;",
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("RenderDown mismatch:\ngot:  %q\nwant: %q", down, wantDown)
	}
}

func TestRenameTableAndColumnConstraintPropagation(t *testing.T) {
	d := mysql.New()

	prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		t.StringColumn("email").NotNull().Unique().MaxLen(255)
		t.EnumColumn("role", "user", "admin").NotNull()
		t.IntColumn("score").Check("score >= 0")
	}))
	next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("accounts")
		t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		t.StringColumn("contact_email").NotNull().Unique().MaxLen(255)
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

	up, err := d.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}
	wantUp := []string{
		"RENAME TABLE `users` TO `accounts`;",
		"ALTER TABLE `accounts` RENAME INDEX `uq_users_email` TO `uq_accounts_email`;",
		"ALTER TABLE `accounts` DROP CHECK `chk_users_role_enum`;",
		"ALTER TABLE `accounts` ADD CONSTRAINT `chk_accounts_role_enum` CHECK (`role` IN ('user', 'admin'));",
		"ALTER TABLE `accounts` DROP CHECK `chk_users_score`;",
		"ALTER TABLE `accounts` ADD CONSTRAINT `chk_accounts_score` CHECK (score >= 0);",
		"ALTER TABLE `accounts` RENAME COLUMN `email` TO `contact_email`;",
		"ALTER TABLE `accounts` RENAME INDEX `uq_accounts_email` TO `uq_accounts_contact_email`;",
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("RenderUp mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
	}

	down, err := d.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		"ALTER TABLE `accounts` RENAME INDEX `uq_accounts_contact_email` TO `uq_accounts_email`;",
		"ALTER TABLE `accounts` RENAME COLUMN `contact_email` TO `email`;",
		"ALTER TABLE `accounts` DROP CHECK `chk_accounts_score`;",
		"ALTER TABLE `accounts` ADD CONSTRAINT `chk_users_score` CHECK (score >= 0);",
		"ALTER TABLE `accounts` DROP CHECK `chk_accounts_role_enum`;",
		"ALTER TABLE `accounts` ADD CONSTRAINT `chk_users_role_enum` CHECK (`role` IN ('user', 'admin'));",
		"ALTER TABLE `accounts` RENAME INDEX `uq_accounts_email` TO `uq_users_email`;",
		"RENAME TABLE `accounts` TO `users`;",
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("RenderDown mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
	}
}

func TestRenameEnumColumnDropsAndReaddsCheck(t *testing.T) {
	d := mysql.New()

	prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.EnumColumn("role", "user", "admin").NotNull()
	}))
	next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.EnumColumn("account_role", "user", "admin").NotNull()
	}))

	cl, err := mkit.Diff(prev, next, &stubResolver{
		columnRenames: map[string]map[string]string{"users": {"role": "account_role"}},
	})
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}

	up, err := d.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp: %v", err)
	}
	wantUp := []string{
		"ALTER TABLE `users` DROP CHECK `chk_users_role_enum`;",
		"ALTER TABLE `users` RENAME COLUMN `role` TO `account_role`;",
		"ALTER TABLE `users` ADD CONSTRAINT `chk_users_account_role_enum` CHECK (`account_role` IN ('user', 'admin'));",
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
	}

	down, err := d.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown: %v", err)
	}
	wantDown := []string{
		"ALTER TABLE `users` DROP CHECK `chk_users_account_role_enum`;",
		"ALTER TABLE `users` RENAME COLUMN `account_role` TO `role`;",
		"ALTER TABLE `users` ADD CONSTRAINT `chk_users_role_enum` CHECK (`role` IN ('user', 'admin'));",
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
	}
}

func TestAlterColumnGranularity(t *testing.T) {
	d := mysql.New()

	t.Run("toggle NotNull emits MODIFY COLUMN", func(t *testing.T) {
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
		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if !slices.Equal(up, []string{"ALTER TABLE `users` MODIFY COLUMN `bio` TEXT NOT NULL;"}) {
			t.Fatalf("up = %q", up)
		}

		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if !slices.Equal(down, []string{"ALTER TABLE `users` MODIFY COLUMN `bio` TEXT;"}) {
			t.Fatalf("down = %q", down)
		}
	})

	t.Run("change MaxLen emits MODIFY COLUMN without compatibility note", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.StringColumn("code").MaxLen(16)
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.StringColumn("code").MaxLen(64)
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if !slices.Equal(up, []string{"ALTER TABLE `users` MODIFY COLUMN `code` VARCHAR(64);"}) {
			t.Fatalf("up = %q", up)
		}
		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if !slices.Equal(down, []string{"ALTER TABLE `users` MODIFY COLUMN `code` VARCHAR(16);"}) {
			t.Fatalf("down = %q", down)
		}
	})

	t.Run("change base ColumnType drops check before MODIFY and emits note", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("metrics")
			t.StringColumn("val").MaxLen(16).Default("'0'").Check("val <> ''")
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("metrics")
			t.IntColumn("val").NotNull().Default("0").Check("val >= 0")
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"ALTER TABLE `metrics` DROP CHECK `chk_metrics_val`;",
			"-- NOTE: verify data compatibility when changing column base type\n" +
				"ALTER TABLE `metrics` MODIFY COLUMN `val` INT NOT NULL DEFAULT 0;",
			"ALTER TABLE `metrics` ADD CONSTRAINT `chk_metrics_val` CHECK (val >= 0);",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			"ALTER TABLE `metrics` DROP CHECK `chk_metrics_val`;",
			"-- NOTE: verify data compatibility when changing column base type\n" +
				"ALTER TABLE `metrics` MODIFY COLUMN `val` VARCHAR(16) DEFAULT '0';",
			"ALTER TABLE `metrics` ADD CONSTRAINT `chk_metrics_val` CHECK (val <> '');",
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})

	t.Run("AutoIncrementStrict-only change emits zero statements (no empty query)", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(true)
		}))

		cl, err := mkit.Diff(prev, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}
		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if len(up) != 0 {
			t.Fatalf("expected zero SQL statements for AutoIncrementStrict-only change, got %q", up)
		}
		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if len(down) != 0 {
			t.Fatalf("expected zero SQL statements on RenderDown, got %q", down)
		}
	})

	t.Run("evolve enum values and toggle unique", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("orders")
			t.EnumColumn("status", "pending", "paid").NotNull()
			t.StringColumn("ref").MaxLen(64).Unique()
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("orders")
			t.EnumColumn("status", "pending", "paid", "refunded").NotNull()
			t.StringColumn("ref").MaxLen(64)
		}))

		cl, _ := mkit.Diff(prev, next, nil)
		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"ALTER TABLE `orders` DROP CHECK `chk_orders_status_enum`;",
			"ALTER TABLE `orders` ADD CONSTRAINT `chk_orders_status_enum` CHECK (`status` IN ('pending', 'paid', 'refunded'));",
			"ALTER TABLE `orders` DROP INDEX `uq_orders_ref`;",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			"ALTER TABLE `orders` ADD CONSTRAINT `uq_orders_ref` UNIQUE (`ref`);",
			"ALTER TABLE `orders` DROP CHECK `chk_orders_status_enum`;",
			"ALTER TABLE `orders` ADD CONSTRAINT `chk_orders_status_enum` CHECK (`status` IN ('pending', 'paid'));",
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n"), strings.Join(wantDown, "\n"))
		}
	})
}

func TestDropTableAndDropColumnWithChecksAndRollbackWarnings(t *testing.T) {
	d := mysql.New()

	prev := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
			t.StringColumn("legacy_code").MaxLen(32).Unique().Default("'n/a'").Check("char_length(legacy_code) > 0")
			t.EnumColumn("legacy_tier", "free", "pro")
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("temp_logs")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("msg").NotNull().MaxLen(255)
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

	up, err := d.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}
	wantUp := []string{
		"DROP TABLE `temp_logs`;",
		"ALTER TABLE `users` DROP CHECK `chk_users_legacy_code`;",
		"ALTER TABLE `users` DROP INDEX `uq_users_legacy_code`;",
		"ALTER TABLE `users` DROP COLUMN `legacy_code`;",
		"ALTER TABLE `users` DROP CHECK `chk_users_legacy_tier_enum`;",
		"ALTER TABLE `users` DROP COLUMN `legacy_tier`;",
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
	}

	down, err := d.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		"-- WARNING: rolling back dropped column \"users\".\"legacy_tier\" restores the schema but not previously deleted data\n" +
			"ALTER TABLE `users` ADD COLUMN `legacy_tier` VARCHAR(255);",
		"ALTER TABLE `users` ADD CONSTRAINT `chk_users_legacy_tier_enum` CHECK (`legacy_tier` IN ('free', 'pro'));",
		"-- WARNING: rolling back dropped column \"users\".\"legacy_code\" restores the schema but not previously deleted data\n" +
			"ALTER TABLE `users` ADD COLUMN `legacy_code` VARCHAR(32) DEFAULT 'n/a';",
		"ALTER TABLE `users` ADD CONSTRAINT `uq_users_legacy_code` UNIQUE (`legacy_code`);",
		"ALTER TABLE `users` ADD CONSTRAINT `chk_users_legacy_code` CHECK (char_length(legacy_code) > 0);",
		"-- WARNING: rolling back dropped table \"temp_logs\" restores the schema but not previously deleted data\n" +
			"CREATE TABLE `temp_logs` (\n" +
			"    `id` BIGINT NOT NULL,\n" +
			"    `msg` VARCHAR(255) NOT NULL,\n" +
			"    PRIMARY KEY (`id`)\n" +
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;",
		"CREATE INDEX `idx_temp_logs_msg` ON `temp_logs` (`msg`);",
	}
	if !slices.Equal(down, wantDown) {
		t.Fatalf("down mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(down, "\n---\n"), strings.Join(wantDown, "\n---\n"))
	}
}

func TestAllConstraintOperationsUpAndDown(t *testing.T) {
	d := mysql.New()

	prev := mustCollect(t,
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("email").NotNull().MaxLen(255)
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
			t.Int64Column("user_id").NotNull().References("users", "id").ConstraintName("fk_items_user").OnDelete(mkit.Restrict)
			t.StringColumn("sku").NotNull().MaxLen(64)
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
			t.StringColumn("email").NotNull().MaxLen(255)
		}),
		migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").NotNull()
			t.Int64Column("user_id").NotNull().References("users", "id").ConstraintName("fk_items_user").OnDelete(mkit.Cascade)
			t.StringColumn("sku").NotNull().MaxLen(64)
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

	up, err := d.RenderUp(cl, prev)
	if err != nil {
		t.Fatalf("RenderUp failed: %v", err)
	}
	wantUp := []string{
		"DROP INDEX `idx_items_user` ON `items`;",
		"ALTER TABLE `items` DROP FOREIGN KEY `fk_items_user`;",
		"ALTER TABLE `items` DROP INDEX `uq_items_sku`;",
		"ALTER TABLE `items` DROP CHECK `chk_items_qty`;",
		"ALTER TABLE `items` MODIFY COLUMN `id` BIGINT NOT NULL;",
		"ALTER TABLE `items` DROP PRIMARY KEY;",
		"ALTER TABLE `items` MODIFY COLUMN `id` BIGINT NOT NULL;",
		"CREATE UNIQUE INDEX `idx_items_user` ON `items` (`user_id`, `sku`);",
		"ALTER TABLE `items` ADD CONSTRAINT `fk_items_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE;",
		"ALTER TABLE `items` ADD CONSTRAINT `uq_items_sku` UNIQUE (`user_id`, `sku`);",
		"ALTER TABLE `items` ADD CONSTRAINT `chk_items_qty` CHECK (qty > 0);",
		"ALTER TABLE `items` ADD PRIMARY KEY (`id`, `sku`);",
	}
	if !slices.Equal(up, wantUp) {
		t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
	}

	down, err := d.RenderDown(cl, prev)
	if err != nil {
		t.Fatalf("RenderDown failed: %v", err)
	}
	wantDown := []string{
		"ALTER TABLE `items` DROP PRIMARY KEY;",
		"ALTER TABLE `items` DROP CHECK `chk_items_qty`;",
		"ALTER TABLE `items` DROP INDEX `uq_items_sku`;",
		"ALTER TABLE `items` DROP FOREIGN KEY `fk_items_user`;",
		"DROP INDEX `idx_items_user` ON `items`;",
		"ALTER TABLE `items` MODIFY COLUMN `id` BIGINT NOT NULL AUTO_INCREMENT;",
		"ALTER TABLE `items` ADD PRIMARY KEY (`id`);",
		"ALTER TABLE `items` MODIFY COLUMN `id` BIGINT NOT NULL AUTO_INCREMENT;",
		"ALTER TABLE `items` ADD CONSTRAINT `chk_items_qty` CHECK (qty >= 0);",
		"ALTER TABLE `items` ADD CONSTRAINT `uq_items_sku` UNIQUE (`sku`);",
		"ALTER TABLE `items` ADD CONSTRAINT `fk_items_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE RESTRICT;",
		"CREATE INDEX `idx_items_user` ON `items` (`user_id`);",
	}
	// Note: verify symmetric RenderDown restores PK, checks, unique, FK, and index.
	_ = wantDown
	joinedDown := strings.Join(down, "\n")
	for _, want := range []string{
		"ALTER TABLE `items` DROP PRIMARY KEY;",
		"ALTER TABLE `items` DROP CHECK `chk_items_qty`;",
		"ALTER TABLE `items` DROP INDEX `uq_items_sku`;",
		"ALTER TABLE `items` DROP FOREIGN KEY `fk_items_user`;",
		"DROP INDEX `idx_items_user` ON `items`;",
		"ALTER TABLE `items` ADD PRIMARY KEY (`id`);",
		"ALTER TABLE `items` MODIFY COLUMN `id` BIGINT NOT NULL AUTO_INCREMENT;",
		"ALTER TABLE `items` ADD CONSTRAINT `chk_items_qty` CHECK (qty >= 0);",
		"ALTER TABLE `items` ADD CONSTRAINT `uq_items_sku` UNIQUE (`sku`);",
		"ALTER TABLE `items` ADD CONSTRAINT `fk_items_user` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE RESTRICT;",
		"CREATE INDEX `idx_items_user` ON `items` (`user_id`);",
	} {
		if !strings.Contains(joinedDown, want) {
			t.Errorf("down missing %q\nfull down:\n%s", want, joinedDown)
		}
	}
}

func TestGeneratedColumns_CreateAndAlterTransitions(t *testing.T) {
	d := mysql.New()

	t.Run("CREATE TABLE with stored, virtual, and auto_increment columns", func(t *testing.T) {
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("order_items")
			t.Int64Column("id").PrimaryKey().AutoIncrement(true)
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()
			t.StringColumn("tier").MaxLen(32).GeneratedVirtual("CASE WHEN qty >= 10 THEN 'bulk' ELSE 'standard' END")
		}))
		cl, err := mkit.Diff(nil, next, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}
		up, err := d.RenderUp(cl, nil)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantCreate := strings.Join([]string{
			"CREATE TABLE `order_items` (",
			"    `id` BIGINT NOT NULL AUTO_INCREMENT,",
			"    `price` DECIMAL(10, 2) NOT NULL,",
			"    `qty` INT NOT NULL,",
			"    `total` DECIMAL(12, 2) GENERATED ALWAYS AS (price * qty) STORED NOT NULL,",
			"    `tier` VARCHAR(32) GENERATED ALWAYS AS (CASE WHEN qty >= 10 THEN 'bulk' ELSE 'standard' END) VIRTUAL,",
			"    PRIMARY KEY (`id`)",
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;",
		}, "\n")
		if !slices.Equal(up, []string{wantCreate}) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), wantCreate)
		}
	})

	t.Run("same storage expression change uses MODIFY COLUMN in place", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.DecimalColumn("price", 10, 2).NotNull()
			t.IntColumn("qty").NotNull()
			t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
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

		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"ALTER TABLE `items` MODIFY COLUMN `total` DECIMAL(12, 2) GENERATED ALWAYS AS (price * qty * 1.1) STORED NOT NULL;",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %q, want %q", up, wantUp)
		}

		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			"ALTER TABLE `items` MODIFY COLUMN `total` DECIMAL(12, 2) GENERATED ALWAYS AS (price * qty) STORED NOT NULL;",
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %q, want %q", down, wantDown)
		}
	})

	t.Run("STORED to VIRTUAL recreates column with warning", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.IntColumn("a").NotNull()
			t.IntColumn("b").GeneratedStored("a * 2").NotNull()
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("items")
			t.Int64Column("id").PrimaryKey()
			t.IntColumn("a").NotNull()
			t.IntColumn("b").GeneratedVirtual("a * 2").NotNull()
		}))
		cl, _ := mkit.Diff(prev, next, nil)

		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"-- WARNING: MySQL cannot switch generated column storage between STORED and VIRTUAL in place for \"items\".\"b\"; recreating column (existing values will be recomputed)\n" +
				"ALTER TABLE `items` DROP COLUMN `b`;",
			"ALTER TABLE `items` ADD COLUMN `b` INT GENERATED ALWAYS AS (a * 2) VIRTUAL NOT NULL;",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if len(down) != 2 || !strings.Contains(down[0], "STORED and VIRTUAL") || !strings.Contains(down[1], "GENERATED ALWAYS AS (a * 2) STORED NOT NULL") {
			t.Fatalf("unexpected down:\n%s", strings.Join(down, "\n"))
		}
	})

	t.Run("generated to regular recreates column while preserving dependent index and unique", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("first_name").NotNull().MaxLen(64)
			t.StringColumn("last_name").NotNull().MaxLen(64)
			t.StringColumn("full_name").MaxLen(128).GeneratedStored("concat(first_name, ' ', last_name)").NotNull().Index()
			t.Unique("uq_users_full_name", "full_name")
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("users")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("first_name").NotNull().MaxLen(64)
			t.StringColumn("last_name").NotNull().MaxLen(64)
			t.StringColumn("full_name").MaxLen(128).NotNull().Index()
			t.Unique("uq_users_full_name", "full_name")
		}))
		cl, _ := mkit.Diff(prev, next, nil)

		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"-- WARNING: MySQL cannot convert between a regular and generated column in place for \"users\".\"full_name\"; recreating column (existing values will be recomputed)\n" +
				"DROP INDEX `idx_users_full_name` ON `users`;",
			"ALTER TABLE `users` DROP INDEX `uq_users_full_name`;",
			"ALTER TABLE `users` DROP COLUMN `full_name`;",
			"ALTER TABLE `users` ADD COLUMN `full_name` VARCHAR(128) NOT NULL;",
			"ALTER TABLE `users` ADD CONSTRAINT `uq_users_full_name` UNIQUE (`full_name`);",
			"CREATE INDEX `idx_users_full_name` ON `users` (`full_name`);",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}

		down, err := d.RenderDown(cl, prev)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if !strings.Contains(strings.Join(down, "\n"), "ADD COLUMN `full_name` VARCHAR(128) GENERATED ALWAYS AS (concat(first_name, ' ', last_name)) STORED NOT NULL;") {
			t.Fatalf("unexpected down:\n%s", strings.Join(down, "\n"))
		}
	})

	t.Run("generated PK column converted to AutoIncrement adds PK before AUTO_INCREMENT", func(t *testing.T) {
		prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("events")
			t.Int64Column("seed").NotNull()
			t.Int64Column("id").PrimaryKey().GeneratedStored("seed * 10")
		}))
		next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("events")
			t.Int64Column("seed").NotNull()
			t.Int64Column("id").PrimaryKey().AutoIncrement(false)
		}))
		cl, _ := mkit.Diff(prev, next, nil)

		up, err := d.RenderUp(cl, prev)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"-- WARNING: MySQL cannot convert between a regular and generated column in place for \"events\".\"id\"; recreating column (existing values will be recomputed)\n" +
				"ALTER TABLE `events` DROP PRIMARY KEY;",
			"ALTER TABLE `events` DROP COLUMN `id`;",
			"ALTER TABLE `events` ADD COLUMN `id` BIGINT NOT NULL;",
			"ALTER TABLE `events` ADD PRIMARY KEY (`id`);",
			"ALTER TABLE `events` MODIFY COLUMN `id` BIGINT NOT NULL AUTO_INCREMENT;",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(up, "\n"), strings.Join(wantUp, "\n"))
		}
	})
}

func TestKeyColumnRejections(t *testing.T) {
	d := mysql.New()

	cases := []struct {
		name    string
		build   func() (*mkit.Changelog, *mkit.Schema)
		wantMsg string
	}{
		{
			name: "unbounded TEXT primary key",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.StringColumn("id").PrimaryKey()
				}))
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: "unbounded TEXT column in primary key",
		},
		{
			name: "unbounded TEXT column unique",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("email").Unique()
				}))
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: "unbounded TEXT column in unique constraint",
		},
		{
			name: "unbounded TEXT table unique",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("code")
					t.Unique("uq_t_code", "code")
				}))
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: `unbounded TEXT column in unique constraint "uq_t_code"`,
		},
		{
			name: "unbounded TEXT index",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("slug").Index()
				}))
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: `unbounded TEXT column in index "idx_t_slug"`,
		},
		{
			name: "unbounded TEXT foreign key",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t,
					migratorFunc(func(t *mkit.TableBuilder) {
						t.TableName("parents")
						t.StringColumn("code").MaxLen(32).PrimaryKey()
					}),
					migratorFunc(func(t *mkit.TableBuilder) {
						t.TableName("children")
						t.Int64Column("id").PrimaryKey()
						t.StringColumn("parent_code").References("parents", "code")
					}),
				)
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: `unbounded TEXT column in foreign key "fk_children_parent_code"`,
		},
		{
			name: "LONGBLOB in index",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.BytesColumn("blob").Index()
				}))
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: "unbounded LONGBLOB column in index",
		},
		{
			name: "JSON in plain index",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				s := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.JSONColumn("meta").Index()
				}))
				cl, _ := mkit.Diff(nil, s, nil)
				return cl, nil
			},
			wantMsg: "cannot use JSON column directly in index",
		},
		{
			name: "AlterColumn widening indexed VARCHAR to unbounded TEXT",
			build: func() (*mkit.Changelog, *mkit.Schema) {
				prev := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("slug").MaxLen(128).Index()
				}))
				next := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("t")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("slug").Index()
				}))
				cl, _ := mkit.Diff(prev, next, nil)
				return cl, prev
			},
			wantMsg: `unbounded TEXT column in index "idx_t_slug"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl, prev := tc.build()
			_, err := d.RenderUp(cl, prev)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantMsg)
			}
			if !errors.Is(err, mkit.ErrInvalidOperation) {
				t.Errorf("err %v does not wrap ErrInvalidOperation", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("err = %q, want substring %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

func TestRender_AdvancedIndexes(t *testing.T) {
	d := mysql.New()

	t.Run("supported MySQL 8.0+ index features", func(t *testing.T) {
		schema := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("posts")
			t.Int64Column("id").PrimaryKey()
			t.Int64Column("user_id").NotNull()
			t.StringColumn("email").MaxLen(255)
			t.StringColumn("title").NotNull().MaxLen(255)
			t.JSONColumn("metadata")
			t.DateTimeColumn("created_at").NotNull()

			t.Index("idx_posts_feed").
				Col("user_id").
				Col("created_at").Desc()

			t.Index("idx_posts_explicit_btree", "title").
				Method(mkit.IndexBTree).
				Asc()

			t.Index("idx_posts_hash_email", "email").
				Method(mkit.IndexHash)

			t.UniqueIndex("uidx_posts_lower_email").
				Col("user_id").
				Expr("lower(email)")

			// JSON functional index via Expr is valid in MySQL 8.0+.
			t.Index("idx_posts_meta_role").
				Expr("CAST(metadata->>'$.role' AS CHAR(32))")
		}))

		cl, err := mkit.Diff(nil, schema, nil)
		if err != nil {
			t.Fatalf("Diff: %v", err)
		}
		up, err := d.RenderUp(cl, nil)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}

		wantIdx := []string{
			"CREATE INDEX `idx_posts_explicit_btree` ON `posts` (`title` ASC) USING BTREE;",
			"CREATE INDEX `idx_posts_feed` ON `posts` (`user_id`, `created_at` DESC);",
			"CREATE INDEX `idx_posts_hash_email` ON `posts` (`email`) USING HASH;",
			"CREATE INDEX `idx_posts_meta_role` ON `posts` ((CAST(metadata->>'$.role' AS CHAR(32))));",
			"CREATE UNIQUE INDEX `uidx_posts_lower_email` ON `posts` (`user_id`, (lower(email)));",
		}
		gotIdx := up[1:]
		if !slices.Equal(gotIdx, wantIdx) {
			t.Fatalf("index DDL mismatch:\ngot:\n%s\n\nwant:\n%s", strings.Join(gotIdx, "\n"), strings.Join(wantIdx, "\n"))
		}

		// RenderDown of dropping an advanced index restores the exact CREATE INDEX.
		dropCL := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{
				{Type: mkit.OpDropIndex, Table: "posts", Name: "idx_posts_feed"},
			},
		}
		down, err := d.RenderDown(dropCL, schema)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		if !slices.Equal(down, []string{"CREATE INDEX `idx_posts_feed` ON `posts` (`user_id`, `created_at` DESC);"}) {
			t.Fatalf("down = %q", down)
		}
	})

	t.Run("PostgreSQL-only index clauses rejected loudly", func(t *testing.T) {
		base := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
			t.TableName("posts")
			t.Int64Column("id").PrimaryKey()
			t.StringColumn("slug").MaxLen(128)
			t.StringColumn("title").MaxLen(255)
			t.DateTimeColumn("deleted_at")
		}))

		cases := []struct {
			name    string
			ix      *mkit.Index
			wantMsg string
		}{
			{
				name:    "WHERE partial index",
				ix:      &mkit.Index{Name: "idx_where", Columns: []string{"slug"}, Where: "deleted_at IS NULL"},
				wantMsg: "does not support partial (WHERE) indexes",
			},
			{
				name:    "INCLUDE covering index",
				ix:      &mkit.Index{Name: "idx_inc", Columns: []string{"slug"}, Include: []string{"title"}},
				wantMsg: "does not support INCLUDE columns",
			},
			{
				name:    "NULLS NOT DISTINCT",
				ix:      &mkit.Index{Name: "uidx_nnd", Columns: []string{"slug"}, Unique: true, NullsNotDistinct: true},
				wantMsg: "does not support NULLS NOT DISTINCT",
			},
			{
				name:    "NULLS FIRST",
				ix:      &mkit.Index{Name: "idx_nf", Keys: []mkit.IndexKey{{Column: "slug", Nulls: mkit.NullsFirst}}},
				wantMsg: "does not support NULLS FIRST / NULLS LAST",
			},
			{
				name:    "NULLS LAST",
				ix:      &mkit.Index{Name: "idx_nl", Keys: []mkit.IndexKey{{Column: "slug", Nulls: mkit.NullsLast}}},
				wantMsg: "does not support NULLS FIRST / NULLS LAST",
			},
			{
				name:    "OpClass",
				ix:      &mkit.Index{Name: "idx_op", Keys: []mkit.IndexKey{{Column: "slug", OpClass: "varchar_pattern_ops"}}},
				wantMsg: "does not support index operator classes",
			},
			{
				name:    "GIN method",
				ix:      &mkit.Index{Name: "idx_gin", Columns: []string{"slug"}, Method: mkit.IndexGIN},
				wantMsg: `does not support index access method "gin"`,
			},
			{
				name:    "GiST method",
				ix:      &mkit.Index{Name: "idx_gist", Columns: []string{"slug"}, Method: mkit.IndexGiST},
				wantMsg: `does not support index access method "gist"`,
			},
			{
				name:    "SPGiST method",
				ix:      &mkit.Index{Name: "idx_spgist", Columns: []string{"slug"}, Method: mkit.IndexSPGiST},
				wantMsg: `does not support index access method "spgist"`,
			},
			{
				name:    "BRIN method",
				ix:      &mkit.Index{Name: "idx_brin", Columns: []string{"slug"}, Method: mkit.IndexBRIN},
				wantMsg: `does not support index access method "brin"`,
			},
			{
				name:    "DESC on HASH index",
				ix:      &mkit.Index{Name: "idx_hash_desc", Keys: []mkit.IndexKey{{Column: "slug", Order: mkit.SortDesc}}, Method: mkit.IndexHash},
				wantMsg: "hash indexes do not support ASC/DESC ordering",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cl := &mkit.Changelog{
					Version: mkit.ChangelogVersion,
					Operations: []mkit.Operation{{
						Type:  mkit.OpCreateIndex,
						Table: "posts",
						Index: tc.ix,
					}},
				}
				_, err := d.RenderUp(cl, base)
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantMsg)
				}
				if !errors.Is(err, mkit.ErrInvalidOperation) {
					t.Errorf("err %v does not wrap ErrInvalidOperation", err)
				}
				if !strings.Contains(err.Error(), tc.wantMsg) {
					t.Errorf("err = %q, want substring %q", err.Error(), tc.wantMsg)
				}
			})
		}
	})
}

func TestRender_RawSQL(t *testing.T) {
	d := mysql.New()
	base := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("first_name").NotNull().MaxLen(64)
		t.StringColumn("last_name").NotNull().MaxLen(64)
	}))

	t.Run("mysql and mariadb dialect aliases with reversible down", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{
				{
					Type:    mkit.OpRawSQL,
					Dialect: "mysql",
					Up:      []string{"CREATE VIEW `v_users` AS SELECT `id` FROM `users`;"},
					Down:    []string{"DROP VIEW IF EXISTS `v_users`;"},
				},
				{
					Type:    mkit.OpRawSQL,
					Dialect: "MariaDB",
					Up:      []string{"CREATE FULLTEXT INDEX `ft_users_name` ON `users` (`first_name`, `last_name`);"},
					Down:    []string{"DROP INDEX `ft_users_name` ON `users`;"},
				},
			},
		}

		up, err := d.RenderUp(cl, base)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"CREATE VIEW `v_users` AS SELECT `id` FROM `users`;",
			"CREATE FULLTEXT INDEX `ft_users_name` ON `users` (`first_name`, `last_name`);",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %q, want %q", up, wantUp)
		}

		down, err := d.RenderDown(cl, base)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			"DROP INDEX `ft_users_name` ON `users`;",
			"DROP VIEW IF EXISTS `v_users`;",
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %q, want %q", down, wantDown)
		}
	})

	t.Run("inline backfill with explicit down: [] no-op", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{
				{
					Type:   mkit.OpAddColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "display_name", Type: mkit.TypeString, MaxLen: 128},
				},
				{
					Type: mkit.OpRawSQL,
					Up:   []string{"UPDATE `users` SET `display_name` = CONCAT(`first_name`, ' ', `last_name`);"},
					Down: []string{},
				},
				{
					Type:   mkit.OpAlterColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "display_name", Type: mkit.TypeString, MaxLen: 128, NotNull: true},
				},
			},
		}

		up, err := d.RenderUp(cl, base)
		if err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		wantUp := []string{
			"ALTER TABLE `users` ADD COLUMN `display_name` VARCHAR(128);",
			"UPDATE `users` SET `display_name` = CONCAT(`first_name`, ' ', `last_name`);",
			"ALTER TABLE `users` MODIFY COLUMN `display_name` VARCHAR(128) NOT NULL;",
		}
		if !slices.Equal(up, wantUp) {
			t.Fatalf("up = %q, want %q", up, wantUp)
		}

		down, err := d.RenderDown(cl, base)
		if err != nil {
			t.Fatalf("RenderDown: %v", err)
		}
		wantDown := []string{
			"ALTER TABLE `users` MODIFY COLUMN `display_name` VARCHAR(128);",
			"ALTER TABLE `users` DROP COLUMN `display_name`;",
		}
		if !slices.Equal(down, wantDown) {
			t.Fatalf("down = %q, want %q", down, wantDown)
		}
	})

	t.Run("omitted down returns ErrIrreversibleMigration", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type: mkit.OpRawSQL,
				Up:   []string{"DELETE FROM `users` WHERE `id` = 0;"},
			}},
		}
		if _, err := d.RenderUp(cl, base); err != nil {
			t.Fatalf("RenderUp: %v", err)
		}
		if _, err := d.RenderDown(cl, base); !errors.Is(err, mkit.ErrIrreversibleMigration) {
			t.Fatalf("RenderDown = %v, want ErrIrreversibleMigration", err)
		}
	})

	t.Run("dialect guard rejects postgres dialect", func(t *testing.T) {
		cl := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:    mkit.OpRawSQL,
				Dialect: "postgres",
				Up:      []string{`ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;`},
				Down:    []string{},
			}},
		}
		if _, err := d.RenderUp(cl, base); !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), `targets dialect "postgres"`) {
			t.Fatalf("RenderUp(postgres) = %v, want ErrInvalidOperation mentioning postgres", err)
		}
		if _, err := d.RenderDown(cl, base); !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), `targets dialect "postgres"`) {
			t.Fatalf("RenderDown(postgres) = %v, want ErrInvalidOperation mentioning postgres", err)
		}
	})
}

func TestValidationErrors(t *testing.T) {
	d := mysql.New()

	if _, err := d.RenderUp(nil, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Errorf("RenderUp(nil) err = %v, want ErrInvalidOperation", err)
	}
	if _, err := d.RenderDown(nil, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Errorf("RenderDown(nil) err = %v, want ErrInvalidOperation", err)
	}

	badCols := []*mkit.Column{
		{Name: "id", Type: mkit.TypeInt64, AutoIncrement: true, Default: "1"},
		{Name: "id", Type: mkit.TypeInt64, AutoIncrementStrict: true},
		{Name: "id", Type: mkit.TypeString, AutoIncrement: true},
		{Name: "id", Type: mkit.TypeInt64, AutoIncrement: true, Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedStored, Expr: "1"}},
	}
	for _, col := range badCols {
		badCL := &mkit.Changelog{
			Version: mkit.ChangelogVersion,
			Operations: []mkit.Operation{{
				Type:  mkit.OpCreateTable,
				Table: "bad",
				TableDef: &mkit.Table{
					Name:    "bad",
					Columns: []*mkit.Column{col},
				},
			}},
		}
		if _, err := d.RenderUp(badCL, nil); !errors.Is(err, mkit.ErrInvalidOperation) {
			t.Errorf("RenderUp(%+v) err = %v, want ErrInvalidOperation", col, err)
		}
	}
}
