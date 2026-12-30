// Package sqlite implements the SQLite 3.35+ [mkit.Dialect] (offline SQL
// rendering) and [mkit.Provider] (live execution and applied-migration
// persistence over a standard [*database/sql.DB]).
//
// Importing this package registers the offline dialect under "sqlite" (and
// alias "sqlite3") with [mkit.RegisterDialect] so it can be resolved via
// [mkit.DialectByName] or [mkit.DialectFromDSN]. Callers wiring [mkit.NewRunner]
// construct a live provider with [NewProvider]:
//
//	import (
//		"github.com/is-adjekofori/mkit"
//		"github.com/is-adjekofori/mkit/dialect/sqlite"
//	)
//
//	provider, err := sqlite.NewProvider(db)
//	if err != nil {
//		return err
//	}
//	runner, err := mkit.NewRunner(provider, "./migrations")
package sqlite

import (
	"fmt"
	"slices"
	"strings"

	"github.com/is-adjekofori/mkit"
)

type dialect struct{}

var instance mkit.Dialect = dialect{}

func init() {
	_ = mkit.RegisterDialect(instance, "sqlite3")
}

// New returns the SQLite 3.35+ [mkit.Dialect] implementation.
//
// Type and constraint conventions:
//   - Identifiers are always double-quoted (`"ident"`).
//   - String columns (bounded or unbounded) map to `TEXT` so MaxLen edits do
//     not trigger unnecessary table rebuilds; Int and Int64 map to `INTEGER`,
//     Float64 maps to `REAL`, Decimal maps to `NUMERIC`, Bool maps to `INTEGER`,
//     DateTime/Date/UUID/JSON/Enum map to `TEXT`, and Bytes maps to `BLOB`.
//   - Auto-incrementing single-column integer primary keys render inline as
//     `INTEGER PRIMARY KEY AUTOINCREMENT`; because SQLite has no strict
//     identity mode that blocks explicit inserts, AutoIncrementStrict is
//     accepted and ignored.
//   - Enum columns render as `TEXT` with a named `CHECK` constraint.
//   - Schema changes that SQLite's ALTER TABLE cannot apply in place (column
//     alterations, primary key/unique/check/foreign key changes, and restricted
//     column additions or drops) are rendered using SQLite's standard temporary
//     table rebuild sequence (create new table, copy surviving rows, drop old
//     table, rename new table, recreate indexes).
//   - RenderUp and RenderDown return individual SQL statements without wrapping
//     `BEGIN`/`COMMIT` transactions or `PRAGMA` statements.
func New() mkit.Dialect {
	return instance
}

func (dialect) Name() string {
	return "sqlite"
}

func (dialect) quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func (dialect) columnTypeSQL(col *mkit.Column) (string, error) {
	if col == nil {
		return "", fmt.Errorf("%w: nil column", mkit.ErrInvalidOperation)
	}
	switch col.Type {
	case mkit.TypeString:
		if col.MaxLen < 0 {
			return "", fmt.Errorf("%w: column %q: max_len must be positive", mkit.ErrInvalidOperation, col.Name)
		}
		return "TEXT", nil
	case mkit.TypeInt, mkit.TypeInt64:
		return "INTEGER", nil
	case mkit.TypeFloat64:
		return "REAL", nil
	case mkit.TypeDecimal:
		if col.Precision <= 0 || col.Scale < 0 || col.Scale > col.Precision {
			return "", fmt.Errorf("%w: column %q: invalid decimal precision/scale (%d, %d)", mkit.ErrInvalidOperation, col.Name, col.Precision, col.Scale)
		}
		return "NUMERIC", nil
	case mkit.TypeBool:
		return "INTEGER", nil
	case mkit.TypeDateTime, mkit.TypeDate, mkit.TypeUUID, mkit.TypeJSON, mkit.TypeEnum:
		return "TEXT", nil
	case mkit.TypeBytes:
		return "BLOB", nil
	case mkit.TypeCustom:
		raw := strings.TrimSpace(col.RawType)
		if raw == "" {
			return "", fmt.Errorf("%w: column %q: custom column requires non-empty raw_type", mkit.ErrInvalidOperation, col.Name)
		}
		return raw, nil
	default:
		return "", fmt.Errorf("%w: column %q: unsupported column type %q", mkit.ErrInvalidOperation, col.Name, col.Type)
	}
}

func (d dialect) RenderUp(cl *mkit.Changelog, prev *mkit.Schema) ([]string, error) {
	stmts, _, err := d.renderUpWithMeta(cl, prev)
	return stmts, err
}

func (d dialect) RenderDown(cl *mkit.Changelog, prev *mkit.Schema) ([]string, error) {
	stmts, _, err := d.renderDownWithMeta(cl, prev)
	return stmts, err
}

