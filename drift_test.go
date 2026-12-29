package mkit_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/is-adjekofori/gokit/mkit"
)

func TestCheckDrift_InSyncIncludingColumnOrder(t *testing.T) {
	dir := t.TempDir()

	v1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("email").NotNull().Unique().MaxLen(255)
		t.StringColumn("bio")
	})
	if _, err := mkit.Generate(dir, "init", []mkit.Migrator{v1}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Same schema, reordered column declarations -> must still be in sync.
	v1Reordered := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("bio")
		t.StringColumn("email").NotNull().Unique().MaxLen(255)
	})

	report, err := mkit.CheckDriftDir(dir, v1Reordered)
	if err != nil {
		t.Fatalf("CheckDriftDir: %v", err)
	}
	if report.HasDrift() {
		t.Fatalf("expected no drift, got:\n%s", report.String())
	}
	if err := report.Err(); err != nil {
		t.Fatalf("expected nil report.Err(), got %v", err)
	}
	if report.ChangelogCount != 1 || report.Pending != nil {
		t.Fatalf("unexpected report metadata: count=%d pending=%v", report.ChangelogCount, report.Pending)
	}
}

func TestCheckDriftDir_NonExistentDirDetectsMissingTables(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "does_not_exist")
	user := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
	})

	report, err := mkit.CheckDriftDir(missingDir, user)
	if err != nil {
		t.Fatalf("CheckDriftDir on missing dir: %v", err)
	}
	if !report.HasDrift() {
		t.Fatal("expected drift when migrations dir does not exist")
	}
	if !errors.Is(report.Err(), mkit.ErrSchemaDrift) {
		t.Fatalf("expected ErrSchemaDrift, got %v", report.Err())
	}
	if !strings.Contains(report.String(), `table "users" exists in models`) {
		t.Fatalf("unexpected report:\n%s", report.String())
	}
}

func TestCheckDrift_UngeneratedModelEditsAndConstraintDiffs(t *testing.T) {
	dir := t.TempDir()

	usersV1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("email").MaxLen(120)
		t.EnumColumn("role", "user", "admin").NotNull().Default("'user'")
		t.IntColumn("age")
		t.Unique("uq_users_email", "email")
		t.Check("chk_users_age", "age >= 0")
		t.Index("idx_users_role", "role")
	})
	postsV1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull().References("users", "id").OnDelete(mkit.Restrict)
	})

	if _, err := mkit.Generate(dir, "init", []mkit.Migrator{usersV1, postsV1}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Edit models without running Generate:
	// - alter email (max_len 120 -> 255, not_null false -> true)
	// - alter role (enum_values added "owner")
	// - add phone column
	// - drop age column (with check constraint updated)
	// - modify unique, check, index, and FK action
	// - add new table "tags"
	usersV2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("email").NotNull().MaxLen(255)
		t.EnumColumn("role", "user", "admin", "owner").NotNull().Default("'user'")
		t.StringColumn("phone").MaxLen(32)
		t.Unique("uq_users_email", "email", "phone")
		t.Check("chk_users_age", "length(email) > 3")
		t.UniqueIndex("idx_users_role", "role", "email")
	})
	postsV2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull().References("users", "id").OnDelete(mkit.Cascade)
	})
	tagsV2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("tags")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("name").NotNull().Index()
	})

	report, err := mkit.CheckDriftDir(dir, usersV2, postsV2, tagsV2)
	if err != nil {
		t.Fatalf("CheckDriftDir: %v", err)
	}
	if !report.HasDrift() {
		t.Fatal("expected drift")
	}

	out := report.String()
	wantSnippets := []string{
		`table "tags" exists in models`,
		`table "users": column "email" differs (max_len: 120 -> 255, not_null: false -> true)`,
		`table "users": column "role" differs (enum_values: [user admin] -> [user admin owner])`,
		`table "users": column "phone" (string(32)) exists in models but is missing from changelogs`,
		`table "users": column "age" exists in changelogs but is missing from models`,
		`table "users": unique constraint "uq_users_email" differs`,
		`table "users": check constraint "chk_users_age" differs`,
		`table "users": index "idx_users_role" differs`,
		`table "posts": foreign key "fk_posts_user_id" differs`,
		`possible column rename`,
	}
	for _, want := range wantSnippets {
		if !strings.Contains(out, want) {
			t.Errorf("drift report missing %q\nfull report:\n%s", want, out)
		}
	}
	// New table "tags" has an index, which should NOT appear as a redundant extra drift item.
	if strings.Contains(out, `idx_tags_name`) {
		t.Errorf("did not expect redundant index item for brand-new table tags:\n%s", out)
	}
}

