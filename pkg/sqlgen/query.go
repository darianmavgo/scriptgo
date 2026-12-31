package sqlgen

import (
	"fmt"
	"strings"
)

// TableSource represents a FROM / JOIN target: table, schema.table, subquery, or table-valued function.
type TableSource struct {
	Schema     string
	Name       string
	Alias      string
	Subquery   *Query
	Raw        string // e.g. json_each("u"."data")
	IndexedBy  string
	NotIndexed bool
}

func (t TableSource) ToSQL() string {
	var b strings.Builder
	switch {
	case t.Subquery != nil:
		b.WriteByte('(')
		b.WriteString(t.Subquery.ToSQL())
		b.WriteByte(')')
	case t.Raw != "":
		b.WriteString(t.Raw)
	case t.Schema != "":
		b.WriteString(QuoteIdent(t.Schema))
		b.WriteByte('.')
		b.WriteString(QuoteIdent(t.Name))
	default:
		b.WriteString(QuoteQualified(t.Name))
	}
	if t.Alias != "" {
		b.WriteString(" AS ")
		b.WriteString(QuoteIdent(t.Alias))
	}
	if t.IndexedBy != "" {
		b.WriteString(" INDEXED BY ")
		b.WriteString(QuoteIdent(t.IndexedBy))
	} else if t.NotIndexed {
		b.WriteString(" NOT INDEXED")
	}
	return b.String()
}

// JoinClause represents any SQLite JOIN.
type JoinClause struct {
	Type   string // INNER, LEFT, RIGHT, FULL, CROSS, NATURAL INNER, NATURAL LEFT, etc.
	Target TableSource
	On     *Expr
	Using  []string
}

func (j JoinClause) ToSQL() string {
	var b strings.Builder
	b.WriteString(j.Type)
	b.WriteString(" JOIN ")
	b.WriteString(j.Target.ToSQL())
	if j.On != nil {
		b.WriteString(" ON ")
		b.WriteString(j.On.SQL)
	} else if len(j.Using) > 0 {
		cols := make([]string, len(j.Using))
		for i, c := range j.Using {
			cols[i] = QuoteIdent(c)
		}
		b.WriteString(" USING (")
		b.WriteString(strings.Join(cols, ", "))
		b.WriteByte(')')
	}
	return b.String()
}

// CTE represents a Common Table Expression inside WITH [RECURSIVE].
type CTE struct {
	Name         string
	Columns      []string
	Materialized string // "", "MATERIALIZED", "NOT MATERIALIZED"
	Query        *Query
}

func (c CTE) ToSQL() string {
	var b strings.Builder
	b.WriteString(QuoteIdent(c.Name))
	if len(c.Columns) > 0 {
		cols := make([]string, len(c.Columns))
		for i, col := range c.Columns {
			cols[i] = QuoteIdent(col)
		}
		b.WriteByte('(')
		b.WriteString(strings.Join(cols, ", "))
		b.WriteByte(')')
	}
	b.WriteString(" AS ")
	if c.Materialized != "" {
		b.WriteString(c.Materialized)
		b.WriteByte(' ')
	}
	b.WriteByte('(')
	b.WriteString(c.Query.ToSQL())
	b.WriteByte(')')
	return b.String()
}

// NamedWindow represents a WINDOW name AS (...) clause.
type NamedWindow struct {
	Name string
	Spec *WindowSpec
}

// CompoundPart represents UNION / UNION ALL / INTERSECT / EXCEPT chained to a Query.
type CompoundPart struct {
	Op    string // UNION, UNION ALL, INTERSECT, EXCEPT
	Query *Query
}

// Query represents a full SQLite SELECT statement (including CTEs, joins, windows, compounds, VALUES).
type Query struct {
	Recursive bool
	CTEs      []CTE

	IsValues   bool
	ValuesRows [][]*Expr

	Distinct bool
	Columns  []*Expr
	From     *TableSource
	Joins    []JoinClause
	Wheres   []*Expr
	GroupBys []*Expr
	Havings  []*Expr
	Windows  []NamedWindow

	Compounds []CompoundPart
	OrderBys  []*Expr
	LimitExpr *Expr
	Offset    *Expr
}