func (d dialect) renderUpWithMeta(cl *mkit.Changelog, prev *mkit.Schema) ([]string, bool, error) {
	steps, err := mkit.StepChangelog(cl, prev)
	if err != nil {
		return nil, false, err
	}

	// Validate final table rules (such as AUTOINCREMENT placement) against the
	// post-changelog schema so valid multi-step Diff transitions (e.g.,
	// DropPrimaryKey -> AlterColumn -> SetPrimaryKey) succeed cleanly while
	// invalid final schemas are rejected loudly.
	if len(steps) > 0 {
		if err := validateSchemaSpecialRules(steps[len(steps)-1].After); err != nil {
			return nil, false, err
		}
	}

	var stmts []string
	hasRebuild := false
	for _, s := range steps {
		rendered, rebuilt, err := d.renderUpStep(s)
		if err != nil {
			return nil, false, err
		}
		if rebuilt {
			hasRebuild = true
		}
		stmts = append(stmts, rendered...)
	}
	return stmts, hasRebuild, nil
}

func (d dialect) renderDownWithMeta(cl *mkit.Changelog, prev *mkit.Schema) ([]string, bool, error) {
	steps, err := mkit.StepChangelog(cl, prev)
	if err != nil {
		return nil, false, err
	}

	if len(steps) > 0 {
		if err := validateSchemaSpecialRules(steps[0].Before); err != nil {
			return nil, false, err
		}
	}

	var stmts []string
	hasRebuild := false
	for i := len(steps) - 1; i >= 0; i-- {
		rendered, rebuilt, err := d.renderDownStep(steps[i])
		if err != nil {
			return nil, false, err
		}
		if rebuilt {
			hasRebuild = true
		}
		stmts = append(stmts, rendered...)
	}
	return stmts, hasRebuild, nil
}

// ---------- deterministic SQLite constraint names ----------

func pkName(table string) string {
	return "pk_" + table
}

func colUniqueName(table, col string) string {
	return fmt.Sprintf("uq_%s_%s", table, col)
}

func colCheckName(table, col string) string {
	return fmt.Sprintf("chk_%s_%s", table, col)
}

func enumCheckName(table, col string) string {
	return fmt.Sprintf("chk_%s_%s_enum", table, col)
}

