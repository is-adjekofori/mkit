package mkit_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/is-adjekofori/gokit/mkit"
)

func TestApply_DoesNotMutateBase(t *testing.T) {
	base := mustCollect(t, sampleUser{})
	snapshot := mustCollect(t, sampleUser{})

	cl := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{
				Type:  mkit.OpAddColumn,
				Table: "users",
				Column: &mkit.Column{
					Name: "nickname",
					Type: mkit.TypeString,
				},
			},
			{
				Type: mkit.OpRenameTable,
				From: "users",
				To:   "members",
			},
		},
	}

	next, err := mkit.Apply(base, cl)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !base.Equal(snapshot) {
		t.Fatal("Apply mutated base schema")
	}
	if next.Table("members") == nil || next.Table("members").Column("nickname") == nil {
		t.Fatalf("unexpected next schema: %+v", next)
	}
}

func TestApply_HandEditedValidationErrors(t *testing.T) {
	base := mustCollect(t, sampleUser{}, &sampleJob{})

	tests := []struct {
		name    string
		base    *mkit.Schema
		cl      *mkit.Changelog
		wantMsg string
	}{
		{
			name:    "nil changelog",
			base:    base,
			cl:      nil,
			wantMsg: "nil changelog",
		},
		{
			name: "unknown operation type",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: "nuke_db"}},
			},
			wantMsg: `unknown operation type "nuke_db"`,
		},
		{
			name: "create table missing table_def",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpCreateTable, Table: "x"}},
			},
			wantMsg: "table_def is required",
		},
		{
			name: "create table mismatched table name",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:  mkit.OpCreateTable,
					Table: "wrong",
					TableDef: &mkit.Table{
						Name:    "right",
						Columns: []*mkit.Column{{Name: "id", Type: mkit.TypeInt64}},
					},
				}},
			},
			wantMsg: "does not match table_def.name",
		},
		{
			name: "create duplicate table",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type: mkit.OpCreateTable,
					TableDef: &mkit.Table{
						Name:    "users",
						Columns: []*mkit.Column{{Name: "id", Type: mkit.TypeInt64}},
					},
				}},
			},
			wantMsg: `table "users" already exists`,
		},
		{
			name: "drop referenced parent table",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropTable, Table: "users"}},
			},
			wantMsg: "still referenced by foreign key",
		},
		{
			name: "drop missing table",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropTable, Table: "ghosts"}},
			},
			wantMsg: `table "ghosts" does not exist`,
		},
		{
			name: "rename table to existing name",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpRenameTable, From: "users", To: "jobs"}},
			},
			wantMsg: `target table "jobs" already exists`,
		},
		{
			name: "add column with typo in type",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:   mkit.OpAddColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "x", Type: "strng"},
				}},
			},
			wantMsg: `unsupported column type "strng"`,
		},
		{
			name: "add duplicate column",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:   mkit.OpAddColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "email", Type: mkit.TypeString},
				}},
			},
			wantMsg: `column "email" already exists`,
		},
		{
			name: "drop primary key column directly",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropColumn, Table: "users", ColumnName: "id"}},
			},
			wantMsg: "still part of the primary key",
		},
		{
			name: "drop column still referenced by index",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropColumn, Table: "users", ColumnName: "external_id"}},
			},
			wantMsg: "still referenced by index",
		},
		{
			name: "drop column still referenced by incoming FK",
			base: mustCollect(t,
				migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("parents")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("code").Unique()
				}),
				migratorFunc(func(t *mkit.TableBuilder) {
					t.TableName("children")
					t.Int64Column("id").PrimaryKey()
					t.StringColumn("parent_code").References("parents", "code")
				}),
			),
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropColumn, Table: "parents", ColumnName: "code"}},
			},
			wantMsg: "still referenced by foreign key",
		},
		{
			name: "rename nonexistent column",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpRenameColumn, Table: "users", From: "biio", To: "about"}},
			},
			wantMsg: `column "biio" does not exist`,
		},
		{
			name: "alter primary key column to nullable",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:   mkit.OpAlterColumn,
					Table:  "users",
					Column: &mkit.Column{Name: "id", Type: mkit.TypeInt64, NotNull: false},
				}},
			},
			wantMsg: "primary key column",
		},
		{
			name: "drop primary key when none exists",
			base: mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
				t.TableName("logs")
				t.StringColumn("msg")
			})),
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropPrimaryKey, Table: "logs"}},
			},
			wantMsg: "no primary key to drop",
		},
		{
			name: "add duplicate index across tables",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:  mkit.OpCreateIndex,
					Table: "jobs",
					Index: &mkit.Index{Name: "idx_users_external_id", Columns: []string{"title"}},
				}},
			},
			wantMsg: `duplicate index "idx_users_external_id"`,
		},
		{
			name: "drop nonexistent foreign key",
			base: base,
			cl: &mkit.Changelog{
				Version:    1,
				Operations: []mkit.Operation{{Type: mkit.OpDropForeignKey, Table: "jobs", Name: "fk_nope"}},
			},
			wantMsg: `foreign key "fk_nope" does not exist`,
		},
		{
			name: "add foreign key introducing circular dependency",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{
					{
						Type:   mkit.OpAddColumn,
						Table:  "users",
						Column: &mkit.Column{Name: "featured_job_id", Type: mkit.TypeInt64},
					},
					{
						Type:  mkit.OpAddForeignKey,
						Table: "users",
						ForeignKey: &mkit.ForeignKey{
							Name:      "fk_users_featured_job",
							Column:    "featured_job_id",
							RefTable:  "jobs",
							RefColumn: "id",
						},
					},
				},
			},
			wantMsg: "circular foreign key dependency",
		},
		{
			name: "add column with unsupported generated kind",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:  mkit.OpAddColumn,
					Table: "users",
					Column: &mkit.Column{
						Name:      "bad_gen",
						Type:      mkit.TypeString,
						Generated: &mkit.GeneratedColumn{Kind: "bogus", Expr: "a"},
					},
				}},
			},
			wantMsg: `unsupported generated kind "bogus"`,
		},
		{
			name: "add column with identity generated expr",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:  mkit.OpAddColumn,
					Table: "users",
					Column: &mkit.Column{
						Name:      "bad_ident",
						Type:      mkit.TypeInt64,
						Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedIdentityAlways, Expr: "1 + 1"},
					},
				}},
			},
			wantMsg: "must not specify an expression",
		},
		{
			name: "add column with generated stored missing expr",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:  mkit.OpAddColumn,
					Table: "users",
					Column: &mkit.Column{
						Name:      "bad_stored",
						Type:      mkit.TypeString,
						Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedStored},
					},
				}},
			},
			wantMsg: "requires a non-empty expression",
		},
		{
			name: "alter column combining generated and default",
			base: base,
			cl: &mkit.Changelog{
				Version: 1,
				Operations: []mkit.Operation{{
					Type:  mkit.OpAlterColumn,
					Table: "users",
					Column: &mkit.Column{
						Name:      "email",
						Type:      mkit.TypeString,
						Default:   "'x'",
						Generated: &mkit.GeneratedColumn{Kind: mkit.GeneratedStored, Expr: "'y'"},
					},
				}},
			},
			wantMsg: "cannot combine Generated with Default",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mkit.Apply(tc.base, tc.cl)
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
}

