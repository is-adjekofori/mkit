package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIsMigrateFileAndFuncName(t *testing.T) {
	fileCases := []struct {
		name string
		want bool
	}{
		{"user_migrate.go", true},
		{"schema_migrate.go", true},
		{"_migrate.go", true},
		{"migrate.go", false},
		{"users.go", false},
		{"user_migrate_test.go", false},
		{"user_migrate.go.bak", false},
	}
	for _, tc := range fileCases {
		if got := isMigrateFile(tc.name); got != tc.want {
			t.Errorf("isMigrateFile(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}

	funcCases := []struct {
		name string
		want bool
	}{
		{"Migrate", true},
		{"MigrateUsers", true},
		{"Migrate_users", true},
		{"Migrate2FA", true},
		{"Migrated", false},
		{"Migrates", false},
		{"migrate", false},
		{"migrateUsers", false},
		{"AddTimestamps", false},
	}
	for _, tc := range funcCases {
		if got := isMigrateFuncName(tc.name); got != tc.want {
			t.Errorf("isMigrateFuncName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDiscoverMigrators_RulesAndWarnings(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	goDirective := "go 1.26.0"
	if rootMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod")); err == nil {
		for line := range strings.SplitSeq(string(rootMod), "\n") {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "go ") {
				goDirective = trimmed
				break
			}
		}
	}

	projDir := t.TempDir()
	goMod := "module example.com/disc\n\n" + goDirective + "\n\n" +
		"require github.com/is-adjekofori/mkit v0.0.0\n\n" +
		"require gopkg.in/yaml.v3 v3.0.1 // indirect\n\n" +
		"replace github.com/is-adjekofori/mkit => " + repoRoot + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	mkitSum, err := os.ReadFile(filepath.Join(repoRoot, "go.sum"))
	if err != nil {
		t.Fatalf("read go.sum: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.sum"), mkitSum, 0o644); err != nil {
		t.Fatalf("write go.sum: %v", err)
	}

	// 1. Package schema: valid *_migrate.go functions + edge cases + ignored migrate.go / plain.go.
	schemaDir := filepath.Join(projDir, "schema")
	if err := os.MkdirAll(schemaDir, 0o755); err != nil {
		t.Fatalf("mkdir schema: %v", err)
	}

	// Strictly *_migrate.go only: plain migrate.go MUST be ignored!
	if err := os.WriteFile(filepath.Join(schemaDir, "migrate.go"), []byte(`package schema
import "github.com/is-adjekofori/mkit"
func MigrateFromPlainMigrateGo(t *mkit.TableBuilder) {}
`), 0o644); err != nil {
		t.Fatalf("write migrate.go: %v", err)
	}

	// Regular .go file MUST be ignored!
	if err := os.WriteFile(filepath.Join(schemaDir, "plain.go"), []byte(`package schema
import "github.com/is-adjekofori/mkit"
func MigrateFromPlainFile(t *mkit.TableBuilder) {}
`), 0o644); err != nil {
		t.Fatalf("write plain.go: %v", err)
	}

	// Standard import + edge cases in users_migrate.go.
	if err := os.WriteFile(filepath.Join(schemaDir, "users_migrate.go"), []byte(`package schema

import "github.com/is-adjekofori/mkit"

type Dummy struct{}

// Methods with receivers are NOT discovered.
func (Dummy) Migrate(t *mkit.TableBuilder) {}
func (Dummy) MigrateMethod(t *mkit.TableBuilder) {}

// Valid discovered functions (Go testing-style naming rule):
func Migrate(t *mkit.TableBuilder) {}
func MigrateUsers(t *mkit.TableBuilder) {}
func Migrate_audit_logs(t *mkit.TableBuilder) {}
func Migrate2FA(t *mkit.TableBuilder) {}

// Silent skips: non-matching name and shared helper.
func Migrated(t *mkit.TableBuilder) {}
func addTimestamps(t *mkit.TableBuilder) {}
func migrateNonMkitHelper(x int) {}

// Non-fatal warnings:
func migrateUnexported(t *mkit.TableBuilder) {}
func MigrateBadSig(x int) {}
func MigrateBadReturn(t *mkit.TableBuilder) error { return nil }
func MigrateGeneric[T any](t *mkit.TableBuilder) {}
`), 0o644); err != nil {
		t.Fatalf("write users_migrate.go: %v", err)
	}

	// Aliased import in alias_migrate.go and dot import in dot_migrate.go.
	if err := os.WriteFile(filepath.Join(schemaDir, "alias_migrate.go"), []byte(`package schema
import mk "github.com/is-adjekofori/mkit"
func MigrateAliased(t *mk.TableBuilder) {}
`), 0o644); err != nil {
		t.Fatalf("write alias_migrate.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(schemaDir, "dot_migrate.go"), []byte(`package schema
import . "github.com/is-adjekofori/mkit"
func MigrateDot(t *TableBuilder) {}
`), 0o644); err != nil {
		t.Fatalf("write dot_migrate.go: %v", err)
	}

	// 2. Package main: must emit warning and skip.
	mainDir := filepath.Join(projDir, "cmd", "app")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatalf("mkdir cmd/app: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, "app_migrate.go"), []byte(`package main
import "github.com/is-adjekofori/mkit"
func MigrateInMain(t *mkit.TableBuilder) {}
`), 0o644); err != nil {
		t.Fatalf("write app_migrate.go: %v", err)
	}

	res, err := discoverMigrators(projDir, []string{"./..."})
	if err != nil {
		t.Fatalf("discoverMigrators: %v", err)
	}

	gotFuncs := make([]string, len(res.Migrators))
	for i, m := range res.Migrators {
		gotFuncs[i] = m.ImportPath + "." + m.FuncName
	}
	wantFuncs := []string{
		"example.com/disc/schema.Migrate",
		"example.com/disc/schema.Migrate2FA",
		"example.com/disc/schema.MigrateAliased",
		"example.com/disc/schema.MigrateDot",
		"example.com/disc/schema.MigrateUsers",
		"example.com/disc/schema.Migrate_audit_logs",
	}
	if !slices.Equal(gotFuncs, wantFuncs) {
		t.Fatalf("discovered migrators =\n  %v\nwant:\n  %v", gotFuncs, wantFuncs)
	}

	joinedWarnings := strings.Join(res.Warnings, "\n")
	wantWarnings := []string{
		"unexported migrator example.com/disc/schema.migrateUnexported",
		"skipping example.com/disc/schema.MigrateBadSig",
		"skipping example.com/disc/schema.MigrateBadReturn",
		"skipping generic migrator example.com/disc/schema.MigrateGeneric",
		"skipping example.com/disc/cmd/app.MigrateInMain in package main",
	}
	for _, w := range wantWarnings {
		if !strings.Contains(joinedWarnings, w) {
			t.Errorf("missing warning %q\nall warnings:\n%s", w, joinedWarnings)
		}
	}
	for _, silent := range []string{"addTimestamps", "Migrated", "migrateNonMkitHelper", "MigrateFromPlainMigrateGo", "MigrateFromPlainFile"} {
		if strings.Contains(joinedWarnings, silent) {
			t.Errorf("unexpected warning mentioning %q:\n%s", silent, joinedWarnings)
		}
	}
}