func quoteLiteral(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

func (d dialect) quoteIdentList(idents []string) string {
	quoted := make([]string, len(idents))
	for i, id := range idents {
		quoted[i] = d.quoteIdent(id)
	}
	return strings.Join(quoted, ", ")
}

func (d dialect) enumCheckExpr(colName string, values []string) string {
	lits := make([]string, len(values))
	for i, v := range values {
		lits[i] = quoteLiteral(v)
	}
	return fmt.Sprintf("%s IN (%s)", d.quoteIdent(colName), strings.Join(lits, ", "))
}

// ---------- upward rendering ----------

func (d dialect) renderUpStep(s mkit.Step) ([]string, bool, error) {
	op := s.Operation
	switch op.Type {
	case mkit.OpCreateTable:
		tbl := s.After.Table(op.TableDef.Name)
		stmts, err := d.renderCreateTable(tbl, tbl.Name)
		return stmts, false, err

	case mkit.OpDropTable:
		return []string{fmt.Sprintf("DROP TABLE %s;", d.quoteIdent(op.Table))}, false, nil

	case mkit.OpRenameTable:
		return []string{fmt.Sprintf("ALTER TABLE %s RENAME TO %s;", d.quoteIdent(op.From), d.quoteIdent(op.To))}, false, nil

	case mkit.OpAddColumn:
		beforeTbl := s.Before.Table(op.Table)
		afterTbl := s.After.Table(op.Table)
		col := afterTbl.Column(op.Column.Name)
		if err := validateTableIntermediateRules(afterTbl); err != nil {
			return nil, false, err
		}
		if canAddColumnNatively(col) {
			def, err := d.renderColumnDef(op.Table, col, false)
			if err != nil {
				return nil, false, err
			}
			return []string{fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", d.quoteIdent(op.Table), def)}, false, nil
		}
		stmts, err := d.renderRebuildTable(s.Before, beforeTbl, afterTbl, fmt.Sprintf("add column %q", col.Name))
		return stmts, true, err

	case mkit.OpDropColumn:
		beforeTbl := s.Before.Table(op.Table)
		afterTbl := s.After.Table(op.Table)
		beforeCol := beforeTbl.Column(op.ColumnName)
		if canDropColumnNatively(beforeTbl, beforeCol) {
			return []string{fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", d.quoteIdent(op.Table), d.quoteIdent(op.ColumnName))}, false, nil
		}
		stmts, err := d.renderRebuildTable(s.Before, beforeTbl, afterTbl, fmt.Sprintf("drop column %q", op.ColumnName))
		return stmts, true, err

	case mkit.OpRenameColumn:
		return []string{fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;", d.quoteIdent(op.Table), d.quoteIdent(op.From), d.quoteIdent(op.To))}, false, nil

	case mkit.OpAlterColumn:
		beforeTbl := s.Before.Table(op.Table)
		afterTbl := s.After.Table(op.Table)
		return d.renderAlterColumn(s.Before, beforeTbl, afterTbl, op.Column.Name)

	case mkit.OpDropPrimaryKey:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), "drop primary key")
		return stmts, true, err

	case mkit.OpSetPrimaryKey:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), "set primary key")
		return stmts, true, err

	case mkit.OpAddUnique:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), fmt.Sprintf("add unique constraint %q", op.Unique.Name))
		return stmts, true, err

	case mkit.OpDropUnique:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), fmt.Sprintf("drop unique constraint %q", op.Name))
		return stmts, true, err

	case mkit.OpAddCheck:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), fmt.Sprintf("add check constraint %q", op.Check.Name))
		return stmts, true, err

	case mkit.OpDropCheck:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), fmt.Sprintf("drop check constraint %q", op.Name))
		return stmts, true, err

	case mkit.OpAddForeignKey:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), fmt.Sprintf("add foreign key %q", op.ForeignKey.Name))
		return stmts, true, err

	case mkit.OpDropForeignKey:
		stmts, err := d.renderRebuildTable(s.Before, s.Before.Table(op.Table), s.After.Table(op.Table), fmt.Sprintf("drop foreign key %q", op.Name))
		return stmts, true, err

	case mkit.OpCreateIndex:
		ix := findIndex(s.After.Table(op.Table), op.Index.Name)
		stmt, err := d.renderCreateIndex(op.Table, ix)
		if err != nil {
			return nil, false, err
		}
		return []string{stmt}, false, nil

	case mkit.OpDropIndex:
		return []string{fmt.Sprintf("DROP INDEX %s;", d.quoteIdent(op.Name))}, false, nil

	case mkit.OpRawSQL:
		if err := d.checkRawSQLDialect(op.Dialect); err != nil {
			return nil, false, err
		}
		stmts := make([]string, 0, len(op.Up))
		for _, raw := range op.Up {
			stmts = append(stmts, strings.TrimSpace(raw))
		}
		return stmts, false, nil

	default:
		return nil, false, fmt.Errorf("%w: unsupported operation type %q", mkit.ErrInvalidOperation, op.Type)
	}
}

// ---------- downward (inferred rollback) rendering ----------

