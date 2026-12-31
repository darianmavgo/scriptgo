package sqlgen

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Statement is any SQLite SQL statement that can compile to SQL text.
type Statement interface {
	ToSQL() string
}

// QuoteIdent quotes a SQLite identifier safely with double quotes.
// Special tokens like "*" are left unquoted.
func QuoteIdent(name string) string {
	if name == "*" {
		return "*"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// QuoteQualified quotes a potentially dotted identifier like "schema.table" or "t.col".
// Special trigger tables NEW and OLD are preserved without breaking SQLite syntax.
func QuoteQualified(name string) string {
	if name == "*" {
		return "*"
	}
	parts := strings.Split(name, ".")
	for i, p := range parts {
		if p == "*" {
			continue
		}
		if i == 0 && (p == "NEW" || p == "OLD" || p == "excluded") {
			parts[i] = p
			continue
		}
		parts[i] = QuoteIdent(p)
	}
	return strings.Join(parts, ".")
}

// FormatLiteral formats a Go value into a safely escaped SQLite SQL literal.
func FormatLiteral(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case bool:
		if x {
			return "1"
		}
		return "0"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case []byte:
		return "X'" + strings.ToUpper(hex.EncodeToString(x)) + "'"
	case *Expr:
		if x == nil {
			return "NULL"
		}
		return x.SQL
	case Expr:
		return x.SQL
	default:
		return "'" + strings.ReplaceAll(fmt.Sprint(v), "'", "''") + "'"
	}
}

// Expr represents a compiled SQLite SQL expression fragment with fluent SQL modifiers.
type Expr struct {
	SQL string
}

func RawExpr(sql string) *Expr {
	return &Expr{SQL: sql}
}

func ColExpr(table, column string) *Expr {
	if table == "" {
		return &Expr{SQL: QuoteQualified(column)}
	}
	if table == "NEW" || table == "OLD" || table == "excluded" {
		if column == "*" {
			return &Expr{SQL: table + ".*"}
		}
		return &Expr{SQL: table + "." + QuoteIdent(column)}
	}
	if column == "*" {
		return &Expr{SQL: QuoteQualified(table) + ".*"}
	}
	return &Expr{SQL: QuoteQualified(table) + "." + QuoteIdent(column)}
}

func LitExpr(v any) *Expr {
	return &Expr{SQL: FormatLiteral(v)}
}

func ParamExpr(name string) *Expr {
	if name == "" {
		return &Expr{SQL: "?"}
	}
	if strings.HasPrefix(name, ":") || strings.HasPrefix(name, "$") || strings.HasPrefix(name, "@") {
		return &Expr{SQL: name}
	}
	return &Expr{SQL: ":" + name}
}

func BinaryExpr(left *Expr, op string, right *Expr) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s %s %s)", left.SQL, op, right.SQL)}
}

func UnaryExpr(op string, x *Expr) *Expr {
	if op == "NOT" {
		return &Expr{SQL: fmt.Sprintf("(NOT %s)", x.SQL)}
	}
	return &Expr{SQL: fmt.Sprintf("(%s%s)", op, x.SQL)}
}

func FuncExpr(name string, args []*Expr) *Expr {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = a.SQL
	}
	return &Expr{SQL: fmt.Sprintf("%s(%s)", name, strings.Join(parts, ", "))}
}

func TupleExpr(items []*Expr) *Expr {
	parts := make([]string, len(items))
	for i, a := range items {
		parts[i] = a.SQL
	}
	return &Expr{SQL: "(" + strings.Join(parts, ", ") + ")"}
}

func (e *Expr) String() string { return e.SQL }
func (e *Expr) ToSQL() string  { return e.SQL }

func (e *Expr) As(alias string) *Expr {
	return &Expr{SQL: fmt.Sprintf("%s AS %s", e.SQL, QuoteIdent(alias))}
}

func (e *Expr) Asc() *Expr        { return &Expr{SQL: e.SQL + " ASC"} }
func (e *Expr) Desc() *Expr       { return &Expr{SQL: e.SQL + " DESC"} }
func (e *Expr) NullsFirst() *Expr { return &Expr{SQL: e.SQL + " NULLS FIRST"} }
func (e *Expr) NullsLast() *Expr  { return &Expr{SQL: e.SQL + " NULLS LAST"} }

