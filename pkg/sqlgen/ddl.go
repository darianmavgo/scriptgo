package sqlgen

import (
	"fmt"
	"strings"
)

// ColumnDef describes a column inside CREATE TABLE or ALTER TABLE ADD COLUMN.
type ColumnDef struct {
	GoField       string
	Name          string
	Type          string // INTEGER, REAL, TEXT, BLOB, NUMERIC, ANY
	PrimaryKey    bool
	PKOrder       string // ASC, DESC
	AutoIncrement bool
	NotNull       bool
	NotNullConf   string
	Unique        bool
	UniqueConf    string
	Default       string
	Check         string
	Collate       string
	ForeignKey    string // e.g. "users(id) ON DELETE CASCADE"
	GeneratedExpr string
	GeneratedMode string // STORED or VIRTUAL
}

func (c ColumnDef) ToSQL() string {
	var parts []string
	parts = append(parts, QuoteIdent(c.Name))
	if c.Type != "" {
		parts = append(parts, c.Type)
	}
	if c.PrimaryKey {
		pk := "PRIMARY KEY"
		if c.PKOrder != "" {
			pk += " " + strings.ToUpper(c.PKOrder)
		}
		if c.AutoIncrement {
			pk += " AUTOINCREMENT"
		}
		parts = append(parts, pk)
	}
	if c.NotNull {
		nn := "NOT NULL"
		if c.NotNullConf != "" {
			nn += " ON CONFLICT " + strings.ToUpper(c.NotNullConf)
		}
		parts = append(parts, nn)
	}
	if c.Unique {
		u := "UNIQUE"
		if c.UniqueConf != "" {
			u += " ON CONFLICT " + strings.ToUpper(c.UniqueConf)
		}
		parts = append(parts, u)
	}
	if c.Default != "" {
		parts = append(parts, "DEFAULT "+c.Default)
	}
	if c.Check != "" {
		parts = append(parts, fmt.Sprintf("CHECK (%s)", c.Check))
	}
	if c.Collate != "" {
		parts = append(parts, "COLLATE "+c.Collate)
	}
	if c.ForeignKey != "" {
		fk := strings.TrimSpace(c.ForeignKey)
		if !strings.HasPrefix(strings.ToUpper(fk), "REFERENCES ") {
			fk = "REFERENCES " + fk
		}
		parts = append(parts, fk)
	}
	if c.GeneratedExpr != "" {
		mode := strings.ToUpper(c.GeneratedMode)
		if mode == "" {
			mode = "VIRTUAL"
		}
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", c.GeneratedExpr, mode))
	}
	return strings.Join(parts, " ")
}

// CreateTableStmt represents CREATE [TEMP] TABLE [IF NOT EXISTS] ... [WITHOUT ROWID] [STRICT].
type CreateTableStmt struct {
	Schema       string
	Name         string
	Temp         bool
	IfNotExists  bool
	Columns      []ColumnDef
	Constraints  []string // Table-level PRIMARY KEY(...), UNIQUE(...), CHECK(...), FOREIGN KEY(...)
	WithoutRowID bool
	Strict       bool
	AsQuery      *Query
}

func (s *CreateTableStmt) Clone() *CreateTableStmt {
	cp := *s
	cp.Columns = append([]ColumnDef(nil), s.Columns...)
	cp.Constraints = append([]string(nil), s.Constraints...)
	return &cp
}

func (s *CreateTableStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("CREATE ")
	if s.Temp {
		b.WriteString("TEMP ")
	}
	b.WriteString("TABLE ")
	if s.IfNotExists {
		b.WriteString("IF NOT EXISTS ")
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Name))

	if s.AsQuery != nil {
		b.WriteString(" AS ")
		b.WriteString(s.AsQuery.ToSQL())
		return b.String()
	}

	b.WriteString(" (\n")
	lines := make([]string, 0, len(s.Columns)+len(s.Constraints))
	for _, col := range s.Columns {
		lines = append(lines, "    "+col.ToSQL())
	}
	for _, con := range s.Constraints {
		lines = append(lines, "    "+con)
	}
	b.WriteString(strings.Join(lines, ",\n"))
	b.WriteString("\n)")

	var opts []string
	if s.WithoutRowID {
		opts = append(opts, "WITHOUT ROWID")
	}
	if s.Strict {
		opts = append(opts, "STRICT")
	}
	if len(opts) > 0 {
		b.WriteByte(' ')
		b.WriteString(strings.Join(opts, ", "))
	}
	return b.String()
}

// CreateVirtualTableStmt represents CREATE VIRTUAL TABLE [IF NOT EXISTS] name USING module(args...).
type CreateVirtualTableStmt struct {
	Schema      string
	Name        string
	IfNotExists bool
	Module      string
	Args        []string
}

func (s *CreateVirtualTableStmt) Clone() *CreateVirtualTableStmt {
	cp := *s
	cp.Args = append([]string(nil), s.Args...)
	return &cp
}

func (s *CreateVirtualTableStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("CREATE VIRTUAL TABLE ")
	if s.IfNotExists {
		b.WriteString("IF NOT EXISTS ")
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Name))
	b.WriteString(" USING ")
	b.WriteString(s.Module)
	if len(s.Args) > 0 {
		b.WriteByte('(')
		b.WriteString(strings.Join(s.Args, ", "))
		b.WriteByte(')')
	}
	return b.String()
}

