package sqlgen

import (
	"strings"
)

// SetItem represents a column = expr assignment in UPDATE or ON CONFLICT DO UPDATE.
type SetItem struct {
	Column string
	Value  *Expr
}

// UpsertClause represents SQLite ON CONFLICT (...) DO NOTHING | DO UPDATE SET ... [WHERE ...].
type UpsertClause struct {
	TargetCols  []string
	TargetWhere *Expr
	DoNothing   bool
	SetItems    []SetItem
	Where       *Expr
}

func (u UpsertClause) ToSQL() string {
	var b strings.Builder
	b.WriteString("ON CONFLICT")
	if len(u.TargetCols) > 0 {
		cols := make([]string, len(u.TargetCols))
		for i, c := range u.TargetCols {
			cols[i] = QuoteIdent(c)
		}
		b.WriteString(" (")
		b.WriteString(strings.Join(cols, ", "))
		b.WriteByte(')')
		if u.TargetWhere != nil {
			b.WriteString(" WHERE ")
			b.WriteString(u.TargetWhere.SQL)
		}
	}
	if u.DoNothing {
		b.WriteString(" DO NOTHING")
	} else {
		b.WriteString(" DO UPDATE SET ")
		for i, s := range u.SetItems {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(QuoteIdent(s.Column))
			b.WriteString(" = ")
			b.WriteString(s.Value.SQL)
		}
		if u.Where != nil {
			b.WriteString(" WHERE ")
			b.WriteString(u.Where.SQL)
		}
	}
	return b.String()
}

// InsertStmt represents INSERT [OR ...] INTO / REPLACE INTO ... with full UPSERT and RETURNING support.
type InsertStmt struct {
	Recursive     bool
	CTEs          []CTE
	IsReplace     bool
	OrAction      string // ABORT, FAIL, IGNORE, REPLACE, ROLLBACK
	Schema        string
	Table         string
	Alias         string
	Columns       []string
	ValuesRows    [][]*Expr
	SelectQuery   *Query
	DefaultValues bool
	Upserts       []UpsertClause
	Returning     []*Expr
}

func (s *InsertStmt) Clone() *InsertStmt {
	cp := *s
	cp.CTEs = append([]CTE(nil), s.CTEs...)
	cp.Columns = append([]string(nil), s.Columns...)
	cp.Upserts = append([]UpsertClause(nil), s.Upserts...)
	cp.Returning = append([]*Expr(nil), s.Returning...)
	if s.ValuesRows != nil {
		cp.ValuesRows = make([][]*Expr, len(s.ValuesRows))
		for i, r := range s.ValuesRows {
			cp.ValuesRows[i] = append([]*Expr(nil), r...)
		}
	}
	return &cp
}

func (s *InsertStmt) ToSQL() string {
	var b strings.Builder

	if len(s.CTEs) > 0 {
		b.WriteString("WITH ")
		if s.Recursive {
			b.WriteString("RECURSIVE ")
		}
		for i, c := range s.CTEs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.ToSQL())
		}
		b.WriteByte(' ')
	}

	if s.IsReplace {
		b.WriteString("REPLACE INTO ")
	} else {
		b.WriteString("INSERT ")
		if s.OrAction != "" {
			b.WriteString("OR ")
			b.WriteString(strings.ToUpper(s.OrAction))
			b.WriteByte(' ')
		}
		b.WriteString("INTO ")
	}

	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Table))
	if s.Alias != "" {
		b.WriteString(" AS ")
		b.WriteString(QuoteIdent(s.Alias))
	}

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

	switch {
	case s.DefaultValues:
		b.WriteString(" DEFAULT VALUES")
	case s.SelectQuery != nil:
		b.WriteByte(' ')
		b.WriteString(s.SelectQuery.ToSQL())
	default:
		b.WriteString(" VALUES ")
		for i, row := range s.ValuesRows {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteByte('(')
			for j, val := range row {
				if j > 0 {
					b.WriteString(", ")
				}
				b.WriteString(val.SQL)
			}
			b.WriteByte(')')
		}
	}

	for _, u := range s.Upserts {
		b.WriteByte(' ')
		b.WriteString(u.ToSQL())
	}

	if len(s.Returning) > 0 {
		b.WriteString(" RETURNING ")
		for i, r := range s.Returning {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(r.SQL)
		}
	}

	return b.String()
}

// UpdateStmt represents SQLite UPDATE [OR ...] ... SET ... [FROM ...] [WHERE ...] [RETURNING ...].
type UpdateStmt struct {
	Recursive bool
	CTEs      []CTE
	OrAction  string
	Schema    string
	Table     string
	Alias     string
	SetItems  []SetItem
	From      *TableSource
	Joins     []JoinClause
	Wheres    []*Expr
	OrderBys  []*Expr
	LimitExpr *Expr
	Offset    *Expr
	Returning []*Expr
}