func (e *Expr) IsNull() *Expr    { return &Expr{SQL: fmt.Sprintf("(%s IS NULL)", e.SQL)} }
func (e *Expr) IsNotNull() *Expr { return &Expr{SQL: fmt.Sprintf("(%s IS NOT NULL)", e.SQL)} }

func (e *Expr) Is(other *Expr) *Expr    { return BinaryExpr(e, "IS", other) }
func (e *Expr) IsNot(other *Expr) *Expr { return BinaryExpr(e, "IS NOT", other) }

func (e *Expr) Like(pat *Expr) *Expr    { return BinaryExpr(e, "LIKE", pat) }
func (e *Expr) NotLike(pat *Expr) *Expr { return BinaryExpr(e, "NOT LIKE", pat) }
func (e *Expr) LikeEscape(pat, esc *Expr) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s LIKE %s ESCAPE %s)", e.SQL, pat.SQL, esc.SQL)}
}

func (e *Expr) Glob(pat *Expr) *Expr      { return BinaryExpr(e, "GLOB", pat) }
func (e *Expr) NotGlob(pat *Expr) *Expr   { return BinaryExpr(e, "NOT GLOB", pat) }
func (e *Expr) Regexp(pat *Expr) *Expr    { return BinaryExpr(e, "REGEXP", pat) }
func (e *Expr) NotRegexp(pat *Expr) *Expr { return BinaryExpr(e, "NOT REGEXP", pat) }
func (e *Expr) Match(pat *Expr) *Expr     { return BinaryExpr(e, "MATCH", pat) }
func (e *Expr) NotMatch(pat *Expr) *Expr  { return BinaryExpr(e, "NOT MATCH", pat) }

func (e *Expr) Between(lo, hi *Expr) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s BETWEEN %s AND %s)", e.SQL, lo.SQL, hi.SQL)}
}
func (e *Expr) NotBetween(lo, hi *Expr) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s NOT BETWEEN %s AND %s)", e.SQL, lo.SQL, hi.SQL)}
}

func (e *Expr) In(items []*Expr) *Expr {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.SQL
	}
	return &Expr{SQL: fmt.Sprintf("(%s IN (%s))", e.SQL, strings.Join(parts, ", "))}
}

func (e *Expr) NotIn(items []*Expr) *Expr {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.SQL
	}
	return &Expr{SQL: fmt.Sprintf("(%s NOT IN (%s))", e.SQL, strings.Join(parts, ", "))}
}

func (e *Expr) InQuery(q *Query) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s IN (%s))", e.SQL, q.ToSQL())}
}

func (e *Expr) NotInQuery(q *Query) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s NOT IN (%s))", e.SQL, q.ToSQL())}
}

func (e *Expr) Collate(collation string) *Expr {
	return &Expr{SQL: fmt.Sprintf("(%s COLLATE %s)", e.SQL, collation)}
}

func (e *Expr) Cast(sqlType string) *Expr {
	return &Expr{SQL: fmt.Sprintf("CAST(%s AS %s)", e.SQL, sqlType)}
}

func (e *Expr) Filter(cond *Expr) *Expr {
	return &Expr{SQL: fmt.Sprintf("%s FILTER (WHERE %s)", e.SQL, cond.SQL)}
}

func (e *Expr) Over(spec *WindowSpec) *Expr {
	return &Expr{SQL: fmt.Sprintf("%s OVER (%s)", e.SQL, spec.ToSQL())}
}

func (e *Expr) OverNamed(winName string) *Expr {
	return &Expr{SQL: fmt.Sprintf("%s OVER %s", e.SQL, QuoteIdent(winName))}
}

func (e *Expr) JsonGet(path *Expr) *Expr  { return BinaryExpr(e, "->", path) }
func (e *Expr) JsonText(path *Expr) *Expr { return BinaryExpr(e, "->>", path) }

// CaseExpr builds SQLite CASE ... WHEN ... THEN ... ELSE ... END expressions.
type CaseExpr struct {
	Target   *Expr
	Branches []CaseBranch
	ElseExpr *Expr
}

type CaseBranch struct {
	Cond *Expr
	Then *Expr
}