func (d dialect) renderDownStep(s mkit.Step) ([]string, bool, error) {
	op := s.Operation
	switch op.Type {
	case mkit.OpCreateTable:
		return []string{fmt.Sprintf("DROP TABLE %s;", d.quoteIdent(op.TableDef.Name))}, false, nil

	case mkit.OpDropTable:
		beforeTbl := s.Before.Table(op.Table)
		stmts, err := d.renderCreateTable(beforeTbl, beforeTbl.Name)
		if err != nil {
			return nil, false, err
		}
		if len(stmts) > 0 {
			stmts[0] = fmt.Sprintf("-- WARNING: rolling back dropped table %q restores the schema but not previously deleted data\n%s",
				beforeTbl.Name, stmts[0])
		}
		return stmts, false, nil

	case mkit.OpRenameTable:
		return []string{fmt.Sprintf("ALTER TABLE %s RENAME TO %s;", d.quoteIdent(op.To), d.quoteIdent(op.From))}, false, nil

	case mkit.OpAddColumn:
		afterTbl := s.After.Table(op.Table)
		beforeTbl := s.Before.Table(op.Table)
		afterCol := afterTbl.Column(op.Column.Name)
		if canDropColumnNatively(afterTbl, afterCol) {
			return []string{fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", d.quoteIdent(op.Table), d.quoteIdent(op.Column.Name))}, false, nil
		}
		stmts, err := d.renderRebuildTable(s.After, afterTbl, beforeTbl, fmt.Sprintf("rollback add column %q", op.Column.Name))
		return stmts, true, err

	case mkit.OpDropColumn:
		afterTbl := s.After.Table(op.Table)
		beforeTbl := s.Before.Table(op.Table)
		beforeCol := beforeTbl.Column(op.ColumnName)
		warning := fmt.Sprintf("-- WARNING: rolling back dropped column %q.%q restores the schema but not previously deleted data",
			op.Table, beforeCol.Name)
		if err := validateTableIntermediateRules(beforeTbl); err != nil {
			return nil, false, err
		}
		if canAddColumnNatively(beforeCol) {
			def, err := d.renderColumnDef(op.Table, beforeCol, false)
			if err != nil {
				return nil, false, err
			}
			return []string{fmt.Sprintf("%s\nALTER TABLE %s ADD COLUMN %s;", warning, d.quoteIdent(op.Table), def)}, false, nil
		}
		stmts, err := d.renderRebuildTable(s.After, afterTbl, beforeTbl, fmt.Sprintf("rollback drop column %q", beforeCol.Name))
		if err != nil {
			return nil, false, err
		}
		if len(stmts) > 0 {
			stmts[0] = warning + "\n" + stmts[0]
		}
		return stmts, true, nil

	case mkit.OpRenameColumn:
		return []string{fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;", d.quoteIdent(op.Table), d.quoteIdent(op.To), d.quoteIdent(op.From))}, false, nil

	case mkit.OpAlterColumn:
		afterTbl := s.After.Table(op.Table)
		beforeTbl := s.Before.Table(op.Table)
		return d.renderAlterColumn(s.After, afterTbl, beforeTbl, op.Column.Name)

	case mkit.OpDropPrimaryKey:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), "restore primary key")
		return stmts, true, err

	case mkit.OpSetPrimaryKey:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), "rollback primary key")
		return stmts, true, err

	case mkit.OpAddUnique:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), fmt.Sprintf("drop unique constraint %q", op.Unique.Name))
		return stmts, true, err

	case mkit.OpDropUnique:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), fmt.Sprintf("restore unique constraint %q", op.Name))
		return stmts, true, err

	case mkit.OpAddCheck:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), fmt.Sprintf("drop check constraint %q", op.Check.Name))
		return stmts, true, err

	case mkit.OpDropCheck:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), fmt.Sprintf("restore check constraint %q", op.Name))
		return stmts, true, err

	case mkit.OpAddForeignKey:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), fmt.Sprintf("drop foreign key %q", op.ForeignKey.Name))
		return stmts, true, err

	case mkit.OpDropForeignKey:
		stmts, err := d.renderRebuildTable(s.After, s.After.Table(op.Table), s.Before.Table(op.Table), fmt.Sprintf("restore foreign key %q", op.Name))
		return stmts, true, err

	case mkit.OpCreateIndex:
		return []string{fmt.Sprintf("DROP INDEX %s;", d.quoteIdent(op.Index.Name))}, false, nil

	case mkit.OpDropIndex:
		ix := findIndex(s.Before.Table(op.Table), op.Name)
		stmt, err := d.renderCreateIndex(op.Table, ix)
		if err != nil {
			return nil, false, err
		}
		return []string{stmt}, false, nil

	case mkit.OpRawSQL:
		if err := d.checkRawSQLDialect(op.Dialect); err != nil {
			return nil, false, err
		}
		if op.Down == nil {
			return nil, false, fmt.Errorf("%w: raw_sql operation has no down statements (set down: [] for an explicit no-op)", mkit.ErrIrreversibleMigration)
		}
		if len(op.Down) == 0 {
			return nil, false, nil
		}
		stmts := make([]string, 0, len(op.Down))
		for _, raw := range op.Down {
			stmts = append(stmts, strings.TrimSpace(raw))
		}
		return stmts, false, nil

	default:
		return nil, false, fmt.Errorf("%w: unsupported operation type %q", mkit.ErrInvalidOperation, op.Type)
	}
}

func (d dialect) checkRawSQLDialect(target string) error {
	trimmed := strings.ToLower(strings.TrimSpace(target))
	if trimmed == "" || trimmed == "sqlite" || trimmed == "sqlite3" {
		return nil
	}
	return fmt.Errorf("%w: raw_sql operation targets dialect %q, cannot render with %q", mkit.ErrInvalidOperation, target, d.Name())
}

// ---------- DDL builders ----------

func hasInlinePKAutoInc(tbl *mkit.Table) (string, bool) {
	if tbl == nil || len(tbl.PrimaryKey) != 1 {
		return "", false
	}
	col := tbl.Column(tbl.PrimaryKey[0])
	if col != nil && col.AutoIncrement {
		return col.Name, true
	}
	return "", false
}

func validateSchemaSpecialRules(schema *mkit.Schema) error {
	if schema == nil {
		return nil
	}
	for _, tbl := range schema.Tables {
		if err := validateTableSpecialRules(tbl); err != nil {
			return err
		}
	}
	return nil
}