func TestCheckDrift_HandEditedChangelogDivergenceAndInvalidYAML(t *testing.T) {
	dir := t.TempDir()

	user := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("email").NotNull().MaxLen(255)
	})
	cf, err := mkit.Generate(dir, "init", []mkit.Migrator{user}, nil, mkit.GenerateOptions{})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Simulate developer hand-editing 0001_init.yml (max_len: 255 -> 120) without updating the Go model.
	migPath := filepath.Join(dir, cf.Filename)
	raw, err := os.ReadFile(migPath)
	if err != nil {
		t.Fatalf("read changelog: %v", err)
	}
	edited := strings.Replace(string(raw), "max_len: 255", "max_len: 120", 1)
	if err := os.WriteFile(migPath, []byte(edited), 0o644); err != nil {
		t.Fatalf("write edited changelog: %v", err)
	}

	report, err := mkit.CheckDriftDir(dir, user)
	if err != nil {
		t.Fatalf("CheckDriftDir after hand-edit: %v", err)
	}
	if !report.HasDrift() || !strings.Contains(report.String(), "max_len: 120 -> 255") {
		t.Fatalf("expected max_len: 120 -> 255 drift, got:\n%s", report.String())
	}

	// Now corrupt the YAML with an invalid operation (dropping a non-existent column) -> must return ErrInvalidOperation!
	badYAML := edited + "  - type: drop_column\n    table: users\n    column_name: ghost\n"
	if err := os.WriteFile(migPath, []byte(badYAML), 0o644); err != nil {
		t.Fatalf("write bad changelog: %v", err)
	}
	if _, err := mkit.CheckDriftDir(dir, user); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Fatalf("expected ErrInvalidOperation for invalid hand-edited op, got %v", err)
	}
}

func TestCheckDrift_MapFS(t *testing.T) {
	user := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("name").NotNull()
	})

	schema, err := mkit.Collect(user)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	cl, err := mkit.Diff(nil, schema, nil)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	raw, err := mkit.MarshalChangelog(cl)
	if err != nil {
		t.Fatalf("MarshalChangelog: %v", err)
	}

	fsys := fstest.MapFS{"0001_init.yml": {Data: raw}}
	report, err := mkit.CheckDrift(fsys, user)
	if err != nil {
		t.Fatalf("CheckDrift(MapFS): %v", err)
	}
	if report.HasDrift() {
		t.Fatalf("expected no drift on MapFS, got:\n%s", report.String())
	}

	// Verify CheckDriftSchema against round-tripped schema YAML (clean & drifted).
	schemaYAML, err := mkit.MarshalSchema(schema)
	if err != nil {
		t.Fatalf("MarshalSchema: %v", err)
	}
	parsed, err := mkit.UnmarshalSchema(schemaYAML)
	if err != nil {
		t.Fatalf("UnmarshalSchema: %v", err)
	}
	sReport, err := mkit.CheckDriftSchema(fsys, parsed)
	if err != nil || sReport.HasDrift() {
		t.Fatalf("CheckDriftSchema clean = (%v, %v), want no drift", sReport, err)
	}
	parsed.Tables[0].Columns = append(parsed.Tables[0].Columns, &mkit.Column{Name: "extra", Type: mkit.TypeString})
	sReport, err = mkit.CheckDriftSchema(fsys, parsed)
	if err != nil || !sReport.HasDrift() || !strings.Contains(sReport.String(), `column "extra"`) {
		t.Fatalf("CheckDriftSchema drifted = (%v, %v), want extra column drift", sReport, err)
	}
}

func TestCheckDrift_GeneratedColumns(t *testing.T) {
	dir := t.TempDir()

	v1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("products")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.DecimalColumn("price", 10, 2).NotNull()
		t.IntColumn("qty").NotNull()
		t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()
	})
	if _, err := mkit.Generate(dir, "init", []mkit.Migrator{v1}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Refactoring AutoIncrement -> GeneratedIdentity(false) must report zero drift.
	v1Refactored := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("products")
		t.Int64Column("id").PrimaryKey().GeneratedIdentity(false)
		t.DecimalColumn("price", 10, 2).NotNull()
		t.IntColumn("qty").NotNull()
		t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty").NotNull()
	})
	report, err := mkit.CheckDriftDir(dir, v1Refactored)
	if err != nil {
		t.Fatalf("CheckDriftDir refactored: %v", err)
	}
	if report.HasDrift() {
		t.Fatalf("expected no drift when refactoring AutoIncrement to GeneratedIdentity(false), got:\n%s", report.String())
	}

	// Changing identity mode and generated expression reports concise attribute-level drift.
	v2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("products")
		t.Int64Column("id").PrimaryKey().GeneratedIdentity(true)
		t.DecimalColumn("price", 10, 2).NotNull()
		t.IntColumn("qty").NotNull()
		t.DecimalColumn("total", 12, 2).GeneratedStored("price * qty * 1.1").NotNull()
	})
	report, err = mkit.CheckDriftDir(dir, v2)
	if err != nil {
		t.Fatalf("CheckDriftDir v2: %v", err)
	}
	if !report.HasDrift() {
		t.Fatal("expected drift for generated column changes")
	}
	out := report.String()
	for _, want := range []string{
		`column "id" differs (generated: identity_default -> identity_always)`,
		`column "total" differs (generated: stored("price * qty") -> stored("price * qty * 1.1"))`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("drift report missing %q\nfull report:\n%s", want, out)
		}
	}
}

