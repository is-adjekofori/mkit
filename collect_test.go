package mkit_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/is-adjekofori/gokit/mkit"
)

// migratorFunc adapts a plain function to mkit.Migrator for concise table-driven tests.
type migratorFunc func(t *mkit.TableBuilder)

func (fn migratorFunc) Migrate(t *mkit.TableBuilder) { fn(t) }

type sampleUser struct{}

func (sampleUser) Migrate(t *mkit.TableBuilder) {
	t.TableName("users")
	t.Int64Column("id").PrimaryKey().AutoIncrement()
	t.StringColumn("email").NotNull().Unique().MaxLen(255)
	t.StringColumn("bio") // nullable by default
	t.IntColumn("login_count").NotNull().Default("0")
	t.Float64Column("rating").Check("rating >= 0 AND rating <= 5")
	t.DecimalColumn("balance", 12, 2).NotNull().Default("0.00")
	t.BoolColumn("is_active").NotNull().Default("true")
	t.DateTimeColumn("created_at").NotNull().Default("now()")
	t.DateColumn("birth_date")
	t.BytesColumn("avatar")
	t.UUIDColumn("external_id").NotNull().Unique().Index()
	t.JSONColumn("metadata")
	t.EnumColumn("role", "user", "admin").NotNull().Default("'user'")
	t.CustomColumn("tags", "TEXT[]")
	t.Check("chk_users_login_nonneg", "login_count >= 0")
}

type sampleJob struct{}

func (*sampleJob) Migrate(t *mkit.TableBuilder) {
	// Deliberately declare columns before TableName to verify order independence.
	t.Int64Column("id").PrimaryKey().AutoIncrement()
	t.Int64Column("client_id").NotNull().Index().References("users", "id").OnDelete(mkit.Cascade).OnUpdate(mkit.NoAction)
	t.Int64Column("reviewer_id")
	t.StringColumn("title").NotNull()
	t.ForeignKey("reviewer_id", "users", "id").OnDelete(mkit.SetNull).ConstraintName("fk_jobs_reviewer")
	t.Unique("", "client_id", "title")
	t.UniqueIndex("uidx_jobs_client_title", "client_id", "title")
	t.TableName("jobs")
}

type sampleInvoice struct{}

func (sampleInvoice) Migrate(t *mkit.TableBuilder) {
	t.TableName("invoices")
	t.Int64Column("id").PrimaryKey().AutoIncrement()
	t.Int64Column("job_id").NotNull().References("jobs", "id").OnDelete(mkit.Restrict)
}