func TestApply_AdvancedIndexes(t *testing.T) {
	base := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull()
		t.StringColumn("title").NotNull()
		t.StringColumn("slug").NotNull()
		t.DateTimeColumn("created_at").NotNull()
		t.DateTimeColumn("deleted_at")
	}))

	cl := &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{
				Type:  mkit.OpCreateIndex,
				Table: "posts",
				Index: &mkit.Index{
					Name: "idx_posts_feed",
					Keys: []mkit.IndexKey{
						{Column: "user_id"},
						{Column: "created_at", Order: mkit.SortDesc, Nulls: mkit.NullsLast},
					},
					Include: []string{"title"},
					Where:   "deleted_at IS NULL",
				},
			},
			{
				Type:  mkit.OpCreateIndex,
				Table: "posts",
				Index: &mkit.Index{
					Name:             "uidx_posts_lower_slug",
					Keys:             []mkit.IndexKey{{Expr: "lower(slug)"}},
					Unique:           true,
					NullsNotDistinct: true,
					Include:          []string{"slug"},
				},
			},
		},
	}

	// YAML round-trip check.
	raw, err := mkit.MarshalChangelog(cl)
	if err != nil {
		t.Fatalf("MarshalChangelog: %v", err)
	}
	parsed, err := mkit.UnmarshalChangelog(raw)
	if err != nil {
		t.Fatalf("UnmarshalChangelog: %v", err)
	}

	after, err := mkit.Apply(base, parsed)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Dropping a column referenced in Keys must fail.
	_, err = mkit.Apply(after, &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{Type: mkit.OpDropColumn, Table: "posts", ColumnName: "created_at"},
		},
	})
	if !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), `referenced by index "idx_posts_feed"`) {
		t.Fatalf("expected drop column blocked by Keys reference, got %v", err)
	}

	// Dropping a column referenced in Include must fail.
	_, err = mkit.Apply(after, &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{Type: mkit.OpDropColumn, Table: "posts", ColumnName: "title"},
		},
	})
	if !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), `referenced by index "idx_posts_feed"`) {
		t.Fatalf("expected drop column blocked by Include reference, got %v", err)
	}

	// Renaming columns propagates into both Keys and Include.
	renamed, err := mkit.Apply(after, &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{Type: mkit.OpRenameColumn, Table: "posts", From: "created_at", To: "published_at"},
			{Type: mkit.OpRenameColumn, Table: "posts", From: "title", To: "headline"},
		},
	})
	if err != nil {
		t.Fatalf("Apply rename columns: %v", err)
	}
	var feed *mkit.Index
	for _, ix := range renamed.Table("posts").Indexes {
		if ix.Name == "idx_posts_feed" {
			feed = ix
		}
	}
	if feed == nil ||
		!slices.Equal(feed.Keys, []mkit.IndexKey{
			{Column: "user_id"},
			{Column: "published_at", Order: mkit.SortDesc, Nulls: mkit.NullsLast},
		}) ||
		!slices.Equal(feed.Include, []string{"headline"}) {
		t.Fatalf("renamed idx_posts_feed = %+v", feed)
	}

	// Hand-edited invalid index operations must be rejected cleanly.
	invalid := []struct {
		name    string
		ix      *mkit.Index
		wantMsg string
	}{
		{
			name: "both columns and keys",
			ix: &mkit.Index{
				Name:    "idx_bad",
				Columns: []string{"user_id"},
				Keys:    []mkit.IndexKey{{Column: "user_id"}},
			},
			wantMsg: "cannot specify both columns and keys",
		},
		{
			name: "key with both column and expr",
			ix: &mkit.Index{
				Name: "idx_bad",
				Keys: []mkit.IndexKey{{Column: "slug", Expr: "lower(slug)"}},
			},
			wantMsg: "cannot specify both column and expr",
		},
		{
			name: "key with neither column nor expr",
			ix: &mkit.Index{
				Name: "idx_bad",
				Keys: []mkit.IndexKey{{Order: mkit.SortDesc}},
			},
			wantMsg: "must specify either column or expr",
		},
		{
			name: "invalid sort order",
			ix: &mkit.Index{
				Name: "idx_bad",
				Keys: []mkit.IndexKey{{Column: "user_id", Order: "sideways"}},
			},
			wantMsg: `invalid sort order "sideways"`,
		},
		{
			name: "invalid nulls order",
			ix: &mkit.Index{
				Name: "idx_bad",
				Keys: []mkit.IndexKey{{Column: "user_id", Nulls: "middle"}},
			},
			wantMsg: `invalid nulls order "middle"`,
		},
		{
			name: "unsupported method",
			ix: &mkit.Index{
				Name:    "idx_bad",
				Columns: []string{"user_id"},
				Method:  "unknown",
			},
			wantMsg: `unsupported access method "unknown"`,
		},
		{
			name: "nulls_not_distinct on non-unique",
			ix: &mkit.Index{
				Name:             "idx_bad",
				Columns:          []string{"user_id"},
				NullsNotDistinct: true,
			},
			wantMsg: "nulls_not_distinct is only valid on unique indexes",
		},
		{
			name: "include overlaps key column",
			ix: &mkit.Index{
				Name:    "idx_bad",
				Columns: []string{"user_id"},
				Include: []string{"user_id"},
			},
			wantMsg: `include column "user_id" is already an index key column`,
		},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mkit.Apply(base, &mkit.Changelog{
				Version: mkit.ChangelogVersion,
				Operations: []mkit.Operation{{
					Type:  mkit.OpCreateIndex,
					Table: "posts",
					Index: tc.ix,
				}},
			})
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
}