func NewQuery() *Query {
	return &Query{}
}

func (q *Query) Clone() *Query {
	cp := *q
	cp.CTEs = append([]CTE(nil), q.CTEs...)
	cp.Columns = append([]*Expr(nil), q.Columns...)
	if q.From != nil {
		f := *q.From
		cp.From = &f
	}
	cp.Joins = append([]JoinClause(nil), q.Joins...)
	cp.Wheres = append([]*Expr(nil), q.Wheres...)
	cp.GroupBys = append([]*Expr(nil), q.GroupBys...)
	cp.Havings = append([]*Expr(nil), q.Havings...)
	cp.Windows = append([]NamedWindow(nil), q.Windows...)
	cp.Compounds = append([]CompoundPart(nil), q.Compounds...)
	cp.OrderBys = append([]*Expr(nil), q.OrderBys...)
	if q.ValuesRows != nil {
		cp.ValuesRows = make([][]*Expr, len(q.ValuesRows))
		for i, r := range q.ValuesRows {
			cp.ValuesRows[i] = append([]*Expr(nil), r...)
		}
	}
	return &cp
}

func (q *Query) ToSQL() string {
	var b strings.Builder

	if len(q.CTEs) > 0 {
		b.WriteString("WITH ")
		if q.Recursive {
			b.WriteString("RECURSIVE ")
		}
		for i, c := range q.CTEs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.ToSQL())
		}
		b.WriteByte(' ')
	}

	if q.IsValues {
		b.WriteString("VALUES ")
		for i, row := range q.ValuesRows {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteByte('(')
			for j, cell := range row {
				if j > 0 {
					b.WriteString(", ")
				}
				b.WriteString(cell.SQL)
			}
			b.WriteByte(')')
		}
	} else {
		b.WriteString("SELECT ")
		if q.Distinct {
			b.WriteString("DISTINCT ")
		}
		if len(q.Columns) == 0 {
			b.WriteByte('*')
		} else {
			for i, col := range q.Columns {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(col.SQL)
			}
		}

		if q.From != nil {
			b.WriteString(" FROM ")
			b.WriteString(q.From.ToSQL())
		}

		for _, j := range q.Joins {
			b.WriteByte(' ')
			b.WriteString(j.ToSQL())
		}

		if len(q.Wheres) > 0 {
			b.WriteString(" WHERE ")
			for i, w := range q.Wheres {
				if i > 0 {
					b.WriteString(" AND ")
				}
				b.WriteString(w.SQL)
			}
		}

		if len(q.GroupBys) > 0 {
			b.WriteString(" GROUP BY ")
			for i, g := range q.GroupBys {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(g.SQL)
			}
		}

		if len(q.Havings) > 0 {
			b.WriteString(" HAVING ")
			for i, h := range q.Havings {
				if i > 0 {
					b.WriteString(" AND ")
				}
				b.WriteString(h.SQL)
			}
		}

		if len(q.Windows) > 0 {
			b.WriteString(" WINDOW ")
			for i, w := range q.Windows {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(fmt.Sprintf("%s AS (%s)", QuoteIdent(w.Name), w.Spec.ToSQL()))
			}
		}
	}

	for _, comp := range q.Compounds {
		b.WriteByte(' ')
		b.WriteString(comp.Op)
		b.WriteByte(' ')
		b.WriteString(comp.Query.ToSQL())
	}

	if len(q.OrderBys) > 0 {
		b.WriteString(" ORDER BY ")
		for i, o := range q.OrderBys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(o.SQL)
		}
	}

	if q.LimitExpr != nil {
		b.WriteString(" LIMIT ")
		b.WriteString(q.LimitExpr.SQL)
		if q.Offset != nil {
			b.WriteString(" OFFSET ")
			b.WriteString(q.Offset.SQL)
		}
	} else if q.Offset != nil {
		b.WriteString(" LIMIT -1 OFFSET ")
		b.WriteString(q.Offset.SQL)
	}

	return b.String()
}