func TestCollect_AllColumnTypesAndDefaults(t *testing.T) {
	schema, err := mkit.Collect(sampleUser{})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if schema.Version != mkit.SchemaVersion {
		t.Fatalf("Version = %d, want %d", schema.Version, mkit.SchemaVersion)
	}
	if len(schema.Tables) != 1 {
		t.Fatalf("len(Tables) = %d, want 1", len(schema.Tables))
	}

	users := schema.Table("users")
	if users == nil {
		t.Fatal("expected table 'users'")
	}
	if schema.Table("missing") != nil {
		t.Fatal("expected nil for missing table")
	}

	// Verify exact column declaration order and types.
	wantOrder := []struct {
		name    string
		typ     mkit.ColumnType
		notNull bool
	}{
		{"id", mkit.TypeInt64, true},
		{"email", mkit.TypeString, true},
		{"bio", mkit.TypeString, false}, // nullable by default
		{"login_count", mkit.TypeInt, true},
		{"rating", mkit.TypeFloat64, false},
		{"balance", mkit.TypeDecimal, true},
		{"is_active", mkit.TypeBool, true},
		{"created_at", mkit.TypeDateTime, true},
		{"birth_date", mkit.TypeDate, false},
		{"avatar", mkit.TypeBytes, false},
		{"external_id", mkit.TypeUUID, true},
		{"metadata", mkit.TypeJSON, false},
		{"role", mkit.TypeEnum, true},
		{"tags", mkit.TypeCustom, false},
	}

	if len(users.Columns) != len(wantOrder) {
		t.Fatalf("len(Columns) = %d, want %d", len(users.Columns), len(wantOrder))
	}

	for i, want := range wantOrder {
		got := users.Columns[i]
		if got.Name != want.name || got.Type != want.typ || got.NotNull != want.notNull {
			t.Errorf("col[%d] = {%q, %q, notNull=%v}, want {%q, %q, notNull=%v}",
				i, got.Name, got.Type, got.NotNull, want.name, want.typ, want.notNull)
		}
	}

	// Verify detailed attributes.
	if !slices.Equal(users.PrimaryKey, []string{"id"}) {
		t.Errorf("PrimaryKey = %v, want [id]", users.PrimaryKey)
	}
	if !users.Column("id").PrimaryKey || !users.Column("id").AutoIncrement {
		t.Errorf("id column flags mismatch: %+v", users.Column("id"))
	}
	if users.Column("email").MaxLen != 255 || !users.Column("email").Unique {
		t.Errorf("email column mismatch: %+v", users.Column("email"))
	}
	if users.Column("rating").Check != "rating >= 0 AND rating <= 5" {
		t.Errorf("rating check = %q", users.Column("rating").Check)
	}
	if users.Column("balance").Precision != 12 || users.Column("balance").Scale != 2 || users.Column("balance").Default != "0.00" {
		t.Errorf("balance column mismatch: %+v", users.Column("balance"))
	}
	if !slices.Equal(users.Column("role").EnumValues, []string{"user", "admin"}) {
		t.Errorf("role enum values = %v, want [user admin]", users.Column("role").EnumValues)
	}
	if users.Column("tags").RawType != "TEXT[]" {
		t.Errorf("tags RawType = %q, want TEXT[]", users.Column("tags").RawType)
	}
	if len(users.Indexes) != 1 || users.Indexes[0].Name != "idx_users_external_id" || users.Indexes[0].Unique {
		t.Errorf("unexpected users indexes: %+v", users.Indexes)
	}
	if len(users.Checks) != 1 || users.Checks[0].Name != "chk_users_login_nonneg" {
		t.Errorf("unexpected users checks: %+v", users.Checks)
	}
}

func TestCollect_ForeignKeysAndTopologicalOrder(t *testing.T) {
	// Register grandchild before child before parent to verify topological ordering.
	schema, err := mkit.Collect(sampleInvoice{}, &sampleJob{}, sampleUser{})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}

	gotNames := []string{schema.Tables[0].Name, schema.Tables[1].Name, schema.Tables[2].Name}
	wantNames := []string{"users", "jobs", "invoices"}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("table order = %v, want %v", gotNames, wantNames)
	}

	jobs := schema.Table("jobs")
	if len(jobs.ForeignKeys) != 2 {
		t.Fatalf("len(jobs.ForeignKeys) = %d, want 2", len(jobs.ForeignKeys))
	}

	// Foreign keys are sorted by constraint name.
	fk0, fk1 := jobs.ForeignKeys[0], jobs.ForeignKeys[1]
	if fk0.Name != "fk_jobs_client_id" || fk0.Column != "client_id" || fk0.RefTable != "users" || fk0.RefColumn != "id" ||
		fk0.OnDelete != mkit.Cascade || fk0.OnUpdate != mkit.NoAction {
		t.Errorf("unexpected fk0: %+v", fk0)
	}
	if fk1.Name != "fk_jobs_reviewer" || fk1.Column != "reviewer_id" || fk1.RefTable != "users" || fk1.RefColumn != "id" ||
		fk1.OnDelete != mkit.SetNull {
		t.Errorf("unexpected fk1: %+v", fk1)
	}

	if len(jobs.Uniques) != 1 || jobs.Uniques[0].Name != "uq_jobs_client_id_title" {
		t.Errorf("unexpected jobs uniques: %+v", jobs.Uniques)
	}
	if len(jobs.Indexes) != 2 {
		t.Fatalf("len(jobs.Indexes) = %d, want 2", len(jobs.Indexes))
	}
	if jobs.Indexes[0].Name != "idx_jobs_client_id" || jobs.Indexes[0].Unique {
		t.Errorf("unexpected jobs index[0]: %+v", jobs.Indexes[0])
	}
	if jobs.Indexes[1].Name != "uidx_jobs_client_title" || !jobs.Indexes[1].Unique {
		t.Errorf("unexpected jobs index[1]: %+v", jobs.Indexes[1])
	}
}

