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

func TestPreview_OfflineUpAndDownAndErrors(t *testing.T) {
	dir := t.TempDir()
	prov := newMemProvider()

	v1 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("email").NotNull()
		t.StringColumn("bio")
	})
	v2 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("email").NotNull().Index()
		t.StringColumn("about")
	})
	v3 := migratorFunc(func(t *mkit.TableBuilder) {
		t.TableName("users")
		t.Int64Column("id").PrimaryKey().AutoIncrement()
		t.StringColumn("email").NotNull().Index()
		t.StringColumn("about")
		t.StringColumn("phone").Default("'unknown'")
	})

	if _, err := mkit.Generate(dir, "init", []mkit.Migrator{v1}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate v1: %v", err)
	}
	if _, err := mkit.Generate(dir, "rename_bio", []mkit.Migrator{v2}, &stubResolver{
		columnRenames: map[string]map[string]string{"users": {"bio": "about"}},
	}, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate v2: %v", err)
	}
	if _, err := mkit.Generate(dir, "add_phone", []mkit.Migrator{v3}, nil, mkit.GenerateOptions{}); err != nil {
		t.Fatalf("Generate v3: %v", err)
	}

	// Preview middle version 0002 via standalone PreviewDir: replays 0001 to infer DOWN accurately.
	p2, err := mkit.PreviewDir(dir, prov, "0002")
	if err != nil {
		t.Fatalf("PreviewDir(0002): %v", err)
	}
	if p2.Version != "0002" || p2.Name != "rename_bio" || p2.Filename != "0002_rename_bio.yml" {
		t.Fatalf("unexpected metadata: %+v", p2)
	}
	upSQL := strings.Join(p2.Up, "\n")
	downSQL := strings.Join(p2.Down, "\n")
	if !strings.Contains(upSQL, `RENAME COLUMN "users"."bio" TO "about"`) || !strings.Contains(upSQL, `CREATE INDEX`) {
		t.Fatalf("unexpected Up statements:\n%s", upSQL)
	}
	if !strings.Contains(downSQL, `RENAME COLUMN "users"."about" TO "bio"`) || !strings.Contains(downSQL, `DROP INDEX`) {
		t.Fatalf("unexpected Down statements:\n%s", downSQL)
	}

	// Runner.Preview is completely offline: succeeds even when LoadApplied would fail!
	prov.loadErr = errors.New("database unreachable")
	runner, err := mkit.NewRunner(mkit.RunnerConfig{
		Provider: prov,
		FS:       os.DirFS(dir),
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	p3, err := runner.Preview("0003")
	if err != nil {
		t.Fatalf("Runner.Preview(0003) failed: %v", err)
	}
	if p3.Version != "0003" || !strings.Contains(strings.Join(p3.Up, "\n"), `ADD COLUMN "users"."phone"`) {
		t.Fatalf("unexpected Runner.Preview(0003): %+v", p3)
	}

	// Missing version returns ErrMissingChangelog.
	if _, err := mkit.Preview(os.DirFS(dir), prov, "9999"); !errors.Is(err, mkit.ErrMissingChangelog) {
		t.Fatalf("Preview(9999) = %v, want ErrMissingChangelog", err)
	}

	// Missing directory returns ErrMissingChangelog.
	if _, err := mkit.PreviewDir(filepath.Join(dir, "does_not_exist"), prov, "0001"); !errors.Is(err, mkit.ErrMissingChangelog) {
		t.Fatalf("PreviewDir(missing dir) = %v, want ErrMissingChangelog", err)
	}

	// Input validation errors.
	if _, err := mkit.Preview(nil, prov, "0001"); err == nil {
		t.Fatal("expected error for nil fsys")
	}
	if _, err := mkit.Preview(fstest.MapFS{}, nil, "0001"); err == nil {
		t.Fatal("expected error for nil dialect")
	}
	if _, err := mkit.Preview(fstest.MapFS{}, prov, "   "); !errors.Is(err, mkit.ErrInvalidOperation) {
		t.Fatalf("Preview(empty version) = %v, want ErrInvalidOperation", err)
	}
}

func TestPreview_RawSQLAndIrreversible(t *testing.T) {
	prov := newMemProvider()
	fsys := fstest.MapFS{
		"0001_rls.yml": &fstest.MapFile{Data: []byte(`version: 1
name: rls
transactional: false
operations:
  - type: raw_sql
    up:
      - ALTER TABLE "users" ENABLE ROW LEVEL SECURITY;
    down:
      - ALTER TABLE "users" DISABLE ROW LEVEL SECURITY;
`)},
		"0002_noop_down.yml": &fstest.MapFile{Data: []byte(`version: 1
name: noop_down
operations:
  - type: raw_sql
    up:
      - UPDATE "users" SET "role" = 'member' WHERE "role" IS NULL;
    down: []
`)},
		"0003_irreversible.yml": &fstest.MapFile{Data: []byte(`version: 1
name: irreversible
operations:
  - type: raw_sql
    up:
      - DELETE FROM "legacy_rows";
`)},
	}

	p1, err := mkit.Preview(fsys, prov, "0001")
	if err != nil {
		t.Fatalf("Preview(0001): %v", err)
	}
	if p1.Transactional || p1.DownErr != nil || len(p1.Up) != 1 || len(p1.Down) != 1 {
		t.Fatalf("unexpected p1: %+v", p1)
	}

	p2, err := mkit.Preview(fsys, prov, "0002")
	if err != nil {
		t.Fatalf("Preview(0002): %v", err)
	}
	if !p2.Transactional || p2.DownErr != nil || len(p2.Up) != 1 || len(p2.Down) != 0 {
		t.Fatalf("unexpected p2: %+v", p2)
	}

	// Irreversible raw_sql: Preview succeeds with Up populated and DownErr wrapping ErrIrreversibleMigration.
	p3, err := mkit.Preview(fsys, prov, "0003")
	if err != nil {
		t.Fatalf("Preview(0003) should not fail for irreversible migration: %v", err)
	}
	if len(p3.Up) != 1 || len(p3.Down) != 0 || !errors.Is(p3.DownErr, mkit.ErrIrreversibleMigration) {
		t.Fatalf("unexpected p3: %+v", p3)
	}
}