// AlterTableStmt represents SQLite ALTER TABLE operations.
type AlterTableStmt struct {
	Schema string
	Table  string
	Action string // RENAME TO ..., RENAME COLUMN a TO b, ADD COLUMN ..., DROP COLUMN ...
}

func (s *AlterTableStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("ALTER TABLE ")
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Table))
	b.WriteByte(' ')
	b.WriteString(s.Action)
	return b.String()
}

// CreateIndexStmt represents CREATE [UNIQUE] INDEX [IF NOT EXISTS] ... ON table (exprs...) [WHERE ...].
type CreateIndexStmt struct {
	Schema      string
	Name        string
	Unique      bool
	IfNotExists bool
	Table       string
	Columns     []*Expr
	Where       *Expr
}

func (s *CreateIndexStmt) Clone() *CreateIndexStmt {
	cp := *s
	cp.Columns = append([]*Expr(nil), s.Columns...)
	return &cp
}

func (s *CreateIndexStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("CREATE ")
	if s.Unique {
		b.WriteString("UNIQUE ")
	}
	b.WriteString("INDEX ")
	if s.IfNotExists {
		b.WriteString("IF NOT EXISTS ")
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Name))
	b.WriteString(" ON ")
	b.WriteString(QuoteQualified(s.Table))
	b.WriteString(" (")
	for i, c := range s.Columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(c.SQL)
	}
	b.WriteByte(')')
	if s.Where != nil {
		b.WriteString(" WHERE ")
		b.WriteString(s.Where.SQL)
	}
	return b.String()
}

// CreateViewStmt represents CREATE [TEMP] VIEW [IF NOT EXISTS] name [(cols...)] AS SELECT ...
type CreateViewStmt struct {
	Schema      string
	Name        string
	Temp        bool
	IfNotExists bool
	Columns     []string
	Query       *Query
}

func (s *CreateViewStmt) Clone() *CreateViewStmt {
	cp := *s
	cp.Columns = append([]string(nil), s.Columns...)
	return &cp
}

func (s *CreateViewStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("CREATE ")
	if s.Temp {
		b.WriteString("TEMP ")
	}
	b.WriteString("VIEW ")
	if s.IfNotExists {
		b.WriteString("IF NOT EXISTS ")
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Name))
	if len(s.Columns) > 0 {
		b.WriteString(" (")
		for i, c := range s.Columns {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(QuoteIdent(c))
		}
		b.WriteByte(')')
	}
	b.WriteString(" AS ")
	b.WriteString(s.Query.ToSQL())
	return b.String()
}

// CreateTriggerStmt represents CREATE [TEMP] TRIGGER [IF NOT EXISTS] ... BEGIN ... END.
type CreateTriggerStmt struct {
	Schema      string
	Name        string
	Temp        bool
	IfNotExists bool
	Timing      string   // BEFORE, AFTER, INSTEAD OF
	Event       string   // INSERT, DELETE, UPDATE
	UpdateOf    []string // optional columns for UPDATE OF
	Table       string
	ForEachRow  bool
	When        *Expr
	Body        []Statement
}

func (s *CreateTriggerStmt) Clone() *CreateTriggerStmt {
	cp := *s
	cp.UpdateOf = append([]string(nil), s.UpdateOf...)
	cp.Body = append([]Statement(nil), s.Body...)
	return &cp
}

func (s *CreateTriggerStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("CREATE ")
	if s.Temp {
		b.WriteString("TEMP ")
	}
	b.WriteString("TRIGGER ")
	if s.IfNotExists {
		b.WriteString("IF NOT EXISTS ")
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Name))
	if s.Timing != "" {
		b.WriteByte(' ')
		b.WriteString(s.Timing)
	}
	b.WriteByte(' ')
	b.WriteString(s.Event)
	if strings.EqualFold(s.Event, "UPDATE") && len(s.UpdateOf) > 0 {
		b.WriteString(" OF ")
		for i, c := range s.UpdateOf {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(QuoteIdent(c))
		}
	}
	b.WriteString(" ON ")
	b.WriteString(QuoteQualified(s.Table))
	if s.ForEachRow {
		b.WriteString(" FOR EACH ROW")
	}
	if s.When != nil {
		b.WriteString(" WHEN ")
		b.WriteString(s.When.SQL)
	}
	b.WriteString(" BEGIN\n")
	for _, stmt := range s.Body {
		sql := strings.TrimSpace(stmt.ToSQL())
		if !strings.HasSuffix(sql, ";") {
			sql += ";"
		}
		b.WriteString("    ")
		b.WriteString(sql)
		b.WriteByte('\n')
	}
	b.WriteString("END")
	return b.String()
}

// DropStmt represents DROP TABLE|INDEX|VIEW|TRIGGER [IF EXISTS] name.
type DropStmt struct {
	Kind     string // TABLE, INDEX, VIEW, TRIGGER
	Schema   string
	Name     string
	IfExists bool
}

func (s *DropStmt) Clone() *DropStmt {
	cp := *s
	return &cp
}

func (s *DropStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("DROP ")
	b.WriteString(strings.ToUpper(s.Kind))
	b.WriteByte(' ')
	if s.IfExists {
		b.WriteString("IF EXISTS ")
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Name))
	return b.String()
}
