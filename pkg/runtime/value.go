package runtime

import (
	"fmt"
	"go/ast"
	"strings"

	"scriptgo/pkg/sqlgen"
)

// Env represents a lexical scope in the ScriptGo interpreter.
type Env struct {
	Parent *Env
	Vars   map[string]any
	Consts map[string]bool
}

func NewEnv(parent *Env) *Env {
	return &Env{
		Parent: parent,
		Vars:   make(map[string]any),
		Consts: make(map[string]bool),
	}
}

func (e *Env) Get(name string) (any, bool) {
	for cur := e; cur != nil; cur = cur.Parent {
		if v, ok := cur.Vars[name]; ok {
			return v, true
		}
	}
	return nil, false
}

func (e *Env) SetLocal(name string, val any) {
	e.Vars[name] = val
}

func (e *Env) SetConst(name string, val any) {
	e.Vars[name] = val
	e.Consts[name] = true
}

func (e *Env) Assign(name string, val any) error {
	for cur := e; cur != nil; cur = cur.Parent {
		if _, ok := cur.Vars[name]; ok {
			if cur.Consts[name] {
				return fmt.Errorf("cannot assign to constant %q", name)
			}
			cur.Vars[name] = val
			return nil
		}
	}
	return fmt.Errorf("undefined variable %q", name)
}

// TableVal represents a SQLite table schema / reference (from `type T struct`, CSV/JSON import, or `table("name")`).
type TableVal struct {
	Schema       string
	Name         string
	Alias        string
	Columns      []sqlgen.ColumnDef
	FieldToCol   map[string]string // Go field name -> SQL column name
	Constraints  []string
	Strict       bool
	WithoutRowID bool
	Temp         bool
	IndexedBy    string
	NotIndexed   bool
}

func (t *TableVal) Clone() *TableVal {
	cp := *t
	cp.Columns = append([]sqlgen.ColumnDef(nil), t.Columns...)
	cp.Constraints = append([]string(nil), t.Constraints...)
	if t.FieldToCol != nil {
		cp.FieldToCol = make(map[string]string, len(t.FieldToCol))
		for k, v := range t.FieldToCol {
			cp.FieldToCol[k] = v
		}
	}
	return &cp
}

func (t *TableVal) Qualifier() string {
	if t.Alias != "" {
		return t.Alias
	}
	if t.Schema != "" {
		return t.Schema + "." + t.Name
	}
	return t.Name
}

func (t *TableVal) ColumnName(fieldOrCol string) string {
	if t.FieldToCol != nil {
		if col, ok := t.FieldToCol[fieldOrCol]; ok {
			return col
		}
	}
	return fieldOrCol
}

func (t *TableVal) ToSource() sqlgen.TableSource {
	return sqlgen.TableSource{
		Schema:     t.Schema,
		Name:       t.Name,
		Alias:      t.Alias,
		IndexedBy:  t.IndexedBy,
		NotIndexed: t.NotIndexed,
	}
}

func (t *TableVal) String() string {
	return t.ToSource().ToSQL()
}

// SchemaVal represents an ATTACHed SQLite database schema namespace (e.g. `import archive "archive.sqlite"`).
type SchemaVal struct {
	Name     string
	FilePath string
}

// StructVal represents a runtime instance of a ScriptGo struct (e.g. `User{Name: "Alice", Age: 30}`).
type StructVal struct {
	Type   *TableVal
	Fields map[string]any // keyed by Go field name or column name
	Order  []string       // preserves insertion order of explicitly set fields
}

// RowVal represents a row returned from a SQLite query (accessible via row["col"] or row.col).
type RowVal struct {
	Columns []string
	Values  map[string]any
}