func (s *UpdateStmt) Clone() *UpdateStmt {
	cp := *s
	cp.CTEs = append([]CTE(nil), s.CTEs...)
	cp.SetItems = append([]SetItem(nil), s.SetItems...)
	cp.Joins = append([]JoinClause(nil), s.Joins...)
	cp.Wheres = append([]*Expr(nil), s.Wheres...)
	cp.OrderBys = append([]*Expr(nil), s.OrderBys...)
	cp.Returning = append([]*Expr(nil), s.Returning...)
	return &cp
}

func (s *UpdateStmt) ToSQL() string {
	var b strings.Builder

	if len(s.CTEs) > 0 {
		b.WriteString("WITH ")
		if s.Recursive {
			b.WriteString("RECURSIVE ")
		}
		for i, c := range s.CTEs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.ToSQL())
		}
		b.WriteByte(' ')
	}

	b.WriteString("UPDATE ")
	if s.OrAction != "" {
		b.WriteString("OR ")
		b.WriteString(strings.ToUpper(s.OrAction))
		b.WriteByte(' ')
	}
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Table))
	if s.Alias != "" {
		b.WriteString(" AS ")
		b.WriteString(QuoteIdent(s.Alias))
	}

	b.WriteString(" SET ")
	for i, item := range s.SetItems {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(QuoteIdent(item.Column))
		b.WriteString(" = ")
		b.WriteString(item.Value.SQL)
	}

	if s.From != nil {
		b.WriteString(" FROM ")
		b.WriteString(s.From.ToSQL())
		for _, j := range s.Joins {
			b.WriteByte(' ')
			b.WriteString(j.ToSQL())
		}
	}

	if len(s.Wheres) > 0 {
		b.WriteString(" WHERE ")
		for i, w := range s.Wheres {
			if i > 0 {
				b.WriteString(" AND ")
			}
			b.WriteString(w.SQL)
		}
	}

	if len(s.OrderBys) > 0 {
		b.WriteString(" ORDER BY ")
		for i, o := range s.OrderBys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(o.SQL)
		}
	}

	if s.LimitExpr != nil {
		b.WriteString(" LIMIT ")
		b.WriteString(s.LimitExpr.SQL)
		if s.Offset != nil {
			b.WriteString(" OFFSET ")
			b.WriteString(s.Offset.SQL)
		}
	}

	if len(s.Returning) > 0 {
		b.WriteString(" RETURNING ")
		for i, r := range s.Returning {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(r.SQL)
		}
	}

	return b.String()
}

// DeleteStmt represents SQLite DELETE FROM ... [WHERE ...] [RETURNING ...].
type DeleteStmt struct {
	Recursive bool
	CTEs      []CTE
	Schema    string
	Table     string
	Alias     string
	Wheres    []*Expr
	OrderBys  []*Expr
	LimitExpr *Expr
	Offset    *Expr
	Returning []*Expr
}

func (s *DeleteStmt) Clone() *DeleteStmt {
	cp := *s
	cp.CTEs = append([]CTE(nil), s.CTEs...)
	cp.Wheres = append([]*Expr(nil), s.Wheres...)
	cp.OrderBys = append([]*Expr(nil), s.OrderBys...)
	cp.Returning = append([]*Expr(nil), s.Returning...)
	return &cp
}

func (s *DeleteStmt) ToSQL() string {
	var b strings.Builder

	if len(s.CTEs) > 0 {
		b.WriteString("WITH ")
		if s.Recursive {
			b.WriteString("RECURSIVE ")
		}
		for i, c := range s.CTEs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.ToSQL())
		}
		b.WriteByte(' ')
	}

	b.WriteString("DELETE FROM ")
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(QuoteQualified(s.Table))
	if s.Alias != "" {
		b.WriteString(" AS ")
		b.WriteString(QuoteIdent(s.Alias))
	}

	if len(s.Wheres) > 0 {
		b.WriteString(" WHERE ")
		for i, w := range s.Wheres {
			if i > 0 {
				b.WriteString(" AND ")
			}
			b.WriteString(w.SQL)
		}
	}

	if len(s.OrderBys) > 0 {
		b.WriteString(" ORDER BY ")
		for i, o := range s.OrderBys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(o.SQL)
		}
	}

	if s.LimitExpr != nil {
		b.WriteString(" LIMIT ")
		b.WriteString(s.LimitExpr.SQL)
		if s.Offset != nil {
			b.WriteString(" OFFSET ")
			b.WriteString(s.Offset.SQL)
		}
	}

	if len(s.Returning) > 0 {
		b.WriteString(" RETURNING ")
		for i, r := range s.Returning {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(r.SQL)
		}
	}

	return b.String()
}