func TestCheckDrift_AdvancedIndexes(t *testing.T) {
	dir := t.TempDir()

	v1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull()
		t.StringColumn("title").NotNull()
		t.StringColumn("slug").NotNull()
		t.JSONColumn("metadata")
		t.DateTimeColumn("created_at").NotNull()
		t.DateTimeColumn("deleted_at")

		t.Index("idx_posts_feed", "user_id", "created_at")
		t.UniqueIndex("uidx_posts_slug", "slug")
		t.Index("idx_posts_meta", "metadata").Method(mkit.IndexGIN)
	})
	if _, err := mkit.Generate(dir, "init", []mkit.Migrator{v1}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	// Equivalent fluent Col() + explicit IndexBTree must report zero drift.
	v1Equiv := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull()
		t.StringColumn("title").NotNull()
		t.StringColumn("slug").NotNull()
		t.JSONColumn("metadata")
		t.DateTimeColumn("created_at").NotNull()
		t.DateTimeColumn("deleted_at")

		t.Index("idx_posts_feed").Col("user_id").Col("created_at").Method(mkit.IndexBTree)
		t.UniqueIndex("uidx_posts_slug").Col("slug")
		t.Index("idx_posts_meta", "metadata").Method(mkit.IndexGIN)
	})
	report, err := mkit.CheckDriftDir(dir, v1Equiv)
	if err != nil {
		t.Fatalf("CheckDriftDir equiv: %v", err)
	}
	if report.HasDrift() {
		t.Fatalf("expected zero drift for equivalent index declarations, got:\n%s", report.String())
	}

	// Evolving index options reports readable diff summaries.
	v2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("posts")
		t.Int64Column("id").PrimaryKey()
		t.Int64Column("user_id").NotNull()
		t.StringColumn("title").NotNull()
		t.StringColumn("slug").NotNull()
		t.JSONColumn("metadata")
		t.DateTimeColumn("created_at").NotNull()
		t.DateTimeColumn("deleted_at")

		t.Index("idx_posts_feed").
			Col("user_id").
			Col("created_at").Desc().NullsLast().
			Include("title").
			Where("deleted_at IS NULL")
		t.UniqueIndex("uidx_posts_slug").
			Expr("lower(slug)").
			NullsNotDistinct()
		t.Index("idx_posts_meta", "metadata").
			Method(mkit.IndexGIN).
			OpClass("jsonb_path_ops")
	})
	report, err = mkit.CheckDriftDir(dir, v2)
	if err != nil {
		t.Fatalf("CheckDriftDir v2: %v", err)
	}
	if !report.HasDrift() {
		t.Fatal("expected drift for modified indexes")
	}
	out := report.String()
	for _, want := range []string{
		`index "idx_posts_feed" differs (index (user_id, created_at) in changelogs -> index (user_id, created_at DESC NULLS LAST) INCLUDE (title) WHERE deleted_at IS NULL in models)`,
		`index "uidx_posts_slug" differs (unique index (slug) in changelogs -> unique index ((lower(slug))) NULLS NOT DISTINCT in models)`,
		`index "idx_posts_meta" differs (index USING gin (metadata) in changelogs -> index USING gin (metadata jsonb_path_ops) in models)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("drift report missing %q\nfull report:\n%s", want, out)
		}
	}
}

func TestCheckDrift_RawSQLNoDrift(t *testing.T) {
	dir := t.TempDir()

	v1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("first_name").NotNull()
		t.StringColumn("last_name").NotNull()
	})
	if _, err := mkit.Generate(dir, "init", []mkit.Migrator{v1}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate v1: %v", err)
	}

	// Standalone raw_sql changelog (RLS) introduces zero drift.
	if _, err := mkit.SaveChangelog(dir, "enable_rls", &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{{
			Type:    mkit.OpRawSQL,
			Dialect: "postgres",
			Up:      []string{`ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;`},
			Down:    []string{`ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;`},
		}},
	}, mkit.SaveOptions{}); err != nil {
		t.Fatalf("SaveChangelog enable_rls: %v", err)
	}

	// Inline raw_sql backfill between nullable add_column and NOT NULL alter_column matches NotNull model with zero drift.
	if _, err := mkit.SaveChangelog(dir, "add_display_name", &mkit.Changelog{
		Version: mkit.ChangelogVersion,
		Operations: []mkit.Operation{
			{
				Type:  mkit.OpAddColumn,
				Table: "users",
				Column: &mkit.Column{
					Name: "display_name",
					Type: mkit.TypeString,
				},
			},
			{
				Type: mkit.OpRawSQL,
				Up:   []string{`UPDATE "users" SET "display_name" = "first_name" || ' ' || "last_name";`},
				Down: []string{},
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
		},
	}, mkit.SaveOptions{}); err != nil {
		t.Fatalf("SaveChangelog add_display_name: %v", err)
	}

	v2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey()
		t.StringColumn("first_name").NotNull()
		t.StringColumn("last_name").NotNull()
		t.StringColumn("display_name").NotNull()
	})
	report, err := mkit.CheckDriftDir(dir, v2)
	if err != nil {
		t.Fatalf("CheckDriftDir: %v", err)
	}
	if report.HasDrift() {
		t.Fatalf("expected zero drift with standalone + inline raw_sql, got:\n%s", report.String())
	}
}
