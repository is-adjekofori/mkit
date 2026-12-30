// Package mysql implements the MySQL 8.0+ [mkit.Dialect] (offline SQL
// rendering) and [mkit.Provider] (live execution and applied-migration
// persistence over a standard [*database/sql.DB]).
//
// Importing this package registers the offline dialect under "mysql" with
// [mkit.RegisterDialect] so it can be resolved via [mkit.DialectByName] or
// [mkit.DialectFromDSN]. Callers wiring [mkit.NewRunner] construct a live
// provider with [NewProvider]:
//
//	import (
//		"github.com/is-adjekofori/mkit"
//		"github.com/is-adjekofori/mkit/dialect/mysql"
//	)
//
//	provider, err := mysql.NewProvider(db)
//	if err != nil {
//		return err
//	}
//	runner, err := mkit.NewRunner(provider, "./migrations")
package mysql

import (
	"fmt"
	"slices"
	"strings"

	"github.com/is-adjekofori/mkit"
)

type dialect struct{}

var instance mkit.Dialect = dialect{}

func init() {
	_ = mkit.RegisterDialect(instance)
}

// New returns the MySQL 8.0+ [mkit.Dialect] implementation.
//
// Type and constraint conventions:
//   - Identifiers are always backtick-quoted (`ident`).
//   - Auto-incrementing integer columns use `AUTO_INCREMENT`; because MySQL has
//     no strict identity mode that blocks explicit inserts, AutoIncrementStrict
//     is accepted and ignored.
//   - Enum columns render as `VARCHAR(255)` with a named `CHECK` constraint
//     (MySQL 8.0.16+) so values can be evolved without rebuilding ENUM lists.
//   - DateTime columns map to `DATETIME(6)`, UUID columns map to `CHAR(36)`,
//     Bytes columns map to `LONGBLOB`, and JSON columns map to `JSON`.
//   - Unbounded `TEXT`, `LONGBLOB`, and `JSON` columns are rejected in primary
//     keys, unique constraints, foreign keys, and plain index keys (set
//     `.MaxLen(n)` on string key columns or use `.Expr(...)` for JSON indexes).
//   - RenderUp and RenderDown return individual SQL statements without wrapping
//     `BEGIN`/`COMMIT` transactions.
func New() mkit.Dialect {
	return instance
}

func (dialect) Name() string {
	return "mysql"
}

func (dialect) quoteIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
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
		if col.MaxLen > 0 {
			return fmt.Sprintf("VARCHAR(%d)", col.MaxLen), nil
		}
		return "TEXT", nil
	case mkit.TypeInt:
		return "INT", nil
	case mkit.TypeInt64:
		return "BIGINT", nil
	case mkit.TypeFloat64:
		return "DOUBLE", nil
	case mkit.TypeDecimal:
		if col.Precision <= 0 || col.Scale < 0 || col.Scale > col.Precision {
			return "", fmt.Errorf("%w: column %q: invalid decimal precision/scale (%d, %d)", mkit.ErrInvalidOperation, col.Name, col.Precision, col.Scale)
		}
		return fmt.Sprintf("DECIMAL(%d, %d)", col.Precision, col.Scale), nil
	case mkit.TypeBool:
		return "BOOLEAN", nil
	case mkit.TypeDateTime:
		return "DATETIME(6)", nil
	case mkit.TypeDate:
		return "DATE", nil
	case mkit.TypeBytes:
		return "LONGBLOB", nil
	case mkit.TypeUUID:
		return "CHAR(36)", nil
	case mkit.TypeJSON:
		return "JSON", nil
	case mkit.TypeEnum:
		return "VARCHAR(255)", nil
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
	steps, err := mkit.StepChangelog(cl, prev)
	if err != nil {
		return nil, err
	}

	var stmts []string
	for _, s := range steps {
		rendered, err := d.renderUpStep(s)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, rendered...)
	}
	return stmts, nil
}

func (d dialect) RenderDown(cl *mkit.Changelog, prev *mkit.Schema) ([]string, error) {
	steps, err := mkit.StepChangelog(cl, prev)
	if err != nil {
		return nil, err
	}

	var stmts []string
	for i := len(steps) - 1; i >= 0; i-- {
		rendered, err := d.renderDownStep(steps[i])
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, rendered...)
	}
	return stmts, nil
}

// ---------- deterministic MySQL constraint names ----------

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
	escaped := strings.ReplaceAll(v, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `'`, `''`)
	return "'" + escaped + "'"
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

func validateKeyColumn(tableName, kind string, col *mkit.Column) error {
	if col == nil {
		return nil
	}
	switch col.Type {
	case mkit.TypeString:
		if col.MaxLen == 0 {
			return fmt.Errorf("%w: table %q, column %q: mysql cannot use unbounded TEXT column in %s without a key length (set .MaxLen(n), e.g. .MaxLen(255))", mkit.ErrInvalidOperation, tableName, col.Name, kind)
		}
	case mkit.TypeBytes:
		return fmt.Errorf("%w: table %q, column %q: mysql cannot use unbounded LONGBLOB column in %s without a key length", mkit.ErrInvalidOperation, tableName, col.Name, kind)
	case mkit.TypeJSON:
		return fmt.Errorf("%w: table %q, column %q: mysql cannot use JSON column directly in %s (use a generated column or expression index instead)", mkit.ErrInvalidOperation, tableName, col.Name, kind)
	}
	return nil
}