func validateTableSpecialRules(tbl *mkit.Table) error {
	if err := validateTableIntermediateRules(tbl); err != nil {
		return err
	}
	if tbl == nil {
		return nil
	}
	for _, col := range tbl.Columns {
		if col.AutoIncrement {
			if len(tbl.PrimaryKey) != 1 || tbl.PrimaryKey[0] != col.Name {
				return fmt.Errorf("%w: table %q, column %q: sqlite only supports AUTOINCREMENT on a single-column INTEGER PRIMARY KEY", mkit.ErrInvalidOperation, tbl.Name, col.Name)
			}
		}
	}
	return nil
}

func validateTableIntermediateRules(tbl *mkit.Table) error {
	if tbl == nil {
		return nil
	}
	for _, col := range tbl.Columns {
		if _, err := validateColumnGen(tbl.Name, col); err != nil {
			return err
		}
		if col.Generated != nil && slices.Contains(tbl.PrimaryKey, col.Name) {
			return fmt.Errorf("%w: table %q, column %q: sqlite does not allow generated columns in a PRIMARY KEY", mkit.ErrInvalidOperation, tbl.Name, col.Name)
		}
	}
	return nil
}

// renderCreateTableBody renders the CREATE TABLE statement for tbl under
// createAsName while naming constraints after tbl.Name (so temporary rebuild
// tables preserve deterministic final constraint names after RENAME TO).
func (d dialect) renderCreateTableBody(tbl *mkit.Table, createAsName string) (string, error) {
	if err := validateTableIntermediateRules(tbl); err != nil {
		return "", err
	}

	inlinePKCol, hasInlinePK := hasInlinePKAutoInc(tbl)
	items := make([]string, 0, len(tbl.Columns)+1+len(tbl.Uniques)+len(tbl.Checks)+len(tbl.ForeignKeys))
	for _, col := range tbl.Columns {
		def, err := d.renderColumnDef(tbl.Name, col, hasInlinePK && col.Name == inlinePKCol)
		if err != nil {
			return "", err
		}
		items = append(items, "    "+def)
	}
	if len(tbl.PrimaryKey) > 0 && !hasInlinePK {
		items = append(items, fmt.Sprintf("    CONSTRAINT %s PRIMARY KEY (%s)",
			d.quoteIdent(pkName(tbl.Name)), d.quoteIdentList(tbl.PrimaryKey)))
	}
	for _, u := range tbl.Uniques {
		items = append(items, fmt.Sprintf("    CONSTRAINT %s UNIQUE (%s)",
			d.quoteIdent(u.Name), d.quoteIdentList(u.Columns)))
	}
	for _, c := range tbl.Checks {
		items = append(items, fmt.Sprintf("    CONSTRAINT %s CHECK (%s)",
			d.quoteIdent(c.Name), c.Expr))
	}
	for _, fk := range tbl.ForeignKeys {
		items = append(items, "    "+d.renderFKConstraint(fk))
	}

	return fmt.Sprintf("CREATE TABLE %s (\n%s\n);",
		d.quoteIdent(createAsName), strings.Join(items, ",\n")), nil
}

func (d dialect) renderCreateTable(tbl *mkit.Table, createAsName string) ([]string, error) {
	createStmt, err := d.renderCreateTableBody(tbl, createAsName)
	if err != nil {
		return nil, err
	}
	stmts := make([]string, 0, 1+len(tbl.Indexes))
	stmts = append(stmts, createStmt)
	for _, ix := range tbl.Indexes {
		stmt, err := d.renderCreateIndex(tbl.Name, ix)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, stmt)
	}
	return stmts, nil
}

func validateColumnGen(tableName string, col *mkit.Column) (*mkit.GeneratedColumn, error) {
	if col == nil {
		return nil, fmt.Errorf("%w: table %q: nil column", mkit.ErrInvalidOperation, tableName)
	}
	if col.AutoIncrementStrict && !col.AutoIncrement {
		return nil, fmt.Errorf("%w: table %q, column %q: AutoIncrementStrict requires AutoIncrement", mkit.ErrInvalidOperation, tableName, col.Name)
	}
	if col.AutoIncrement && col.Type != mkit.TypeInt && col.Type != mkit.TypeInt64 {
		return nil, fmt.Errorf("%w: table %q, column %q: AutoIncrement requires int or int64 type", mkit.ErrInvalidOperation, tableName, col.Name)
	}
	if col.AutoIncrement && col.Generated != nil {
		return nil, fmt.Errorf("%w: table %q, column %q: sqlite does not allow both AutoIncrement and Generated", mkit.ErrInvalidOperation, tableName, col.Name)
	}
	if (col.AutoIncrement || col.Generated != nil) && col.Default != "" {
		return nil, fmt.Errorf("%w: table %q, column %q: sqlite does not allow combining Default with AutoIncrement or Generated", mkit.ErrInvalidOperation, tableName, col.Name)
	}
	if col.Generated == nil {
		return nil, nil
	}
	expr := strings.TrimSpace(col.Generated.Expr)
	switch col.Generated.Kind {
	case mkit.GeneratedStored, mkit.GeneratedVirtual:
		if expr == "" {
			return nil, fmt.Errorf("%w: table %q, column %q: generated %s column requires a non-empty expression", mkit.ErrInvalidOperation, tableName, col.Name, col.Generated.Kind)
		}
		return &mkit.GeneratedColumn{Kind: col.Generated.Kind, Expr: expr}, nil
	default:
		return nil, fmt.Errorf("%w: table %q, column %q: unsupported generated kind %q", mkit.ErrInvalidOperation, tableName, col.Name, col.Generated.Kind)
	}
}