func TestApply_RawSQLAndTransactional(t *testing.T) {
	base := mustCollect(t, migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("first_name").NotNull()
		t.StringColumn("last_name").NotNull()
	}))

	nonTx := false
	cl := &mkit.Changelog{
		Version:       mkit.ChangelogVersion,
		Name:          "backfill_and_rls",
		Transactional: &nonTx,
		Operations: []mkit.Operation{
			{
				Type:  mkit.OpAddColumn,
				Table: "users",
				Column: &mkit.Column{
					Name:    "display_name",
					Type:    mkit.TypeString,
					NotNull: false,
				},
			},
			{
				Type: mkit.OpRawSQL,
				Up:   []string{`UPDATE "users" SET "display_name" = "first_name" || ' ' || "last_name";`},
				Down: []string{}, // explicit reversible no-op
			},
			{
				Type:  mkit.OpAlterColumn,
				Table: "users",
				Column: &mkit.Column{
					Name:    "display_name",
					Type:    mkit.TypeString,
					NotNull: true,
				},
			},
			{
				Type:    mkit.OpRawSQL,
				Dialect: "postgres",
				Up:      []string{`ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;`},
				Down:    []string{`ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;`},
			},
			{
				Type: mkit.OpRawSQL,
				Up:   []string{`DELETE FROM "legacy_audit";`},
				// Down omitted (nil) => irreversible
			},
		},
	}

	// Verify YAML round-trip preserves transactional: false and all 3 down states (nil, [], non-empty).
	raw, err := mkit.MarshalChangelog(cl)
	if err != nil {
		t.Fatalf("MarshalChangelog: %v", err)
	}
	rawStr := string(raw)
	if !strings.Contains(rawStr, "transactional: false") {
		t.Fatalf("expected transactional: false in YAML:\n%s", rawStr)
	}
	if !strings.Contains(rawStr, "down: []") {
		t.Fatalf("expected explicit down: [] in YAML:\n%s", rawStr)
	}

	parsed, err := mkit.UnmarshalChangelog(raw)
	if err != nil {
		t.Fatalf("UnmarshalChangelog: %v", err)
	}
	if parsed.IsTransactional() {
		t.Fatal("expected parsed.IsTransactional() == false")
	}
	if parsed.Operations[1].Down == nil || len(parsed.Operations[1].Down) != 0 {
		t.Fatalf("expected non-nil empty Down for op #1, got %#v", parsed.Operations[1].Down)
	}
	if !slices.Equal(parsed.Operations[3].Down, mkit.SQLStatements{`ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;`}) {
		t.Fatalf("unexpected op #3 Down: %#v", parsed.Operations[3].Down)
	}
	if parsed.Operations[4].Down != nil {
		t.Fatalf("expected nil Down (irreversible) for op #4, got %#v", parsed.Operations[4].Down)
	}

	// Default changelog (omitted transactional) reports IsTransactional() == true.
	if !(&mkit.Changelog{Version: 1}).IsTransactional() {
		t.Fatal("expected omitted Transactional to default to true")
	}

	// Apply replays inline add_column -> raw_sql -> alter_column into NotNull display_name.
	after, err := mkit.Apply(base, parsed)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	col := after.Table("users").Column("display_name")
	if col == nil || !col.NotNull {
		t.Fatalf("expected display_name NOT NULL after Apply, got %+v", col)
	}

	// Validation errors.
	invalid := []struct {
		name    string
		op      mkit.Operation
		wantMsg string
	}{
		{
			name:    "empty up list",
			op:      mkit.Operation{Type: mkit.OpRawSQL},
			wantMsg: "at least one upward SQL statement",
		},
		{
			name:    "blank up statement",
			op:      mkit.Operation{Type: mkit.OpRawSQL, Up: []string{"   "}},
			wantMsg: "up statement #1 must not be empty",
		},
		{
			name:    "blank down statement",
			op:      mkit.Operation{Type: mkit.OpRawSQL, Up: []string{"SELECT 1;"}, Down: []string{"SELECT 1;", "  "}},
			wantMsg: "down statement #2 must not be empty",
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mkit.Apply(base, &mkit.Changelog{
				Version:    mkit.ChangelogVersion,
				Operations: []mkit.Operation{tc.op},
			})
			if !errors.Is(err, mkit.ErrInvalidOperation) || !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("Apply err = %v, want ErrInvalidOperation containing %q", err, tc.wantMsg)
			}
		})
	}
}