func validateKeyColumns(tbl *mkit.Table, kind string, cols []string) error {
	if tbl == nil {
		return nil
	}
	for _, name := range cols {
		if err := validateKeyColumn(tbl.Name, kind, tbl.Column(name)); err != nil {
			return err
		}
	}
	return nil
}

// ---------- upward rendering ----------

func (d dialect) renderUpStep(s mkit.Step) ([]string, error) {
	op := s.Operation
	switch op.Type {
	case mkit.OpCreateTable:
		tbl := s.After.Table(op.TableDef.Name)
		return d.renderCreateTable(tbl)

	case mkit.OpDropTable:
		return []string{fmt.Sprintf("DROP TABLE %s;", d.quoteIdent(op.Table))}, nil

	case mkit.OpRenameTable:
		beforeTbl := s.Before.Table(op.From)
		return d.renderRenameTableUp(beforeTbl, op.From, op.To), nil

	case mkit.OpAddColumn:
		col := s.After.Table(op.Table).Column(op.Column.Name)
		return d.renderAddColumn(op.Table, col)

	case mkit.OpDropColumn:
		beforeCol := s.Before.Table(op.Table).Column(op.ColumnName)
		return d.renderDropColumn(op.Table, beforeCol), nil

	case mkit.OpRenameColumn:
		beforeCol := s.Before.Table(op.Table).Column(op.From)
		return d.renderRenameColumnUp(op.Table, beforeCol, op.From, op.To), nil

	case mkit.OpAlterColumn:
		oldCol := s.Before.Table(op.Table).Column(op.Column.Name)
		newCol := s.After.Table(op.Table).Column(op.Column.Name)
		return d.renderAlterColumn(op.Table, s.Before, oldCol, newCol)

	case mkit.OpDropPrimaryKey:
		return d.renderDropPrimaryKey(s.Before.Table(op.Table))

	case mkit.OpSetPrimaryKey:
		tbl := s.After.Table(op.Table)
		if err := validateKeyColumns(tbl, "primary key", tbl.PrimaryKey); err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);",
			d.quoteIdent(op.Table), d.quoteIdentList(tbl.PrimaryKey))}, nil

	case mkit.OpAddUnique:
		tbl := s.After.Table(op.Table)
		u := findUnique(tbl, op.Unique.Name)
		if err := validateKeyColumns(tbl, fmt.Sprintf("unique constraint %q", u.Name), u.Columns); err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s);",
			d.quoteIdent(op.Table), d.quoteIdent(u.Name), d.quoteIdentList(u.Columns))}, nil

	case mkit.OpDropUnique:
		return []string{fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", d.quoteIdent(op.Table), d.quoteIdent(op.Name))}, nil

	case mkit.OpAddCheck:
		c := findCheck(s.After.Table(op.Table), op.Check.Name)
		return []string{fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			d.quoteIdent(op.Table), d.quoteIdent(c.Name), c.Expr)}, nil

	case mkit.OpDropCheck:
		return []string{fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", d.quoteIdent(op.Table), d.quoteIdent(op.Name))}, nil

	case mkit.OpAddForeignKey:
		tbl := s.After.Table(op.Table)
		fk := findForeignKey(tbl, op.ForeignKey.Name)
		if err := validateKeyColumn(tbl.Name, fmt.Sprintf("foreign key %q", fk.Name), tbl.Column(fk.Column)); err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("ALTER TABLE %s ADD %s;", d.quoteIdent(op.Table), d.renderFKConstraint(fk))}, nil

	case mkit.OpDropForeignKey:
		return []string{fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", d.quoteIdent(op.Table), d.quoteIdent(op.Name))}, nil

	case mkit.OpCreateIndex:
		tbl := s.After.Table(op.Table)
		ix := findIndex(tbl, op.Index.Name)
		stmt, err := d.renderCreateIndex(tbl, ix)
		if err != nil {
			return nil, err
		}
		return []string{stmt}, nil

	case mkit.OpDropIndex:
		return []string{fmt.Sprintf("DROP INDEX %s ON %s;", d.quoteIdent(op.Name), d.quoteIdent(op.Table))}, nil

	case mkit.OpRawSQL:
		if err := d.checkRawSQLDialect(op.Dialect); err != nil {
			return nil, err
		}
		stmts := make([]string, 0, len(op.Up))
		for _, raw := range op.Up {
			stmts = append(stmts, strings.TrimSpace(raw))
		}
		return stmts, nil

	default:
		return nil, fmt.Errorf("%w: unsupported operation type %q", mkit.ErrInvalidOperation, op.Type)
	}
}

// ---------- downward (inferred rollback) rendering ----------