func exprStorageClause(kind mkit.GeneratedKind) string {
	if kind == mkit.GeneratedVirtual {
		return "VIRTUAL"
	}
	return "STORED"
}

func (d dialect) renderColumnDef(tableName string, col *mkit.Column, inlinePKAutoInc bool) (string, error) {
	gen, err := validateColumnGen(tableName, col)
	if err != nil {
		return "", err
	}
	typeSQL, err := d.columnTypeSQL(col)
	if err != nil {
		return "", err
	}

	parts := []string{d.quoteIdent(col.Name), typeSQL}
	if inlinePKAutoInc {
		parts = append(parts, "PRIMARY KEY AUTOINCREMENT")
	} else if gen != nil {
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", gen.Expr, exprStorageClause(gen.Kind)))
	}
	if col.NotNull && !inlinePKAutoInc {
		parts = append(parts, "NOT NULL")
	}
	if col.Default != "" {
		parts = append(parts, "DEFAULT "+col.Default)
	}
	if col.Unique {
		parts = append(parts, fmt.Sprintf("CONSTRAINT %s UNIQUE", d.quoteIdent(colUniqueName(tableName, col.Name))))
	}
	if col.Type == mkit.TypeEnum {
		parts = append(parts, fmt.Sprintf("CONSTRAINT %s CHECK (%s)",
			d.quoteIdent(enumCheckName(tableName, col.Name)),
			d.enumCheckExpr(col.Name, col.EnumValues)))
	}
	if col.Check != "" {
		parts = append(parts, fmt.Sprintf("CONSTRAINT %s CHECK (%s)",
			d.quoteIdent(colCheckName(tableName, col.Name)), col.Check))
	}
	return strings.Join(parts, " "), nil
}

func (d dialect) renderAlterColumn(beforeSchema *mkit.Schema, fromTbl, toTbl *mkit.Table, colName string) ([]string, bool, error) {
	oldCol := fromTbl.Column(colName)
	newCol := toTbl.Column(colName)
	if err := validateTableIntermediateRules(fromTbl); err != nil {
		return nil, false, err
	}
	if err := validateTableIntermediateRules(toTbl); err != nil {
		return nil, false, err
	}

	oldInlinePKCol, oldHasInlinePK := hasInlinePKAutoInc(fromTbl)
	newInlinePKCol, newHasInlinePK := hasInlinePKAutoInc(toTbl)

	oldDef, err := d.renderColumnDef(fromTbl.Name, oldCol, oldHasInlinePK && oldCol.Name == oldInlinePKCol)
	if err != nil {
		return nil, false, err
	}
	newDef, err := d.renderColumnDef(toTbl.Name, newCol, newHasInlinePK && newCol.Name == newInlinePKCol)
	if err != nil {
		return nil, false, err
	}
	if oldDef == newDef {
		return nil, false, nil
	}

	stmts, err := d.renderRebuildTable(beforeSchema, fromTbl, toTbl, fmt.Sprintf("alter column %q", colName))
	return stmts, true, err
}