func TestCollect_CompositePrimaryKeyAndSelfReference(t *testing.T) {
	category := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("categories")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.Int64Column("parent_id").References("categories", "id").OnDelete(mkit.SetNull)
		t.StringColumn("name").NotNull()
	})

	membership := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("memberships")
		t.Int64Column("user_id")
		t.Int64Column("category_id").References("categories", "id")
		t.PrimaryKey("user_id", "category_id")
		t.Index("", "category_id", "user_id")
		t.UniqueIndex("", "user_id", "category_id")
		t.Check("", "user_id > 0")
	})

	schema, err := mkit.Collect(membership, category)
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}

	if schema.Tables[0].Name != "categories" || schema.Tables[1].Name != "memberships" {
		t.Fatalf("unexpected table order: %q, %q", schema.Tables[0].Name, schema.Tables[1].Name)
	}

	m := schema.Table("memberships")
	if !slices.Equal(m.PrimaryKey, []string{"user_id", "category_id"}) {
		t.Errorf("PrimaryKey = %v, want [user_id category_id]", m.PrimaryKey)
	}
	// Table-level PrimaryKey marks columns PrimaryKey + NotNull.
	for _, colName := range []string{"user_id", "category_id"} {
		c := m.Column(colName)
		if !c.PrimaryKey || !c.NotNull {
			t.Errorf("column %q should be PrimaryKey and NotNull: %+v", colName, c)
		}
	}
	if len(m.Indexes) != 2 || m.Indexes[0].Name != "idx_memberships_category_id_user_id" || m.Indexes[1].Name != "uidx_memberships_user_id_category_id" {
		t.Errorf("unexpected default index names: %+v", m.Indexes)
	}
	if len(m.Checks) != 1 || m.Checks[0].Name != "chk_memberships_1" {
		t.Errorf("unexpected default check name: %+v", m.Checks)
	}
}

func TestCollect_AlphabeticalTieBreaking(t *testing.T) {
	zebra := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("zebra")
		t.Int64Column("id").PrimaryKey()
	})
	alpha := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("alpha")
		t.Int64Column("id").PrimaryKey()
	})

	schema, err := mkit.Collect(zebra, alpha)
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if schema.Tables[0].Name != "alpha" || schema.Tables[1].Name != "zebra" {
		t.Fatalf("table order = [%s, %s], want [alpha, zebra]", schema.Tables[0].Name, schema.Tables[1].Name)
	}
}