func (d dialect) renderDownStep(s mkit.Step) ([]string, error) {
	op := s.Operation
	switch op.Type {
	case mkit.OpCreateTable:
		return []string{fmt.Sprintf("DROP TABLE %s;", d.quoteIdent(op.TableDef.Name))}, nil

	case mkit.OpDropTable:
		beforeTbl := s.Before.Table(op.Table)
		stmts, err := d.renderCreateTable(beforeTbl)
		if err != nil {
			return nil, err
		}
		if len(stmts) > 0 {
			stmts[0] = fmt.Sprintf("-- WARNING: rolling back dropped table %q restores the schema but not previously deleted data\n%s",
				beforeTbl.Name, stmts[0])
		}
		return stmts, nil

	case mkit.OpRenameTable:
		beforeTbl := s.Before.Table(op.From)
		return d.renderRenameTableDown(beforeTbl, op.From, op.To), nil

	case mkit.OpAddColumn:
		afterCol := s.After.Table(op.Table).Column(op.Column.Name)
		return d.renderDropColumn(op.Table, afterCol), nil

	case mkit.OpDropColumn:
		beforeCol := s.Before.Table(op.Table).Column(op.ColumnName)
		stmts, err := d.renderAddColumn(op.Table, beforeCol)
		if err != nil {
			return nil, err
		}
		if len(stmts) > 0 {
			stmts[0] = fmt.Sprintf("-- WARNING: rolling back dropped column %q.%q restores the schema but not previously deleted data\n%s",
				op.Table, beforeCol.Name, stmts[0])
		}
		return stmts, nil

	case mkit.OpRenameColumn:
		beforeCol := s.Before.Table(op.Table).Column(op.From)
		return d.renderRenameColumnDown(op.Table, beforeCol, op.From, op.To), nil

	case mkit.OpAlterColumn:
		beforeCol := s.Before.Table(op.Table).Column(op.Column.Name)
		afterCol := s.After.Table(op.Table).Column(op.Column.Name)
		return d.renderAlterColumn(op.Table, s.After, afterCol, beforeCol)

	case mkit.OpDropPrimaryKey:
		beforeTbl := s.Before.Table(op.Table)
		if err := validateKeyColumns(beforeTbl, "primary key", beforeTbl.PrimaryKey); err != nil {
			return nil, err
		}
		stmts := []string{
			fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);",
				d.quoteIdent(op.Table), d.quoteIdentList(beforeTbl.PrimaryKey)),
		}
		for _, pkColName := range beforeTbl.PrimaryKey {
			if col := beforeTbl.Column(pkColName); col != nil && col.AutoIncrement {
				def, err := d.renderColumnDef(op.Table, col)
				if err != nil {
					return nil, err
				}
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", d.quoteIdent(op.Table), def))
			}
		}
		return stmts, nil

	case mkit.OpSetPrimaryKey:
		afterTbl := s.After.Table(op.Table)
		beforeTbl := s.Before.Table(op.Table)
		stmts, err := d.renderDropPrimaryKey(afterTbl)
		if err != nil {
			return nil, err
		}
		if len(beforeTbl.PrimaryKey) > 0 {
			if err := validateKeyColumns(beforeTbl, "primary key", beforeTbl.PrimaryKey); err != nil {
				return nil, err
			}
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);",
				d.quoteIdent(op.Table), d.quoteIdentList(beforeTbl.PrimaryKey)))
			for _, pkColName := range beforeTbl.PrimaryKey {
				if col := beforeTbl.Column(pkColName); col != nil && col.AutoIncrement {
					def, err := d.renderColumnDef(op.Table, col)
					if err != nil {
						return nil, err
					}
					stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", d.quoteIdent(op.Table), def))
				}
			}
		}
		return stmts, nil

	case mkit.OpAddUnique:
		return []string{fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", d.quoteIdent(op.Table), d.quoteIdent(op.Unique.Name))}, nil

	case mkit.OpDropUnique:
		tbl := s.Before.Table(op.Table)
		u := findUnique(tbl, op.Name)
		if err := validateKeyColumns(tbl, fmt.Sprintf("unique constraint %q", u.Name), u.Columns); err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s);",
			d.quoteIdent(op.Table), d.quoteIdent(u.Name), d.quoteIdentList(u.Columns))}, nil

	case mkit.OpAddCheck:
		return []string{fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", d.quoteIdent(op.Table), d.quoteIdent(op.Check.Name))}, nil

	case mkit.OpDropCheck:
		c := findCheck(s.Before.Table(op.Table), op.Name)
		return []string{fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			d.quoteIdent(op.Table), d.quoteIdent(c.Name), c.Expr)}, nil

	case mkit.OpAddForeignKey:
		return []string{fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", d.quoteIdent(op.Table), d.quoteIdent(op.ForeignKey.Name))}, nil

	case mkit.OpDropForeignKey:
		tbl := s.Before.Table(op.Table)
		fk := findForeignKey(tbl, op.Name)
		if err := validateKeyColumn(tbl.Name, fmt.Sprintf("foreign key %q", fk.Name), tbl.Column(fk.Column)); err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("ALTER TABLE %s ADD %s;", d.quoteIdent(op.Table), d.renderFKConstraint(fk))}, nil

	case mkit.OpCreateIndex:
		return []string{fmt.Sprintf("DROP INDEX %s ON %s;", d.quoteIdent(op.Index.Name), d.quoteIdent(op.Table))}, nil

	case mkit.OpDropIndex:
		tbl := s.Before.Table(op.Table)
		ix := findIndex(tbl, op.Name)
		stmt, err := d.renderCreateIndex(tbl, ix)
		if err != nil {
			return nil, err
		}
		return []string{stmt}, nil

	case mkit.OpRawSQL:
		if err := d.checkRawSQLDialect(op.Dialect); err != nil {
			return nil, err
		}
		if op.Down == nil {
			return nil, fmt.Errorf("%w: raw_sql operation has no down statements (set down: [] for an explicit no-op)", mkit.ErrIrreversibleMigration)
		}
		if len(op.Down) == 0 {
			return nil, nil
		}
		stmts := make([]string, 0, len(op.Down))
		for _, raw := range op.Down {
			stmts = append(stmts, strings.TrimSpace(raw))
		}
		return stmts, nil

	default:
		return nil, fmt.Errorf("%w: unsupported operation type %q", mkit.ErrInvalidOperation, op.Type)
	}
}