func (d dialect) renderRebuildTable(beforeSchema *mkit.Schema, fromTbl, toTbl *mkit.Table, reason string) ([]string, error) {
	tempName := chooseTempTableName(beforeSchema, toTbl.Name)
	createTempStmt, err := d.renderCreateTableBody(toTbl, tempName)
	if err != nil {
		return nil, err
	}

	// Copy surviving columns present in both tables whose target definition is
	// not generated (SQLite automatically computes generated columns on insert).
	var copyCols []string
	for _, dstCol := range toTbl.Columns {
		if dstCol.Generated != nil {
			continue
		}
		if fromTbl.Column(dstCol.Name) != nil {
			copyCols = append(copyCols, dstCol.Name)
		}
	}

	tblQ := d.quoteIdent(toTbl.Name)
	tempQ := d.quoteIdent(tempName)

	stmts := make([]string, 0, 4+len(toTbl.Indexes))
	stmts = append(stmts, fmt.Sprintf("-- NOTE: SQLite table rebuild for %q (%s)\n%s", toTbl.Name, reason, createTempStmt))
	if len(copyCols) > 0 {
		colList := d.quoteIdentList(copyCols)
		stmts = append(stmts, fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM %s;", tempQ, colList, colList, tblQ))
	}
	stmts = append(stmts,
		fmt.Sprintf("DROP TABLE %s;", tblQ),
		fmt.Sprintf("ALTER TABLE %s RENAME TO %s;", tempQ, tblQ),
	)
	for _, ix := range toTbl.Indexes {
		stmt, err := d.renderCreateIndex(toTbl.Name, ix)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, stmt)
	}
	return stmts, nil
}

func chooseTempTableName(schema *mkit.Schema, base string) string {
	candidate := "__mkit_new_" + base
	if schema == nil || schema.Table(candidate) == nil {
		return candidate
	}
	for i := 1; ; i++ {
		next := fmt.Sprintf("__mkit_new_%s_%d", base, i)
		if schema.Table(next) == nil {
			return next
		}
	}
}

func canAddColumnNatively(col *mkit.Column) bool {
	if col == nil {
		return false
	}
	if col.PrimaryKey || col.Unique || col.AutoIncrement {
		return false
	}
	if col.Generated != nil && col.Generated.Kind == mkit.GeneratedStored {
		return false
	}
	if col.Default != "" && isNonConstantSQLiteDefault(col.Default) {
		return false
	}
	if col.NotNull && col.Generated == nil {
		trimmed := strings.TrimSpace(col.Default)
		if trimmed == "" || strings.EqualFold(trimmed, "NULL") {
			return false
		}
	}
	return true
}

func isNonConstantSQLiteDefault(def string) bool {
	trimmed := strings.TrimSpace(def)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "(") {
		return true
	}
	switch strings.ToUpper(trimmed) {
	case "CURRENT_TIME", "CURRENT_DATE", "CURRENT_TIMESTAMP":
		return true
	}
	return false
}

func canDropColumnNatively(beforeTbl *mkit.Table, col *mkit.Column) bool {
	if beforeTbl == nil || col == nil {
		return false
	}
	if col.PrimaryKey || col.Unique || col.Check != "" || col.Type == mkit.TypeEnum {
		return false
	}
	for _, c := range beforeTbl.Checks {
		if exprMentionsIdentifier(c.Expr, col.Name) {
			return false
		}
	}
	for _, other := range beforeTbl.Columns {
		if other.Name == col.Name {
			continue
		}
		if other.Generated != nil && exprMentionsIdentifier(other.Generated.Expr, col.Name) {
			return false
		}
	}
	for _, ix := range beforeTbl.Indexes {
		if exprMentionsIdentifier(ix.Where, col.Name) {
			return false
		}
		for _, k := range ix.Keys {
			if exprMentionsIdentifier(k.Expr, col.Name) {
				return false
			}
		}
	}
	return true
}