func NewCase(target *Expr) *CaseExpr {
	return &CaseExpr{Target: target}
}

func (c *CaseExpr) clone() *CaseExpr {
	cp := *c
	cp.Branches = append([]CaseBranch(nil), c.Branches...)
	return &cp
}

func (c *CaseExpr) When(cond, then *Expr) *CaseExpr {
	cp := c.clone()
	cp.Branches = append(cp.Branches, CaseBranch{Cond: cond, Then: then})
	return cp
}

func (c *CaseExpr) Else(e *Expr) *CaseExpr {
	cp := c.clone()
	cp.ElseExpr = e
	return cp
}

func (c *CaseExpr) ToExpr() *Expr {
	var b strings.Builder
	b.WriteString("CASE")
	if c.Target != nil {
		b.WriteByte(' ')
		b.WriteString(c.Target.SQL)
	}
	for _, br := range c.Branches {
		b.WriteString(" WHEN ")
		b.WriteString(br.Cond.SQL)
		b.WriteString(" THEN ")
		b.WriteString(br.Then.SQL)
	}
	if c.ElseExpr != nil {
		b.WriteString(" ELSE ")
		b.WriteString(c.ElseExpr.SQL)
	}
	b.WriteString(" END")
	return &Expr{SQL: b.String()}
}

// WindowSpec represents a SQLite window definition:
// [base] [PARTITION BY ...] [ORDER BY ...] [ROWS|RANGE|GROUPS BETWEEN ... AND ...] [EXCLUDE ...]
type WindowSpec struct {
	BaseName    string
	Partitions  []*Expr
	Orders      []*Expr
	FrameMode   string // ROWS, RANGE, GROUPS
	FrameStart  string
	FrameEnd    string
	ExcludeMode string // NO OTHERS, CURRENT ROW, GROUP, TIES
}

func NewWindowSpec() *WindowSpec {
	return &WindowSpec{}
}

func (w *WindowSpec) clone() *WindowSpec {
	cp := *w
	cp.Partitions = append([]*Expr(nil), w.Partitions...)
	cp.Orders = append([]*Expr(nil), w.Orders...)
	return &cp
}

func (w *WindowSpec) Base(name string) *WindowSpec {
	cp := w.clone()
	cp.BaseName = name
	return cp
}

func (w *WindowSpec) PartitionBy(exprs ...*Expr) *WindowSpec {
	cp := w.clone()
	cp.Partitions = append(cp.Partitions, exprs...)
	return cp
}

func (w *WindowSpec) OrderBy(exprs ...*Expr) *WindowSpec {
	cp := w.clone()
	cp.Orders = append(cp.Orders, exprs...)
	return cp
}

func (w *WindowSpec) Frame(mode, start, end string) *WindowSpec {
	cp := w.clone()
	cp.FrameMode = strings.ToUpper(mode)
	cp.FrameStart = start
	cp.FrameEnd = end
	return cp
}

func (w *WindowSpec) Exclude(mode string) *WindowSpec {
	cp := w.clone()
	cp.ExcludeMode = strings.ToUpper(mode)
	return cp
}

func (w *WindowSpec) ToSQL() string {
	var parts []string
	if w.BaseName != "" {
		parts = append(parts, QuoteIdent(w.BaseName))
	}
	if len(w.Partitions) > 0 {
		ps := make([]string, len(w.Partitions))
		for i, p := range w.Partitions {
			ps[i] = p.SQL
		}
		parts = append(parts, "PARTITION BY "+strings.Join(ps, ", "))
	}
	if len(w.Orders) > 0 {
		os := make([]string, len(w.Orders))
		for i, o := range w.Orders {
			os[i] = o.SQL
		}
		parts = append(parts, "ORDER BY "+strings.Join(os, ", "))
	}
	if w.FrameMode != "" {
		if w.FrameEnd != "" {
			parts = append(parts, fmt.Sprintf("%s BETWEEN %s AND %s", w.FrameMode, w.FrameStart, w.FrameEnd))
		} else {
			parts = append(parts, fmt.Sprintf("%s %s", w.FrameMode, w.FrameStart))
		}
	}
	if w.ExcludeMode != "" {
		parts = append(parts, "EXCLUDE "+w.ExcludeMode)
	}
	return strings.Join(parts, " ")
}