func (d dialect) checkRawSQLDialect(target string) error {
	trimmed := strings.ToLower(strings.TrimSpace(target))
	if trimmed == "" || trimmed == "mysql" || trimmed == "mariadb" {
		return nil
	}
	return fmt.Errorf("%w: raw_sql operation targets dialect %q, cannot render with %q", mkit.ErrInvalidOperation, target, d.Name())
}

// ---------- DDL builders ----------

func (d dialect) renderCreateTable(tbl *mkit.Table) ([]string, error) {
	items := make([]string, 0, len(tbl.Columns)+1+len(tbl.Uniques)+len(tbl.Checks)+len(tbl.ForeignKeys))
	for _, col := range tbl.Columns {
		def, err := d.renderColumnDef(tbl.Name, col)
		if err != nil {
			return nil, err
		}
		items = append(items, "    "+def)
	}
	if len(tbl.PrimaryKey) > 0 {
		if err := validateKeyColumns(tbl, "primary key", tbl.PrimaryKey); err != nil {
			return nil, err
		}
		items = append(items, fmt.Sprintf("    PRIMARY KEY (%s)", d.quoteIdentList(tbl.PrimaryKey)))
	}
	// Render deterministic column-level constraints as named table-level clauses
	// because MySQL does not allow inline `CONSTRAINT name UNIQUE` on column defs.
	for _, col := range tbl.Columns {
		if col.Unique {
			if err := validateKeyColumn(tbl.Name, "unique constraint", col); err != nil {
				return nil, err
			}
			items = append(items, fmt.Sprintf("    CONSTRAINT %s UNIQUE (%s)",
				d.quoteIdent(colUniqueName(tbl.Name, col.Name)), d.quoteIdent(col.Name)))
		}
		if col.Type == mkit.TypeEnum {
			items = append(items, fmt.Sprintf("    CONSTRAINT %s CHECK (%s)",
				d.quoteIdent(enumCheckName(tbl.Name, col.Name)),
				d.enumCheckExpr(col.Name, col.EnumValues)))
		}
		if col.Check != "" {
			items = append(items, fmt.Sprintf("    CONSTRAINT %s CHECK (%s)",
				d.quoteIdent(colCheckName(tbl.Name, col.Name)), col.Check))
		}
	}
	for _, u := range tbl.Uniques {
		if err := validateKeyColumns(tbl, fmt.Sprintf("unique constraint %q", u.Name), u.Columns); err != nil {
			return nil, err
		}
		items = append(items, fmt.Sprintf("    CONSTRAINT %s UNIQUE (%s)",
			d.quoteIdent(u.Name), d.quoteIdentList(u.Columns)))
	}
	for _, c := range tbl.Checks {
		items = append(items, fmt.Sprintf("    CONSTRAINT %s CHECK (%s)",
			d.quoteIdent(c.Name), c.Expr))
	}
	for _, fk := range tbl.ForeignKeys {
		if err := validateKeyColumn(tbl.Name, fmt.Sprintf("foreign key %q", fk.Name), tbl.Column(fk.Column)); err != nil {
			return nil, err
		}
		items = append(items, "    "+d.renderFKConstraint(fk))
	}

	createStmt := fmt.Sprintf("CREATE TABLE %s (\n%s\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;",
		d.quoteIdent(tbl.Name), strings.Join(items, ",\n"))
	stmts := make([]string, 0, 1+len(tbl.Indexes))
	stmts = append(stmts, createStmt)
	for _, ix := range tbl.Indexes {
		stmt, err := d.renderCreateIndex(tbl, ix)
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
		return nil, fmt.Errorf("%w: table %q, column %q: mysql does not allow both AutoIncrement and Generated", mkit.ErrInvalidOperation, tableName, col.Name)
	}
	if (col.AutoIncrement || col.Generated != nil) && col.Default != "" {
		return nil, fmt.Errorf("%w: table %q, column %q: mysql does not allow combining Default with AutoIncrement or Generated", mkit.ErrInvalidOperation, tableName, col.Name)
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

func (d dialect) renderColumnDef(tableName string, col *mkit.Column) (string, error) {
	return d.renderColumnDefOpts(tableName, col, false)
}

func (d dialect) renderColumnDefOpts(tableName string, col *mkit.Column, stripAutoIncrement bool) (string, error) {
	gen, err := validateColumnGen(tableName, col)
	if err != nil {
		return "", err
	}
	typeSQL, err := d.columnTypeSQL(col)
	if err != nil {
		return "", err
	}

	autoInc := col.AutoIncrement && !stripAutoIncrement
	parts := []string{d.quoteIdent(col.Name), typeSQL}
	if gen != nil {
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", gen.Expr, exprStorageClause(gen.Kind)))
	}
	if col.NotNull || autoInc {
		parts = append(parts, "NOT NULL")
	}
	if col.Default != "" {
		parts = append(parts, "DEFAULT "+col.Default)
	}
	if autoInc {
		parts = append(parts, "AUTO_INCREMENT")
	}
	return strings.Join(parts, " "), nil
}

func (d dialect) renderAddColumn(tableName string, col *mkit.Column) ([]string, error) {
	return d.renderAddColumnOpts(tableName, col, false)
}

func (d dialect) renderAddColumnOpts(tableName string, col *mkit.Column, stripAutoIncrement bool) ([]string, error) {
	if col.Unique {
		if err := validateKeyColumn(tableName, "unique constraint", col); err != nil {
			return nil, err
		}
	}
	def, err := d.renderColumnDefOpts(tableName, col, stripAutoIncrement)
	if err != nil {
		return nil, err
	}

	tblQ := d.quoteIdent(tableName)
	stmts := []string{
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", tblQ, def),
	}
	if col.Unique {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s);",
			tblQ, d.quoteIdent(colUniqueName(tableName, col.Name)), d.quoteIdent(col.Name)))
	}
	if col.Type == mkit.TypeEnum {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(enumCheckName(tableName, col.Name)), d.enumCheckExpr(col.Name, col.EnumValues)))
	}
	if col.Check != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(colCheckName(tableName, col.Name)), col.Check))
	}
	return stmts, nil
}

