package mkit

// SchemaVersion is the current schema format version stored in [Schema.Version].
const SchemaVersion = 1

// ColumnType identifies a canonical, vendor-neutral column type.
type ColumnType string

const (
	TypeString   ColumnType = "string"
	TypeInt      ColumnType = "int"
	TypeInt64    ColumnType = "int64"
	TypeFloat64  ColumnType = "float64"
	TypeDecimal  ColumnType = "decimal"
	TypeBool     ColumnType = "bool"
	TypeDateTime ColumnType = "datetime"
	TypeDate     ColumnType = "date"
	TypeBytes    ColumnType = "bytes"
	TypeUUID     ColumnType = "uuid"
	TypeJSON     ColumnType = "json"
	TypeEnum     ColumnType = "enum"
	TypeCustom   ColumnType = "custom"
)

// GeneratedKind identifies how a computed generated column's value is stored.
type GeneratedKind string

const (
	// GeneratedStored computes and persists the column value on write
	// (SQL: GENERATED ALWAYS AS (<expr>) STORED).
	GeneratedStored GeneratedKind = "stored"

	// GeneratedVirtual computes the column value on read without storing it
	// (SQL: GENERATED ALWAYS AS (<expr>) VIRTUAL).
	GeneratedVirtual GeneratedKind = "virtual"
)

// GeneratedColumn describes a SQL computed generated column.
type GeneratedColumn struct {
	Kind GeneratedKind `yaml:"kind"`
	Expr string        `yaml:"expr,omitempty"`
}

// Schema represents the complete, normalized current state of all registered
// tables. Tables are ordered topologically (parent tables before referencing
// child tables) with alphabetical tie-breaking.
type Schema struct {
	Version int      `yaml:"version"`
	Tables  []*Table `yaml:"tables"`
}

// Table returns the table with the given name, or nil if it does not exist.
func (s *Schema) Table(name string) *Table {
	if s == nil {
		return nil
	}
	for _, tbl := range s.Tables {
		if tbl.Name == name {
			return tbl
		}
	}
	return nil
}

// Table represents the normalized schema definition of a single SQL table.
type Table struct {
	Name        string              `yaml:"name"`
	Columns     []*Column           `yaml:"columns"`
	PrimaryKey  []string            `yaml:"primary_key,omitempty"`
	Uniques     []*UniqueConstraint `yaml:"uniques,omitempty"`
	Checks      []*CheckConstraint  `yaml:"checks,omitempty"`
	ForeignKeys []*ForeignKey       `yaml:"foreign_keys,omitempty"`
	Indexes     []*Index            `yaml:"indexes,omitempty"`
}

// Column returns the column with the given name, or nil if it does not exist.
func (t *Table) Column(name string) *Column {
	if t == nil {
		return nil
	}
	for _, c := range t.Columns {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// Column represents the normalized definition of a single SQL table column.
type Column struct {
	Name                string           `yaml:"name"`
	Type                ColumnType       `yaml:"type"`
	RawType             string           `yaml:"raw_type,omitempty"`
	MaxLen              int              `yaml:"max_len,omitempty"`
	Precision           int              `yaml:"precision,omitempty"`
	Scale               int              `yaml:"scale,omitempty"`
	EnumValues          []string         `yaml:"enum_values,omitempty"`
	PrimaryKey          bool             `yaml:"primary_key,omitempty"`
	AutoIncrement       bool             `yaml:"auto_increment,omitempty"`
	AutoIncrementStrict bool             `yaml:"auto_increment_strict,omitempty"`
	NotNull             bool             `yaml:"not_null,omitempty"`
	Unique              bool             `yaml:"unique,omitempty"`
	Default             string           `yaml:"default,omitempty"`
	Check               string           `yaml:"check,omitempty"`
	Generated           *GeneratedColumn `yaml:"generated,omitempty"`
}

// ForeignKey represents a foreign key relationship from Column to
// RefTable(RefColumn).
type ForeignKey struct {
	Name      string            `yaml:"name"`
	Column    string            `yaml:"column"`
	RefTable  string            `yaml:"ref_table"`
	RefColumn string            `yaml:"ref_column"`
	OnDelete  ReferentialAction `yaml:"on_delete,omitempty"`
	OnUpdate  ReferentialAction `yaml:"on_update,omitempty"`
}

// IndexMethod identifies an index access method (for example, btree, gin, gist,
// spgist, hash, or brin). An empty value represents the database default
// (typically B-Tree).
type IndexMethod string

const (
	IndexBTree  IndexMethod = "btree"
	IndexGIN    IndexMethod = "gin"
	IndexGiST   IndexMethod = "gist"
	IndexSPGiST IndexMethod = "spgist"
	IndexHash   IndexMethod = "hash"
	IndexBRIN   IndexMethod = "brin"
)

func (m IndexMethod) isValid() bool {
	switch m {
	case "", IndexBTree, IndexGIN, IndexGiST, IndexSPGiST, IndexHash, IndexBRIN:
		return true
	default:
		return false
	}
}

// SortOrder specifies the sort direction for an index key.
type SortOrder string

const (
	SortAsc  SortOrder = "asc"
	SortDesc SortOrder = "desc"
)

func (o SortOrder) isValid() bool {
	switch o {
	case "", SortAsc, SortDesc:
		return true
	default:
		return false
	}
}

// NullsOrder specifies where NULL values sort in an index key.
type NullsOrder string

const (
	NullsFirst NullsOrder = "first"
	NullsLast  NullsOrder = "last"
)

func (n NullsOrder) isValid() bool {
	switch n {
	case "", NullsFirst, NullsLast:
		return true
	default:
		return false
	}
}

// IndexKey represents a single key entry in an [Index]: either a column name or
// a raw SQL expression, with optional sort order, NULL ordering, and operator
// class.
type IndexKey struct {
	Column  string     `yaml:"column,omitempty"`
	Expr    string     `yaml:"expr,omitempty"`
	Order   SortOrder  `yaml:"order,omitempty"`
	Nulls   NullsOrder `yaml:"nulls,omitempty"`
	OpClass string     `yaml:"opclass,omitempty"`
}

// Index represents a database index across one or more columns or expressions.
//
// Plain column-only indexes (with no expressions, ordering, NULL ordering, or
// operator classes) are stored in Columns for compact, v0.3-compatible YAML.
// Indexes that use expressions or per-key options are stored in Keys instead.
type Index struct {
	Name             string      `yaml:"name"`
	Columns          []string    `yaml:"columns,omitempty"`
	Keys             []IndexKey  `yaml:"keys,omitempty"`
	Unique           bool        `yaml:"unique,omitempty"`
	NullsNotDistinct bool        `yaml:"nulls_not_distinct,omitempty"`
	Method           IndexMethod `yaml:"method,omitempty"`
	Include          []string    `yaml:"include,omitempty"`
	Where            string      `yaml:"where,omitempty"`
}

// UniqueConstraint represents a table-level UNIQUE constraint across one or
// more columns.
type UniqueConstraint struct {
	Name    string   `yaml:"name"`
	Columns []string `yaml:"columns"`
}

// CheckConstraint represents a table-level CHECK constraint.
type CheckConstraint struct {
	Name string `yaml:"name"`
	Expr string `yaml:"expr"`
}