func TestCollect_ValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		models  []mkit.Migrator
		wantMsg string
	}{
		{
			name:    "nil migrator",
			models:  []mkit.Migrator{nil},
			wantMsg: "nil migrator",
		},
		{
			name: "missing table name",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.Int64Column("id").PrimaryKey()
			})},
			wantMsg: "table name is required",
		},
		{
			name: "zero columns",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("empty")
			})},
			wantMsg: "at least one column",
		},
		{
			name: "duplicate table",
			models: []mkit.Migrator{
				migratorFunc(func(t *mkit.TableBuilder) { t.TableName("users"); t.Int64Column("id") }),
				migratorFunc(func(t *mkit.TableBuilder) { t.TableName("users"); t.Int64Column("id") }),
			},
			wantMsg: `duplicate table "users"`,
		},
		{
			name: "empty column name",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.StringColumn("   ")
			})},
			wantMsg: "column name is required",
		},
		{
			name: "duplicate column",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.StringColumn("email")
				t.StringColumn("email")
			})},
			wantMsg: `duplicate column "email"`,
		},
		{
			name: "MaxLen on non-string column",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.Int64Column("id").MaxLen(10)
			})},
			wantMsg: "MaxLen is only valid on string columns",
		},
		{
			name: "non-positive MaxLen",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.StringColumn("email").MaxLen(0)
			})},
			wantMsg: "MaxLen must be greater than 0",
		},
		{
			name: "AutoIncrement on string column",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.StringColumn("id").AutoIncrement()
			})},
			wantMsg: "AutoIncrement is only valid on int or int64 columns",
		},
		{
			name: "empty Default",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.StringColumn("email").Default(" ")
			})},
			wantMsg: "Default expression must not be empty",
		},
		{
			name: "empty column Check",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.IntColumn("age").Check("")
			})},
			wantMsg: "Check expression must not be empty",
		},
		{
			name: "empty table Check",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.IntColumn("age")
				t.Check("chk_age", " ")
			})},
			wantMsg: "check constraint expression must not be empty",
		},
		{
			name: "invalid decimal precision",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("items")
				t.DecimalColumn("price", 0, 0)
			})},
			wantMsg: "invalid decimal precision/scale",
		},
		{
			name: "decimal scale exceeds precision",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("items")
				t.DecimalColumn("price", 4, 5)
			})},
			wantMsg: "invalid decimal precision/scale",
		},
		{
			name: "enum without values",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.EnumColumn("role")
			})},
			wantMsg: "at least one allowed value",
		},
		{
			name: "enum with duplicate values",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.EnumColumn("role", "admin", "admin")
			})},
			wantMsg: `duplicate enum value "admin"`,
		},
		{
			name: "custom column with empty type",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.CustomColumn("meta", " ")
			})},
			wantMsg: "non-empty SQL type",
		},
		{
			name: "mix column and table PrimaryKey",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.Int64Column("id").PrimaryKey()
				t.PrimaryKey("id")
			})},
			wantMsg: "cannot mix column-level PrimaryKey()",
		},
		{
			name: "duplicate table PrimaryKey",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.Int64Column("id")
				t.PrimaryKey("id")
				t.PrimaryKey("id")
			})},
			wantMsg: "duplicate table-level PrimaryKey",
		},
		{
			name: "index on unknown column",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("users")
				t.Int64Column("id")
				t.Index("idx_missing", "nope")
			})},
			wantMsg: `unknown column "nope"`,
		},
		{
			name: "duplicate index across tables",
			models: []mkit.Migrator{
				migratorFunc(func(t *mkit.TableBuilder) { t.TableName("a"); t.Int64Column("id"); t.Index("idx_shared", "id") }),
				migratorFunc(func(t *mkit.TableBuilder) { t.TableName("b"); t.Int64Column("id"); t.Index("idx_shared", "id") }),
			},
			wantMsg: `duplicate index "idx_shared"`,
		},
		{
			name: "foreign key unknown local column",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("jobs")
				t.Int64Column("id")
				t.ForeignKey("missing_id", "users", "id")
			})},
			wantMsg: `unknown local column "missing_id"`,
		},
		{
			name: "foreign key invalid OnDelete action",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("jobs")
				t.Int64Column("id")
				t.Int64Column("user_id").References("users", "id").OnDelete("EXPLODE")
			})},
			wantMsg: `invalid ON DELETE action "EXPLODE"`,
		},
		{
			name: "foreign key unregistered target table",
			models: []mkit.Migrator{migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("jobs")
				t.Int64Column("id")
				t.Int64Column("user_id").References("users", "id")
			})},
			wantMsg: `referenced table "users" is not registered`,
		},
		{
			name: "foreign key unknown target column",
			models: []mkit.Migrator{
				migratorFunc(func(t *mkit.TableBuilder) { t.TableName("users"); t.Int64Column("id") }),
				migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("jobs")
					t.Int64Column("user_id").References("users", "nonexistent")
				}),
			},
			wantMsg: `referenced column "users"."nonexistent" does not exist`,
		},
		{
			name: "circular foreign key dependency",
			models: []mkit.Migrator{
				migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("orgs")
					t.Int64Column("id").PrimaryKey()
					t.Int64Column("owner_id").References("users", "id")
				}),
				migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("users")
					t.Int64Column("id").PrimaryKey()
					t.Int64Column("org_id").References("orgs", "id")
				}),
			},
			wantMsg: "circular foreign key dependency",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mkit.Collect(tc.models...)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantMsg)
			}
			if !errors.Is(err, mkit.ErrInvalidSchema) {
				t.Errorf("error %v does not wrap ErrInvalidSchema", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

func TestNilReceivers(t *testing.T) {
	var s *mkit.Schema
	if s.Table("users") != nil {
		t.Fatal("expected nil from nil Schema.Table")
	}
	var tbl *mkit.Table
	if tbl.Column("id") != nil {
		t.Fatal("expected nil from nil Table.Column")
	}
}

func TestCollect_GeneratedColumns(t *testing.T) {
	model := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("order_items")
		t.Int64Column("id").PrimaryKey().GeneratedIdentity(true)
		t.IntColumn("seq").GeneratedIdentity(false)
		t.DecimalColumn("unit_price", 10, 2).NotNull()
		t.IntColumn("quantity").NotNull()
		t.DecimalColumn("line_total", 12, 2).GeneratedStored(" unit_price * quantity ").NotNull().Index()
		t.StringColumn("tier").GeneratedVirtual("CASE WHEN quantity >= 10 THEN 'bulk' ELSE 'standard' END")
	})

	schema, err := mkit.Collect(model)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	tbl := schema.Table("order_items")

	idCol := tbl.Column("id")
	if idCol.Generated == nil || idCol.Generated.Kind != mkit.GeneratedIdentityAlways || idCol.Generated.Expr != "" {
		t.Fatalf("id.Generated = %+v, want identity_always", idCol.Generated)
	}
	seqCol := tbl.Column("seq")
	if seqCol.Generated == nil || seqCol.Generated.Kind != mkit.GeneratedIdentityDefault || seqCol.Generated.Expr != "" {
		t.Fatalf("seq.Generated = %+v, want identity_default", seqCol.Generated)
	}
	totalCol := tbl.Column("line_total")
	if totalCol.Generated == nil || totalCol.Generated.Kind != mkit.GeneratedStored || totalCol.Generated.Expr != "unit_price * quantity" {
		t.Fatalf("line_total.Generated = %+v, want stored(unit_price * quantity)", totalCol.Generated)
	}
	tierCol := tbl.Column("tier")
	if tierCol.Generated == nil || tierCol.Generated.Kind != mkit.GeneratedVirtual || tierCol.Generated.Expr != "CASE WHEN quantity >= 10 THEN 'bulk' ELSE 'standard' END" {
		t.Fatalf("tier.Generated = %+v, want virtual(CASE ...)", tierCol.Generated)
	}

	invalid := []struct {
		name    string
		fn      func(t *mkit.TableBuilder)
		wantMsg string
	}{
		{
			name: "empty GeneratedStored expression",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.StringColumn("c").GeneratedStored("   ")
			},
			wantMsg: "requires a non-empty expression",
		},
		{
			name: "empty GeneratedVirtual expression",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.StringColumn("c").GeneratedVirtual("")
			},
			wantMsg: "requires a non-empty expression",
		},
		{
			name: "GeneratedIdentity on string column",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.StringColumn("id").GeneratedIdentity(true)
			},
			wantMsg: "GeneratedIdentity is only valid on int or int64 columns",
		},
		{
			name: "duplicate generated declaration",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.Int64Column("c").GeneratedStored("1 + 1").GeneratedVirtual("2 + 2")
			},
			wantMsg: "duplicate generated column declaration",
		},
		{
			name: "AutoIncrement combined with GeneratedIdentity",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.Int64Column("id").AutoIncrement().GeneratedIdentity(true)
			},
			wantMsg: "cannot combine AutoIncrement with Generated",
		},
		{
			name: "Default combined with GeneratedStored",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.IntColumn("c").Default("0").GeneratedStored("a + b")
			},
			wantMsg: "cannot combine Generated with Default",
		},
		{
			name: "Default combined with GeneratedIdentity",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("bad")
				t.Int64Column("id").Default("1").GeneratedIdentity(true)
			},
			wantMsg: "cannot combine Generated with Default",
		},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mkit.Collect(migratorFunc(tc.fn))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantMsg)
			}
			if !errors.Is(err, mkit.ErrInvalidSchema) {
				t.Errorf("error %v does not wrap ErrInvalidSchema", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

func TestCollect_AdvancedIndexes(t *testing.T) {
	model := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull()
		t.StringColumn("slug").NotNull()
		t.StringColumn("title").NotNull()
		t.JSONColumn("metadata")
		t.DateTimeColumn("created_at").NotNull()
		t.DateTimeColumn("deleted_at")

		// Plain fluent Col() canonicalizes to Columns with auto default name.
		t.Index("").Col("user_id").Col("slug")

		// Ordered + NULLS + covering + partial index.
		t.Index("idx_posts_feed").
			Col("user_id").
			Col("created_at").Desc().NullsLast().
			Include("title").
			Where(" deleted_at IS NULL ")

		// Unnamed column-only ordered index gets automatic default name.
		t.Index("").Col("created_at").Asc().NullsFirst()

		// Partial unique index with NULLS NOT DISTINCT.
		t.UniqueIndex("uidx_posts_active_slug", "user_id", "slug").
			NullsNotDistinct().
			Where("deleted_at IS NULL")

		// Access method + OpClass chained on positional column.
		t.Index("idx_posts_meta", "metadata").
			Method(mkit.IndexGIN).
			OpClass("jsonb_path_ops")

		// Expression index including the raw column for index-only scans.
		t.UniqueIndex("uidx_posts_lower_slug").
			Expr(" lower(slug) ").
			Include("slug")
	})

	schema, err := mkit.Collect(model)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	tbl := schema.Table("posts")
	byName := make(map[string]*mkit.Index, len(tbl.Indexes))
	for _, ix := range tbl.Indexes {
		byName[ix.Name] = ix
	}

	plain := byName["idx_posts_user_id_slug"]
	if plain == nil || !slices.Equal(plain.Columns, []string{"user_id", "slug"}) || len(plain.Keys) != 0 {
		t.Fatalf("plain fluent index = %+v, want Columns=[user_id slug] and empty Keys", plain)
	}

	feed := byName["idx_posts_feed"]
	if feed == nil || len(feed.Columns) != 0 ||
		!slices.Equal(feed.Keys, []mkit.IndexKey{
			{Column: "user_id"},
			{Column: "created_at", Order: mkit.SortDesc, Nulls: mkit.NullsLast},
		}) ||
		!slices.Equal(feed.Include, []string{"title"}) ||
		feed.Where != "deleted_at IS NULL" {
		t.Fatalf("idx_posts_feed = %+v", feed)
	}

	autoOrdered := byName["idx_posts_created_at"]
	if autoOrdered == nil || !slices.Equal(autoOrdered.Keys, []mkit.IndexKey{
		{Column: "created_at", Order: mkit.SortAsc, Nulls: mkit.NullsFirst},
	}) {
		t.Fatalf("idx_posts_created_at = %+v", autoOrdered)
	}

	activeSlug := byName["uidx_posts_active_slug"]
	if activeSlug == nil || !activeSlug.Unique || !activeSlug.NullsNotDistinct ||
		!slices.Equal(activeSlug.Columns, []string{"user_id", "slug"}) ||
		activeSlug.Where != "deleted_at IS NULL" {
		t.Fatalf("uidx_posts_active_slug = %+v", activeSlug)
	}

	meta := byName["idx_posts_meta"]
	if meta == nil || meta.Method != mkit.IndexGIN ||
		!slices.Equal(meta.Keys, []mkit.IndexKey{{Column: "metadata", OpClass: "jsonb_path_ops"}}) {
		t.Fatalf("idx_posts_meta = %+v", meta)
	}

	lowerSlug := byName["uidx_posts_lower_slug"]
	if lowerSlug == nil || !lowerSlug.Unique ||
		!slices.Equal(lowerSlug.Keys, []mkit.IndexKey{{Expr: "lower(slug)"}}) ||
		!slices.Equal(lowerSlug.Include, []string{"slug"}) {
		t.Fatalf("uidx_posts_lower_slug = %+v", lowerSlug)
	}

	invalid := []struct {
		name    string
		fn      func(t *mkit.TableBuilder)
		wantMsg string
	}{
		{
			name: "unnamed expression index",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("").Expr("lower(slug)")
			},
			wantMsg: "expression index requires an explicit name",
		},
		{
			name: "index with no keys",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_empty").Where("slug IS NOT NULL")
			},
			wantMsg: "requires at least one column or expression",
		},
		{
			name: "positional empty column name",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "")
			},
			wantMsg: "empty column name",
		},
		{
			name: "Desc before any key",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad").Desc().Col("slug")
			},
			wantMsg: "Desc must follow a column or expression key",
		},
		{
			name: "OpClass before any key",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.JSONColumn("meta")
				t.Index("idx_bad").OpClass("jsonb_path_ops").Col("meta")
			},
			wantMsg: "OpClass must follow a column or expression key",
		},
		{
			name: "empty Col name",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad").Col(" ")
			},
			wantMsg: "Col name must not be empty",
		},
		{
			name: "empty Expr",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad").Expr(" ")
			},
			wantMsg: "Expr expression must not be empty",
		},
		{
			name: "empty OpClass",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").OpClass(" ")
			},
			wantMsg: "OpClass name must not be empty",
		},
		{
			name: "empty Where",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Where(" ")
			},
			wantMsg: "Where predicate must not be empty",
		},
		{
			name: "empty Method",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Method(" ")
			},
			wantMsg: "Method must not be empty",
		},
		{
			name: "unsupported Method",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Method("bogus")
			},
			wantMsg: `unsupported access method "bogus"`,
		},
		{
			name: "NullsNotDistinct on non-unique index",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").NullsNotDistinct()
			},
			wantMsg: "nulls_not_distinct is only valid on unique indexes",
		},
		{
			name: "Include with no columns",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Include()
			},
			wantMsg: "Include requires at least one column",
		},
		{
			name: "Include with empty column name",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Include(" ")
			},
			wantMsg: "Include contains an empty column name",
		},
		{
			name: "Include unknown column",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Include("missing")
			},
			wantMsg: `include references unknown column "missing"`,
		},
		{
			name: "Include duplicate column",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.StringColumn("title")
				t.Index("idx_bad", "slug").Include("title", "title")
			},
			wantMsg: `include lists duplicate column "title"`,
		},
		{
			name: "Include overlaps plain key column",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad", "slug").Include("slug")
			},
			wantMsg: `include column "slug" is already an index key column`,
		},
		{
			name: "duplicate column in Keys",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad").Col("slug").Desc().Col("slug")
			},
			wantMsg: `lists duplicate column "slug"`,
		},
		{
			name: "duplicate expression in Keys",
			fn: func(t *mkit.TableBuilder) {
				t.TableName("posts")
				t.StringColumn("slug")
				t.Index("idx_bad").Expr("lower(slug)").Expr("lower(slug)")
			},
			wantMsg: `lists duplicate expression "lower(slug)"`,
		},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mkit.Collect(migratorFunc(tc.fn))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantMsg)
			}
			if !errors.Is(err, mkit.ErrInvalidSchema) {
				t.Errorf("error %v does not wrap ErrInvalidSchema", err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.wantMsg)
			}
		})
	}
}