func (d dialect) renderDropColumn(tableName string, col *mkit.Column) []string {
	tblQ := d.quoteIdent(tableName)
	var stmts []string
	// MySQL 8.0 requires dropping CHECK constraints referencing a column
	// before DROP COLUMN can succeed.
	if col.Check != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(colCheckName(tableName, col.Name))))
	}
	if col.Type == mkit.TypeEnum {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(enumCheckName(tableName, col.Name))))
	}
	if col.Unique {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", tblQ, d.quoteIdent(colUniqueName(tableName, col.Name))))
	}
	stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", tblQ, d.quoteIdent(col.Name)))
	return stmts
}

func (d dialect) renderDropPrimaryKey(tbl *mkit.Table) ([]string, error) {
	tblQ := d.quoteIdent(tbl.Name)
	var stmts []string
	// MySQL forbids DROP PRIMARY KEY while an AUTO_INCREMENT column depends on it.
	for _, pkColName := range tbl.PrimaryKey {
		if col := tbl.Column(pkColName); col != nil && col.AutoIncrement {
			def, err := d.renderColumnDefOpts(tbl.Name, col, true)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", tblQ, def))
		}
	}
	stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP PRIMARY KEY;", tblQ))
	return stmts, nil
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

func (d dialect) renderCreateIndex(tbl *mkit.Table, ix *mkit.Index) (string, error) {
	if tbl == nil {
		return "", fmt.Errorf("%w: nil table", mkit.ErrInvalidOperation)
	}
	tableName := tbl.Name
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

	if strings.TrimSpace(ix.Where) != "" {
		return "", fmt.Errorf("%w: table %q, index %q: mysql does not support partial (WHERE) indexes", mkit.ErrInvalidOperation, tableName, ix.Name)
	}
	if len(ix.Include) > 0 {
		return "", fmt.Errorf("%w: table %q, index %q: mysql does not support INCLUDE columns on indexes", mkit.ErrInvalidOperation, tableName, ix.Name)
	}
	if ix.NullsNotDistinct {
		return "", fmt.Errorf("%w: table %q, index %q: mysql does not support NULLS NOT DISTINCT indexes", mkit.ErrInvalidOperation, tableName, ix.Name)
	}

	method := mkit.IndexMethod(strings.ToLower(strings.TrimSpace(string(ix.Method))))
	switch method {
	case "", mkit.IndexBTree, mkit.IndexHash:
	default:
		return "", fmt.Errorf("%w: table %q, index %q: mysql does not support index access method %q (supported: btree, hash)", mkit.ErrInvalidOperation, tableName, ix.Name, ix.Method)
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
			return "", fmt.Errorf("%w: table %q, index %q: mysql does not support NULLS FIRST / NULLS LAST index ordering", mkit.ErrInvalidOperation, tableName, ix.Name)
		}
		if opClass != "" {
			return "", fmt.Errorf("%w: table %q, index %q: mysql does not support index operator classes (%q)", mkit.ErrInvalidOperation, tableName, ix.Name, opClass)
		}
		if method == mkit.IndexHash && order != "" {
			return "", fmt.Errorf("%w: table %q, index %q: mysql hash indexes do not support ASC/DESC ordering", mkit.ErrInvalidOperation, tableName, ix.Name)
		}

		var kb strings.Builder
		if col != "" {
			if err := validateKeyColumn(tableName, fmt.Sprintf("index %q", ix.Name), tbl.Column(col)); err != nil {
				return "", err
			}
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
	if method != "" {
		fmt.Fprintf(&b, " USING %s", strings.ToUpper(string(method)))
	}
	b.WriteByte(';')
	return b.String(), nil
}

func indexReferencesColumn(ix *mkit.Index, colName string) bool {
	if ix == nil {
		return false
	}
	if slices.Contains(ix.Columns, colName) || slices.Contains(ix.Include, colName) {
		return true
	}
	for _, k := range ix.Keys {
		if k.Column == colName {
			return true
		}
	}
	return false
}

func (d dialect) renderRenameTableUp(beforeTbl *mkit.Table, from, to string) []string {
	toQ := d.quoteIdent(to)
	stmts := []string{
		fmt.Sprintf("RENAME TABLE %s TO %s;", d.quoteIdent(from), toQ),
	}
	for _, col := range beforeTbl.Columns {
		if col.Unique {
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME INDEX %s TO %s;",
				toQ, d.quoteIdent(colUniqueName(from, col.Name)), d.quoteIdent(colUniqueName(to, col.Name))))
		}
		if col.Type == mkit.TypeEnum {
			stmts = append(stmts,
				fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", toQ, d.quoteIdent(enumCheckName(from, col.Name))),
				fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
					toQ, d.quoteIdent(enumCheckName(to, col.Name)), d.enumCheckExpr(col.Name, col.EnumValues)),
			)
		}
		if col.Check != "" {
			stmts = append(stmts,
				fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", toQ, d.quoteIdent(colCheckName(from, col.Name))),
				fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
					toQ, d.quoteIdent(colCheckName(to, col.Name)), col.Check),
			)
		}
	}
	return stmts
}

