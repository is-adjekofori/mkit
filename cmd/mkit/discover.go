package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const mkitImportPath = "github.com/is-adjekofori/mkit"

// DiscoveredMigrator identifies an exported Migrate* function matching
// mkit.Migrator (func(*mkit.TableBuilder)) discovered in a *_migrate.go file.
type DiscoveredMigrator struct {
	ImportPath string
	FuncName   string
}

// DiscoverResult holds the project's module root, discovered migrator
// functions, and any non-fatal warnings (such as unexported migrate* functions,
// malformed Migrate* signatures, or migrators in package main).
type DiscoverResult struct {
	ModuleDir string
	Migrators []DiscoveredMigrator
	Warnings  []string
}

type goListPackage struct {
	Dir        string   `json:"Dir"`
	ImportPath string   `json:"ImportPath"`
	Name       string   `json:"Name"`
	GoFiles    []string `json:"GoFiles"`
}

func discoverMigrators(workDir string, patterns []string) (*DiscoverResult, error) {
	if len(patterns) == 0 {
		patterns = []string{"."}
	}

	modDir, err := findModuleDir(workDir)
	if err != nil {
		return nil, err
	}

	pkgs, err := listPackages(workDir, patterns)
	if err != nil {
		return nil, err
	}

	res := &DiscoverResult{ModuleDir: modDir}
	seen := make(map[string]struct{})

	for _, pkg := range pkgs {
		if len(pkg.GoFiles) == 0 {
			continue
		}
		migrators, warnings, err := scanPackage(pkg)
		if err != nil {
			return nil, err
		}
		res.Warnings = append(res.Warnings, warnings...)
		for _, m := range migrators {
			key := m.ImportPath + "." + m.FuncName
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			res.Migrators = append(res.Migrators, m)
		}
	}

	slices.SortFunc(res.Migrators, func(a, b DiscoveredMigrator) int {
		if c := strings.Compare(a.ImportPath, b.ImportPath); c != 0 {
			return c
		}
		return strings.Compare(a.FuncName, b.FuncName)
	})
	return res, nil
}

func findModuleDir(workDir string) (string, error) {
	cmd := exec.Command("go", "env", "GOMOD")
	cmd.Dir = workDir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("resolve go module root: %w", err)
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == "/dev/null" || gomod == "NUL" {
		return "", errors.New("no go.mod found in working directory or parent directories")
	}
	return filepath.Dir(gomod), nil
}

func listPackages(workDir string, patterns []string) ([]goListPackage, error) {
	args := append([]string{"list", "-json"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = workDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("go list failed: %s", msg)
		}
		return nil, fmt.Errorf("go list failed: %w", err)
	}

	dec := json.NewDecoder(&stdout)
	var pkgs []goListPackage
	for {
		var pkg goListPackage
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

func isMigrateFile(filename string) bool {
	return strings.HasSuffix(filename, "_migrate.go")
}

// isMigrateFuncName follows Go's testing.Test* naming rule: matches "Migrate"
// or "Migrate" followed by a non-lowercase rune (e.g., MigrateUsers,
// Migrate_users, Migrate2FA; excludes names like Migrated).
func isMigrateFuncName(name string) bool {
	if name == "Migrate" {
		return true
	}
	if !strings.HasPrefix(name, "Migrate") {
		return false
	}
	r, _ := utf8.DecodeRuneInString(name[len("Migrate"):])
	return !unicode.IsLower(r)
}

func isUnexportedMigrateFuncName(name string) bool {
	if name == "migrate" {
		return true
	}
	if !strings.HasPrefix(name, "migrate") {
		return false
	}
	r, _ := utf8.DecodeRuneInString(name[len("migrate"):])
	return !unicode.IsLower(r)
}

func scanPackage(pkg goListPackage) ([]DiscoveredMigrator, []string, error) {
	fset := token.NewFileSet()
	var migrators []DiscoveredMigrator
	var warnings []string

	for _, name := range pkg.GoFiles {
		if !isMigrateFile(name) {
			continue
		}
		fullPath := filepath.Join(pkg.Dir, name)
		af, err := parser.ParseFile(fset, fullPath, nil, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", fullPath, err)
		}

		aliases, dotImport := findMkitImportAliases(af)

		for _, decl := range af.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}

			fnName := fn.Name.Name
			if isMigrateFuncName(fnName) {
				if fn.Type.TypeParams != nil && len(fn.Type.TypeParams.List) > 0 {
					warnings = append(warnings, fmt.Sprintf("skipping generic migrator %s.%s: Migrate functions must not have type parameters", pkg.ImportPath, fnName))
					continue
				}
				if !hasMigrateSignature(fn, aliases, dotImport) {
					warnings = append(warnings, fmt.Sprintf("skipping %s.%s: Migrate functions must have signature func(*mkit.TableBuilder)", pkg.ImportPath, fnName))
					continue
				}
				if pkg.Name == "main" {
					warnings = append(warnings, fmt.Sprintf("skipping %s.%s in package main: migrators must live in an importable non-main package", pkg.ImportPath, fnName))
					continue
				}
				migrators = append(migrators, DiscoveredMigrator{
					ImportPath: pkg.ImportPath,
					FuncName:   fnName,
				})
				continue
			}

			if isUnexportedMigrateFuncName(fnName) && hasMigrateSignature(fn, aliases, dotImport) {
				warnings = append(warnings, fmt.Sprintf("skipping unexported migrator %s.%s: export as Migrate... so mkit can discover it", pkg.ImportPath, fnName))
			}
		}
	}

	return migrators, warnings, nil
}

func findMkitImportAliases(af *ast.File) (map[string]bool, bool) {
	aliases := make(map[string]bool)
	dotImport := false
	for _, imp := range af.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != mkitImportPath {
			continue
		}
		if imp.Name == nil {
			aliases["mkit"] = true
			continue
		}
		switch imp.Name.Name {
		case "_":
			continue
		case ".":
			dotImport = true
		default:
			aliases[imp.Name.Name] = true
		}
	}
	return aliases, dotImport
}

// hasMigrateSignature checks whether fn matches:
//
//	func(t *<mkit>.TableBuilder)
func hasMigrateSignature(fn *ast.FuncDecl, mkitAliases map[string]bool, dotImport bool) bool {
	if fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
		return false
	}
	if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	param := fn.Type.Params.List[0]
	// Reject multi-name parameter declarations like (a, b *mkit.TableBuilder).
	if len(param.Names) > 1 {
		return false
	}
	star, ok := param.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch x := star.X.(type) {
	case *ast.SelectorExpr:
		ident, ok := x.X.(*ast.Ident)
		return ok && mkitAliases[ident.Name] && x.Sel.Name == "TableBuilder"
	case *ast.Ident:
		return dotImport && x.Name == "TableBuilder"
	default:
		return false
	}
}