// exprMentionsIdentifier reports whether expr contains ident as a SQL
// identifier token (quoted or unquoted, case-insensitive), ignoring single-
// quoted string literals.
func exprMentionsIdentifier(expr, ident string) bool {
	if strings.TrimSpace(expr) == "" || ident == "" {
		return false
	}
	for i := 0; i < len(expr); {
		ch := expr[i]
		if ch == '\'' {
			// Skip single-quoted string literal ('' escapes a literal quote).
			i++
			for i < len(expr) {
				if expr[i] == '\'' {
					if i+1 < len(expr) && expr[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if ch == '"' {
			// Double-quoted identifier ("" escapes a literal quote).
			i++
			var b strings.Builder
			for i < len(expr) {
				if expr[i] == '"' {
					if i+1 < len(expr) && expr[i+1] == '"' {
						b.WriteByte('"')
						i += 2
						continue
					}
					i++
					break
				}
				b.WriteByte(expr[i])
				i++
			}
			if strings.EqualFold(b.String(), ident) {
				return true
			}
			continue
		}
		if isIdentStart(ch) {
			start := i
			i++
			for i < len(expr) && isIdentPart(expr[i]) {
				i++
			}
			if strings.EqualFold(expr[start:i], ident) {
				return true
			}
			continue
		}
		i++
	}
	return false
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func (d dialect) renderFKConstraint(fk *mkit.ForeignKey) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
		d.quoteIdent(fk.Name),
		d.quoteIdent(fk.Column),
		d.quoteIdent(fk.RefTable),
		d.quoteIdent(fk.RefColumn),
	)
	if fk.OnDelete != "" {
		fmt.Fprintf(&b, " ON DELETE %s", fk.OnDelete)
	}
	if fk.OnUpdate != "" {
		fmt.Fprintf(&b, " ON UPDATE %s", fk.OnUpdate)
	}
	return b.String()
}

func (d dialect) renderCreateIndex(tableName string, ix *mkit.Index) (string, error) {
	if ix == nil {
		return "", fmt.Errorf("%w: table %q: nil index", mkit.ErrInvalidOperation, tableName)
	}
	if len(ix.Columns) > 0 && len(ix.Keys) > 0 {
		return "", fmt.Errorf("%w: table %q, index %q: cannot specify both columns and keys", mkit.ErrInvalidOperation, tableName, ix.Name)
	}

	var keys []mkit.IndexKey
	if len(ix.Keys) > 0 {
		keys = ix.Keys
	} else {
		keys = make([]mkit.IndexKey, len(ix.Columns))
		for i, c := range ix.Columns {
			keys[i] = mkit.IndexKey{Column: c}
		}
	}
	if len(keys) == 0 {
		return "", fmt.Errorf("%w: table %q, index %q: index requires at least one column or expression", mkit.ErrInvalidOperation, tableName, ix.Name)
	}

	if len(ix.Include) > 0 {
		return "", fmt.Errorf("%w: table %q, index %q: sqlite does not support INCLUDE columns on indexes", mkit.ErrInvalidOperation, tableName, ix.Name)
	}
	if ix.NullsNotDistinct {
		return "", fmt.Errorf("%w: table %q, index %q: sqlite does not support NULLS NOT DISTINCT indexes", mkit.ErrInvalidOperation, tableName, ix.Name)
	}

	method := mkit.IndexMethod(strings.ToLower(strings.TrimSpace(string(ix.Method))))
	switch method {
	case "", mkit.IndexBTree:
	default:
		return "", fmt.Errorf("%w: table %q, index %q: sqlite does not support index access method %q (only default/btree is supported)", mkit.ErrInvalidOperation, tableName, ix.Name, ix.Method)
	}

	renderedKeys := make([]string, len(keys))
	for i, k := range keys {
		col := strings.TrimSpace(k.Column)
		expr := strings.TrimSpace(k.Expr)
		order := mkit.SortOrder(strings.ToLower(strings.TrimSpace(string(k.Order))))
		nulls := mkit.NullsOrder(strings.ToLower(strings.TrimSpace(string(k.Nulls))))
		opClass := strings.TrimSpace(k.OpClass)

		if (col == "" && expr == "") || (col != "" && expr != "") {
			return "", fmt.Errorf("%w: table %q, index %q: key #%d must specify either column or expr", mkit.ErrInvalidOperation, tableName, ix.Name, i)
		}
		if nulls != "" {
			return "", fmt.Errorf("%w: table %q, index %q: sqlite does not support NULLS FIRST / NULLS LAST in CREATE INDEX", mkit.ErrInvalidOperation, tableName, ix.Name)
		}
		if opClass != "" {
			return "", fmt.Errorf("%w: table %q, index %q: sqlite does not support index operator classes (%q)", mkit.ErrInvalidOperation, tableName, ix.Name, opClass)
		}

		var kb strings.Builder
		if col != "" {
			kb.WriteString(d.quoteIdent(col))
		} else {
			fmt.Fprintf(&kb, "(%s)", expr)
		}
		switch order {
		case "":
		case mkit.SortAsc:
			kb.WriteString(" ASC")
		case mkit.SortDesc:
			kb.WriteString(" DESC")
		default:
			return "", fmt.Errorf("%w: table %q, index %q: invalid sort order %q", mkit.ErrInvalidOperation, tableName, ix.Name, k.Order)
		}
		renderedKeys[i] = kb.String()
	}

	var b strings.Builder
	if ix.Unique {
		b.WriteString("CREATE UNIQUE INDEX ")
	} else {
		b.WriteString("CREATE INDEX ")
	}
	fmt.Fprintf(&b, "%s ON %s (%s)", d.quoteIdent(ix.Name), d.quoteIdent(tableName), strings.Join(renderedKeys, ", "))
	if where := strings.TrimSpace(ix.Where); where != "" {
		fmt.Fprintf(&b, " WHERE %s", where)
	}
	b.WriteByte(';')
	return b.String(), nil
}

// ---------- lookup helpers ----------

func findIndex(tbl *mkit.Table, name string) *mkit.Index {
	for _, ix := range tbl.Indexes {
		if ix.Name == name {
			return ix
		}
	}
	return nil
}