func (d dialect) renderRenameTableDown(beforeTbl *mkit.Table, from, to string) []string {
	toQ := d.quoteIdent(to)
	var stmts []string
	for i := len(beforeTbl.Columns) - 1; i >= 0; i-- {
		col := beforeTbl.Columns[i]
		if col.Check != "" {
			stmts = append(stmts,
				fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", toQ, d.quoteIdent(colCheckName(to, col.Name))),
				fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
					toQ, d.quoteIdent(colCheckName(from, col.Name)), col.Check),
			)
		}
		if col.Type == mkit.TypeEnum {
			stmts = append(stmts,
				fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", toQ, d.quoteIdent(enumCheckName(to, col.Name))),
				fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
					toQ, d.quoteIdent(enumCheckName(from, col.Name)), d.enumCheckExpr(col.Name, col.EnumValues)),
			)
		}
		if col.Unique {
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME INDEX %s TO %s;",
				toQ, d.quoteIdent(colUniqueName(to, col.Name)), d.quoteIdent(colUniqueName(from, col.Name))))
		}
	}
	stmts = append(stmts, fmt.Sprintf("RENAME TABLE %s TO %s;", toQ, d.quoteIdent(from)))
	return stmts
}

func (d dialect) renderRenameColumnUp(tableName string, beforeCol *mkit.Column, from, to string) []string {
	tblQ := d.quoteIdent(tableName)
	var stmts []string
	if beforeCol.Check != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(colCheckName(tableName, from))))
	}
	if beforeCol.Type == mkit.TypeEnum {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(enumCheckName(tableName, from))))
	}
	stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;", tblQ, d.quoteIdent(from), d.quoteIdent(to)))
	if beforeCol.Unique {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME INDEX %s TO %s;",
			tblQ, d.quoteIdent(colUniqueName(tableName, from)), d.quoteIdent(colUniqueName(tableName, to))))
	}
	if beforeCol.Type == mkit.TypeEnum {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(enumCheckName(tableName, to)), d.enumCheckExpr(to, beforeCol.EnumValues)))
	}
	if beforeCol.Check != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(colCheckName(tableName, to)), beforeCol.Check))
	}
	return stmts
}

func (d dialect) renderRenameColumnDown(tableName string, beforeCol *mkit.Column, from, to string) []string {
	tblQ := d.quoteIdent(tableName)
	var stmts []string
	if beforeCol.Check != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(colCheckName(tableName, to))))
	}
	if beforeCol.Type == mkit.TypeEnum {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(enumCheckName(tableName, to))))
	}
	if beforeCol.Unique {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME INDEX %s TO %s;",
			tblQ, d.quoteIdent(colUniqueName(tableName, to)), d.quoteIdent(colUniqueName(tableName, from))))
	}
	stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;", tblQ, d.quoteIdent(to), d.quoteIdent(from)))
	if beforeCol.Type == mkit.TypeEnum {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(enumCheckName(tableName, from)), d.enumCheckExpr(from, beforeCol.EnumValues)))
	}
	if beforeCol.Check != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(colCheckName(tableName, from)), beforeCol.Check))
	}
	return stmts
}

type tableFK struct {
	table string
	fk    *mkit.ForeignKey
}