func (r *RowVal) String() string {
	parts := make([]string, len(r.Columns))
	for i, c := range r.Columns {
		parts[i] = fmt.Sprintf("%s:%v", c, r.Values[c])
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// ResultVal holds the outcome of an executed DML statement.
type ResultVal struct {
	LastInsertID int64
	RowsAffected int64
}

// ModuleVal represents an imported code module (.sgo) or standard library package ("fmt", "sql", etc.).
type ModuleVal struct {
	Name    string
	Exports map[string]any
}

// FuncVal represents a user-defined ScriptGo function or closure.
type FuncVal struct {
	Name   string
	Params []string
	Body   *ast.BlockStmt
	Env    *Env
}

// BuiltinFn is a native Go function callable from ScriptGo.
type BuiltinFn func(e *Engine, env *Env, args []ast.Expr) (any, error)

// BuiltinVal wraps a BuiltinFn so it can be stored in Env or ModuleVal.
type BuiltinVal struct {
	Name string
	Fn   BuiltinFn
}

// NamespaceVal represents builder namespaces like `create`, `alter`, `drop`.
type NamespaceVal struct {
	Name string
}

// QueryVal wraps a *sqlgen.Query for fluent building and execution.
type QueryVal struct {
	Q *sqlgen.Query
}

func (q *QueryVal) ToSQL() string { return q.Q.ToSQL() }

// InsertVal wraps a *sqlgen.InsertStmt.
type InsertVal struct {
	Stmt  *sqlgen.InsertStmt
	Table *TableVal
}

func (s *InsertVal) ToSQL() string { return s.Stmt.ToSQL() }

// UpdateVal wraps a *sqlgen.UpdateStmt.
type UpdateVal struct {
	Stmt  *sqlgen.UpdateStmt
	Table *TableVal
}

func (s *UpdateVal) ToSQL() string { return s.Stmt.ToSQL() }

// DeleteVal wraps a *sqlgen.DeleteStmt.
type DeleteVal struct {
	Stmt  *sqlgen.DeleteStmt
	Table *TableVal
}

func (s *DeleteVal) ToSQL() string { return s.Stmt.ToSQL() }

// CreateTableVal wraps a *sqlgen.CreateTableStmt.
type CreateTableVal struct {
	Stmt *sqlgen.CreateTableStmt
}

func (s *CreateTableVal) ToSQL() string { return s.Stmt.ToSQL() }

// CreateIndexVal wraps a *sqlgen.CreateIndexStmt.
type CreateIndexVal struct {
	Stmt *sqlgen.CreateIndexStmt
}

func (s *CreateIndexVal) ToSQL() string { return s.Stmt.ToSQL() }

// CreateViewVal wraps a *sqlgen.CreateViewStmt.
type CreateViewVal struct {
	Stmt *sqlgen.CreateViewStmt
}

func (s *CreateViewVal) ToSQL() string { return s.Stmt.ToSQL() }

// CreateTriggerVal wraps a *sqlgen.CreateTriggerStmt.
type CreateTriggerVal struct {
	Stmt *sqlgen.CreateTriggerStmt
}

func (s *CreateTriggerVal) ToSQL() string { return s.Stmt.ToSQL() }

// CreateVTableVal wraps a *sqlgen.CreateVirtualTableStmt.
type CreateVTableVal struct {
	Stmt *sqlgen.CreateVirtualTableStmt
}

func (s *CreateVTableVal) ToSQL() string { return s.Stmt.ToSQL() }

// AlterTableVal wraps a *sqlgen.AlterTableStmt.
type AlterTableVal struct {
	Stmt  *sqlgen.AlterTableStmt
	Table *TableVal
}

func (s *AlterTableVal) ToSQL() string { return s.Stmt.ToSQL() }

// DropVal wraps a *sqlgen.DropStmt.
type DropVal struct {
	Stmt *sqlgen.DropStmt
}

func (s *DropVal) ToSQL() string { return s.Stmt.ToSQL() }

// AdminStmtVal wraps PRAGMA, ATTACH, DETACH, VACUUM, ANALYZE, REINDEX, EXPLAIN, TX, RAW.
type AdminStmtVal struct {
	Stmt         sqlgen.Statement
	ReturnsRows  bool
}

func (s *AdminStmtVal) ToSQL() string { return s.Stmt.ToSQL() }

// CTEVal wraps a sqlgen.CTE.
type CTEVal struct {
	CTE sqlgen.CTE
}

// WithVal represents a WITH [RECURSIVE] builder waiting for Query/Insert/Update/Delete.
type WithVal struct {
	Recursive bool
	CTEs      []sqlgen.CTE
}

// SetItemVal wraps a sqlgen.SetItem (from `set(col, expr)`).
type SetItemVal struct {
	Item sqlgen.SetItem
}

// UpsertPendingVal represents an `insert(...).OnConflict(...)` awaiting `.DoNothing()` or `.DoUpdate(...)`.
type UpsertPendingVal struct {
	Insert *InsertVal
	Clause sqlgen.UpsertClause
}

// TableSourceVal wraps a custom TableSource (such as a subquery or table-valued function like `json_each(...)`).
type TableSourceVal struct {
	Source sqlgen.TableSource
}

// ExecutableStmt returns the underlying sqlgen.Statement if v is a statement value.
func ExecutableStmt(v any) (sqlgen.Statement, bool) {
	switch x := v.(type) {
	case *QueryVal:
		return x.Q, true
	case *InsertVal:
		return x.Stmt, true
	case *UpdateVal:
		return x.Stmt, true
	case *DeleteVal:
		return x.Stmt, true
	case *CreateTableVal:
		return x.Stmt, true
	case *CreateIndexVal:
		return x.Stmt, true
	case *CreateViewVal:
		return x.Stmt, true
	case *CreateTriggerVal:
		return x.Stmt, true
	case *CreateVTableVal:
		return x.Stmt, true
	case *AlterTableVal:
		return x.Stmt, true
	case *DropVal:
		return x.Stmt, true
	case *AdminStmtVal:
		return x.Stmt, true
	case sqlgen.Statement:
		return x, true
	default:
		return nil, false
	}
}