func (d dialect) renderAlterColumn(tableName string, beforeSchema *mkit.Schema, oldCol, newCol *mkit.Column) ([]string, error) {
	oldGen, err := validateColumnGen(tableName, oldCol)
	if err != nil {
		return nil, err
	}
	newGen, err := validateColumnGen(tableName, newCol)
	if err != nil {
		return nil, err
	}

	oldTypeSQL, err := d.columnTypeSQL(oldCol)
	if err != nil {
		return nil, err
	}
	newTypeSQL, err := d.columnTypeSQL(newCol)
	if err != nil {
		return nil, err
	}

	oldExpr := oldGen != nil
	newExpr := newGen != nil

	// MySQL forbids converting between regular/auto_increment and generated
	// columns or switching STORED <-> VIRTUAL in place (error 3106).
	if oldExpr != newExpr || (oldExpr && newExpr && oldGen.Kind != newGen.Kind) {
		return d.renderRecreateGeneratedColumn(tableName, beforeSchema, oldGen, newGen, oldCol, newCol)
	}

	if newCol.Unique {
		if err := validateKeyColumn(tableName, "unique constraint", newCol); err != nil {
			return nil, err
		}
	}
	if beforeSchema != nil {
		if beforeTbl := beforeSchema.Table(tableName); beforeTbl != nil {
			if slices.Contains(beforeTbl.PrimaryKey, newCol.Name) {
				if err := validateKeyColumn(tableName, "primary key", newCol); err != nil {
					return nil, err
				}
			}
			for _, u := range beforeTbl.Uniques {
				if slices.Contains(u.Columns, newCol.Name) {
					if err := validateKeyColumn(tableName, fmt.Sprintf("unique constraint %q", u.Name), newCol); err != nil {
						return nil, err
					}
				}
			}
			for _, ix := range beforeTbl.Indexes {
				if indexReferencesColumn(ix, newCol.Name) {
					if err := validateKeyColumn(tableName, fmt.Sprintf("index %q", ix.Name), newCol); err != nil {
						return nil, err
					}
				}
			}
			for _, fk := range beforeTbl.ForeignKeys {
				if fk.Column == newCol.Name {
					if err := validateKeyColumn(tableName, fmt.Sprintf("foreign key %q", fk.Name), newCol); err != nil {
						return nil, err
					}
				}
			}
		}
	}

	oldDef, err := d.renderColumnDef(tableName, oldCol)
	if err != nil {
		return nil, err
	}
	newDef, err := d.renderColumnDef(tableName, newCol)
	if err != nil {
		return nil, err
	}

	tblQ := d.quoteIdent(tableName)
	typeChanged := oldTypeSQL != newTypeSQL
	baseTypeChanged := oldCol.Type != newCol.Type
	oldHasEnum := oldCol.Type == mkit.TypeEnum
	newHasEnum := newCol.Type == mkit.TypeEnum
	enumChanged := oldHasEnum != newHasEnum || !slices.Equal(oldCol.EnumValues, newCol.EnumValues)
	checkChanged := oldCol.Check != newCol.Check || typeChanged

	var stmts []string

	// 1. Drop old column-level CHECK / enum CHECK / UNIQUE constraints before MODIFY COLUMN.
	if oldHasEnum && (enumChanged || typeChanged) {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(enumCheckName(tableName, oldCol.Name))))
	}
	if oldCol.Check != "" && checkChanged {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tblQ, d.quoteIdent(colCheckName(tableName, oldCol.Name))))
	}
	if oldCol.Unique && !newCol.Unique {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", tblQ, d.quoteIdent(colUniqueName(tableName, oldCol.Name))))
	}

	// 2. Modify column definition in place if anything MySQL renders changed.
	if oldDef != newDef {
		stmt := fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", tblQ, newDef)
		if baseTypeChanged {
			stmt = "-- NOTE: verify data compatibility when changing column base type\n" + stmt
		}
		stmts = append(stmts, stmt)
	}

	// 3. Add new/updated single-column UNIQUE, enum CHECK, and column CHECK constraints.
	if !oldCol.Unique && newCol.Unique {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s);",
			tblQ, d.quoteIdent(colUniqueName(tableName, newCol.Name)), d.quoteIdent(newCol.Name)))
	}
	if newHasEnum && (enumChanged || typeChanged) {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(enumCheckName(tableName, newCol.Name)), d.enumCheckExpr(newCol.Name, newCol.EnumValues)))
	}
	if newCol.Check != "" && checkChanged {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s);",
			tblQ, d.quoteIdent(colCheckName(tableName, newCol.Name)), newCol.Check))
	}

	return stmts, nil
}

func (d dialect) renderRecreateGeneratedColumn(tableName string, beforeSchema *mkit.Schema, oldGen, newGen *mkit.GeneratedColumn, oldCol, newCol *mkit.Column) ([]string, error) {
	reason := "convert between a regular and generated column"
	if oldGen != nil && newGen != nil && oldGen.Kind != newGen.Kind {
		reason = "switch generated column storage between STORED and VIRTUAL"
	}
	warning := fmt.Sprintf(
		"-- WARNING: MySQL cannot %s in place for %q.%q; recreating column (existing values will be recomputed)",
		reason, tableName, newCol.Name,
	)

	var (
		beforeTbl  *mkit.Table
		depRefFKs  []tableFK
		depOwnFKs  []*mkit.ForeignKey
		depIndexes []*mkit.Index
		depUniques []*mkit.UniqueConstraint
		depPK      []string
	)
	if beforeSchema != nil {
		beforeTbl = beforeSchema.Table(tableName)
		if beforeTbl != nil {
			for _, other := range beforeSchema.Tables {
				if other.Name == tableName {
					continue
				}
				for _, fk := range other.ForeignKeys {
					if fk.RefTable == tableName && fk.RefColumn == newCol.Name {
						depRefFKs = append(depRefFKs, tableFK{table: other.Name, fk: fk})
					}
				}
			}
			for _, fk := range beforeTbl.ForeignKeys {
				if fk.Column == newCol.Name || (fk.RefTable == tableName && fk.RefColumn == newCol.Name) {
					depOwnFKs = append(depOwnFKs, fk)
				}
			}
			for _, ix := range beforeTbl.Indexes {
				if indexReferencesColumn(ix, newCol.Name) {
					depIndexes = append(depIndexes, ix)
				}
			}
			for _, u := range beforeTbl.Uniques {
				if slices.Contains(u.Columns, newCol.Name) {
					depUniques = append(depUniques, u)
				}
			}
			if slices.Contains(beforeTbl.PrimaryKey, newCol.Name) {
				depPK = slices.Clone(beforeTbl.PrimaryKey)
			}
		}
	}

	// If the recreated column is AUTO_INCREMENT and part of the primary key,
	// add it without AUTO_INCREMENT first and re-enable AUTO_INCREMENT after
	// ADD PRIMARY KEY so MySQL never rejects an unindexed AUTO_INCREMENT column.
	addStmts, err := d.renderAddColumnOpts(tableName, newCol, len(depPK) > 0 && newCol.AutoIncrement)
	if err != nil {
		return nil, err
	}

	// Build a temporary post-change table view so renderCreateIndex validates the new column type.
	afterTbl := &mkit.Table{Name: tableName}
	if beforeTbl != nil {
		afterTbl.Columns = make([]*mkit.Column, len(beforeTbl.Columns))
		for i, c := range beforeTbl.Columns {
			if c.Name == newCol.Name {
				afterTbl.Columns[i] = newCol
			} else {
				afterTbl.Columns[i] = c
			}
		}
	} else {
		afterTbl.Columns = []*mkit.Column{newCol}
	}

	tblQ := d.quoteIdent(tableName)
	var stmts []string

	// Drop surviving dependent objects before DROP COLUMN.
	for _, tfk := range depRefFKs {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", d.quoteIdent(tfk.table), d.quoteIdent(tfk.fk.Name)))
	}
	for _, fk := range depOwnFKs {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", tblQ, d.quoteIdent(fk.Name)))
	}
	for _, ix := range depIndexes {
		stmts = append(stmts, fmt.Sprintf("DROP INDEX %s ON %s;", d.quoteIdent(ix.Name), tblQ))
	}
	for _, u := range depUniques {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", tblQ, d.quoteIdent(u.Name)))
	}
	if len(depPK) > 0 {
		dropPKStmts, err := d.renderDropPrimaryKey(beforeTbl)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, dropPKStmts...)
	}

	// Drop old column (including its column-level checks/unique) and re-add with new definition.
	stmts = append(stmts, d.renderDropColumn(tableName, oldCol)...)
	stmts = append(stmts, addStmts...)

	// Re-create dependent objects in safe reverse order.
	if len(depPK) > 0 {
		if err := validateKeyColumns(afterTbl, "primary key", depPK); err != nil {
			return nil, err
		}
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);", tblQ, d.quoteIdentList(depPK)))
		for _, pkColName := range depPK {
			if col := afterTbl.Column(pkColName); col != nil && col.AutoIncrement {
				def, err := d.renderColumnDef(tableName, col)
				if err != nil {
					return nil, err
				}
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", tblQ, def))
			}
		}
	}
	for _, u := range depUniques {
		if err := validateKeyColumns(afterTbl, fmt.Sprintf("unique constraint %q", u.Name), u.Columns); err != nil {
			return nil, err
		}
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s UNIQUE (%s);",
			tblQ, d.quoteIdent(u.Name), d.quoteIdentList(u.Columns)))
	}
	for _, ix := range depIndexes {
		stmt, err := d.renderCreateIndex(afterTbl, ix)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, stmt)
	}
	for _, fk := range depOwnFKs {
		if err := validateKeyColumn(tableName, fmt.Sprintf("foreign key %q", fk.Name), afterTbl.Column(fk.Column)); err != nil {
			return nil, err
		}
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD %s;", tblQ, d.renderFKConstraint(fk)))
	}
	for _, tfk := range depRefFKs {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD %s;", d.quoteIdent(tfk.table), d.renderFKConstraint(tfk.fk)))
	}

	if len(stmts) > 0 {
		stmts[0] = warning + "\n" + stmts[0]
	}
	return stmts, nil
}

// ---------- lookup helpers ----------

func findUnique(tbl *mkit.Table, name string) *mkit.UniqueConstraint {
	for _, u := range tbl.Uniques {
		if u.Name == name {
			return u
		}
	}
	return nil
}

func findCheck(tbl *mkit.Table, name string) *mkit.CheckConstraint {
	for _, c := range tbl.Checks {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func findForeignKey(tbl *mkit.Table, name string) *mkit.ForeignKey {
	for _, fk := range tbl.ForeignKeys {
		if fk.Name == name {
			return fk
		}
	}
	return nil
}

func findIndex(tbl *mkit.Table, name string) *mkit.Index {
	for _, ix := range tbl.Indexes {
		if ix.Name == name {
			return ix
		}
	}
	return nil
}
