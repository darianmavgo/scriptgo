package runtime

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"scriptgo/pkg/sqlgen"
)

// CompileSQLExpr compiles a Go AST expression into a SQLite SQL *sqlgen.Expr.
// Identifiers bound in env to Go values are lifted safely as SQL literals;
// TableVals and aliases become qualified column references; Go operators become SQLite operators.
func (e *Engine) CompileSQLExpr(expr ast.Expr, env *Env) (*sqlgen.Expr, error) {
	if expr == nil {
		return sqlgen.RawExpr("NULL"), nil
	}

	switch x := expr.(type) {
	case *ast.ParenExpr:
		inner, err := e.CompileSQLExpr(x.X, env)
		if err != nil {
			return nil, err
		}
		return sqlgen.RawExpr("(" + inner.SQL + ")"), nil

	case *ast.BasicLit:
		return compileBasicLitSQL(x)

	case *ast.Ident:
		return e.compileIdentSQL(x, env)

	case *ast.UnaryExpr:
		return e.compileUnarySQL(x, env)

	case *ast.BinaryExpr:
		return e.compileBinarySQL(x, env)

	case *ast.SelectorExpr:
		return e.compileSelectorSQL(x, env)

	case *ast.CallExpr:
		return e.compileCallSQL(x, env)

	case *ast.IndexExpr:
		// Allow indexing a Go slice/map variable inside SQL expressions, e.g., ids[0] or cfg["min"]
		val, err := e.EvalExpr(x, env)
		if err != nil {
			return nil, err
		}
		return e.valueToSQLExpr(val)

	case *ast.CompositeLit:
		val, err := e.EvalExpr(x, env)
		if err != nil {
			return nil, err
		}
		return e.valueToSQLExpr(val)

	default:
		val, err := e.EvalExpr(expr, env)
		if err != nil {
			return nil, err
		}
		return e.valueToSQLExpr(val)
	}
}

func compileBasicLitSQL(lit *ast.BasicLit) (*sqlgen.Expr, error) {
	switch lit.Kind {
	case token.INT:
		n, err := strconv.ParseInt(lit.Value, 0, 64)
		if err != nil {
			return sqlgen.RawExpr(lit.Value), nil
		}
		return sqlgen.LitExpr(n), nil
	case token.FLOAT:
		f, err := strconv.ParseFloat(lit.Value, 64)
		if err != nil {
			return sqlgen.RawExpr(lit.Value), nil
		}
		return sqlgen.LitExpr(f), nil
	case token.STRING:
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			s = strings.Trim(lit.Value, `"`+"`")
		}
		return sqlgen.LitExpr(s), nil
	case token.CHAR:
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			s = strings.Trim(lit.Value, "'")
		}
		return sqlgen.LitExpr(s), nil
	default:
		return sqlgen.RawExpr(lit.Value), nil
	}
}

func (e *Engine) compileIdentSQL(id *ast.Ident, env *Env) (*sqlgen.Expr, error) {
	switch id.Name {
	case "true":
		return sqlgen.LitExpr(true), nil
	case "false":
		return sqlgen.LitExpr(false), nil
	case "nil":
		return sqlgen.LitExpr(nil), nil
	case "NEW", "OLD", "excluded":
		return sqlgen.RawExpr(id.Name), nil
	}

	if v, ok := env.Get(id.Name); ok {
		switch tv := v.(type) {
		case *TableVal:
			return sqlgen.RawExpr(sqlgen.QuoteQualified(tv.Qualifier())), nil
		case *sqlgen.Expr:
			return tv, nil
		case *sqlgen.CaseExpr:
			return tv.ToExpr(), nil
		case *QueryVal:
			return sqlgen.RawExpr("(" + tv.Q.ToSQL() + ")"), nil
		case *BuiltinVal, *FuncVal, *ModuleVal, *NamespaceVal, *SchemaVal:
			// Treat bare identifier as a column name if used as a value (e.g. a column named "total" or "count")
			return sqlgen.ColExpr("", id.Name), nil
		default:
			return e.valueToSQLExpr(v)
		}
	}

	// Unbound identifier in SQL context -> SQLite column name
	return sqlgen.ColExpr("", id.Name), nil
}

func (e *Engine) compileUnarySQL(u *ast.UnaryExpr, env *Env) (*sqlgen.Expr, error) {
	inner, err := e.CompileSQLExpr(u.X, env)
	if err != nil {
		return nil, err
	}
	switch u.Op {
	case token.NOT:
		return sqlgen.UnaryExpr("NOT", inner), nil
	case token.SUB:
		return sqlgen.UnaryExpr("-", inner), nil
	case token.ADD:
		return sqlgen.UnaryExpr("+", inner), nil
	case token.XOR:
		return sqlgen.UnaryExpr("~", inner), nil
	default:
		return nil, fmt.Errorf("unsupported unary SQL operator %s", u.Op)
	}
}

func (e *Engine) compileBinarySQL(b *ast.BinaryExpr, env *Env) (*sqlgen.Expr, error) {
	// Special handling for == nil / != nil -> IS NULL / IS NOT NULL
	if b.Op == token.EQL || b.Op == token.NEQ {
		if id, ok := b.Y.(*ast.Ident); ok && id.Name == "nil" {
			left, err := e.CompileSQLExpr(b.X, env)
			if err != nil {
				return nil, err
			}
			if b.Op == token.EQL {
				return left.IsNull(), nil
			}
			return left.IsNotNull(), nil
		}
		if id, ok := b.X.(*ast.Ident); ok && id.Name == "nil" {
			right, err := e.CompileSQLExpr(b.Y, env)
			if err != nil {
				return nil, err
			}
			if b.Op == token.EQL {
				return right.IsNull(), nil
			}
			return right.IsNotNull(), nil
		}
	}

	left, err := e.CompileSQLExpr(b.X, env)
	if err != nil {
		return nil, err
	}
	right, err := e.CompileSQLExpr(b.Y, env)
	if err != nil {
		return nil, err
	}

	var op string
	switch b.Op {
	case token.LAND:
		op = "AND"
	case token.LOR:
		op = "OR"
	case token.EQL:
		op = "="
	case token.NEQ:
		op = "!="
	case token.LSS:
		op = "<"
	case token.LEQ:
		op = "<="
	case token.GTR:
		op = ">"
	case token.GEQ:
		op = ">="
	case token.ADD:
		op = "+"
	case token.SUB:
		op = "-"
	case token.MUL:
		op = "*"
	case token.QUO:
		op = "/"
	case token.REM:
		op = "%"
	case token.AND:
		op = "&"
	case token.OR:
		op = "|"
	case token.SHL:
		op = "<<"
	case token.SHR:
		op = ">>"
	default:
		return nil, fmt.Errorf("unsupported binary SQL operator %s", b.Op)
	}
	return sqlgen.BinaryExpr(left, op, right), nil
}

func (e *Engine) compileSelectorSQL(sel *ast.SelectorExpr, env *Env) (*sqlgen.Expr, error) {
	if id, ok := sel.X.(*ast.Ident); ok {
		if id.Name == "NEW" || id.Name == "OLD" || id.Name == "excluded" {
			return sqlgen.ColExpr(id.Name, sel.Sel.Name), nil
		}
		if v, exists := env.Get(id.Name); exists {
			switch tv := v.(type) {
			case *TableVal:
				col := tv.ColumnName(sel.Sel.Name)
				if e.unqualifyTbl != "" && strings.EqualFold(tv.Name, e.unqualifyTbl) {
					return sqlgen.ColExpr("", col), nil
				}
				return sqlgen.ColExpr(tv.Qualifier(), col), nil
			case *ModuleVal:
				if exp, ok := tv.Exports[sel.Sel.Name]; ok {
					return e.valueToSQLExpr(exp)
				}
			case *StructVal:
				if fv, ok := tv.Fields[sel.Sel.Name]; ok {
					return e.valueToSQLExpr(fv)
				}
			case *RowVal:
				if rv, ok := tv.Values[sel.Sel.Name]; ok {
					return e.valueToSQLExpr(rv)
				}
			case *SchemaVal:
				return sqlgen.RawExpr(sqlgen.QuoteIdent(tv.Name) + "." + sqlgen.QuoteIdent(sel.Sel.Name)), nil
			}
		}
		// Unbound prefix -> table alias selector (e.g. o.total -> "o"."total")
		return sqlgen.ColExpr(id.Name, sel.Sel.Name), nil
	}

	// Chained selector like archive.orders.total -> "archive"."orders"."total"
	if innerSel, ok := sel.X.(*ast.SelectorExpr); ok {
		left, err := e.compileSelectorSQL(innerSel, env)
		if err != nil {
			return nil, err
		}
		return sqlgen.RawExpr(left.SQL + "." + sqlgen.QuoteIdent(sel.Sel.Name)), nil
	}

	left, err := e.CompileSQLExpr(sel.X, env)
	if err != nil {
		return nil, err
	}
	return sqlgen.RawExpr(left.SQL + "." + sqlgen.QuoteIdent(sel.Sel.Name)), nil
}

func (e *Engine) compileCallSQL(call *ast.CallExpr, env *Env) (*sqlgen.Expr, error) {
	// 1. Method call on an expression or builder: receiver.Method(args...)
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		// Check if receiver is a module or namespace (e.g. helpers.Discount(...) or strings.ToUpper(...))
		if id, isIdent := sel.X.(*ast.Ident); isIdent {
			if v, exists := env.Get(id.Name); exists {
				switch rec := v.(type) {
				case *ModuleVal:
					val, err := e.callModuleMethod(rec, sel.Sel.Name, call.Args, env)
					if err != nil {
						return nil, err
					}
					return e.valueToSQLExpr(val)
				case *TableVal:
					if sel.Sel.Name == "Star" {
						return sqlgen.ColExpr(rec.Qualifier(), "*"), nil
					}
				}
			}
		}

		// Check if receiver evaluates to a CaseExpr (e.g. caseWhen(...).When(...).Else(...))
		if isCaseExprChain(sel.X) {
			v, err := e.EvalExpr(call, env)
			if err != nil {
				return nil, err
			}
			return e.valueToSQLExpr(v)
		}

		// Handle table alias Star(): o.Star() -> "o".*
		if sel.Sel.Name == "Star" && len(call.Args) == 0 {
			if id, isIdent := sel.X.(*ast.Ident); isIdent {
				if v, exists := env.Get(id.Name); exists {
					if tv, ok := v.(*TableVal); ok {
						return sqlgen.ColExpr(tv.Qualifier(), "*"), nil
					}
				}
				return sqlgen.ColExpr(id.Name, "*"), nil
			}
		}

		recv, err := e.CompileSQLExpr(sel.X, env)
		if err != nil {
			return nil, err
		}
		return e.compileExprMethodSQL(recv, sel.Sel.Name, call.Args, env)
	}

	// 2. Direct function call: name(args...)
	if id, ok := call.Fun.(*ast.Ident); ok {
		switch id.Name {
		case "raw", "sqlExpr":
			if len(call.Args) != 1 {
				return nil, fmt.Errorf("%s expects 1 string argument", id.Name)
			}
			s, err := e.evalStringArg(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			return sqlgen.RawExpr(s), nil

		case "val":
			if len(call.Args) != 1 {
				return nil, fmt.Errorf("val expects 1 argument")
			}
			v, err := e.EvalExpr(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			return e.valueToSQLExpr(v)

		case "col":
			if len(call.Args) == 1 {
				s, err := e.evalStringArg(call.Args[0], env)
				if err != nil {
					return nil, err
				}
				return sqlgen.ColExpr("", s), nil
			}
			if len(call.Args) == 2 {
				t, err := e.evalStringArg(call.Args[0], env)
				if err != nil {
					return nil, err
				}
				c, err := e.evalStringArg(call.Args[1], env)
				if err != nil {
					return nil, err
				}
				return sqlgen.ColExpr(t, c), nil
			}
			return nil, fmt.Errorf("col expects 1 or 2 string arguments")

		case "star":
			if len(call.Args) == 0 {
				return sqlgen.RawExpr("*"), nil
			}
			t, err := e.evalStringArg(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			return sqlgen.ColExpr(t, "*"), nil

		case "param":
			if len(call.Args) == 0 {
				return sqlgen.ParamExpr(""), nil
			}
			name, err := e.evalStringArg(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			return sqlgen.ParamExpr(name), nil

		case "distinct":
			if len(call.Args) != 1 {
				return nil, fmt.Errorf("distinct expects 1 argument")
			}
			inner, err := e.CompileSQLExpr(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			return sqlgen.RawExpr("DISTINCT " + inner.SQL), nil

		case "cast":
			if len(call.Args) != 2 {
				return nil, fmt.Errorf("cast expects (expr, sqlType)")
			}
			inner, err := e.CompileSQLExpr(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			sqlType, err := e.evalStringArg(call.Args[1], env)
			if err != nil {
				return nil, err
			}
			return inner.Cast(sqlType), nil

		case "concat":
			if len(call.Args) < 2 {
				return nil, fmt.Errorf("concat expects at least 2 arguments")
			}
			parts := make([]string, len(call.Args))
			for i, a := range call.Args {
				ae, err := e.CompileSQLExpr(a, env)
				if err != nil {
					return nil, err
				}
				parts[i] = ae.SQL
			}
			return sqlgen.RawExpr("(" + strings.Join(parts, " || ") + ")"), nil

		case "tuple":
			items := make([]*sqlgen.Expr, len(call.Args))
			for i, a := range call.Args {
				ae, err := e.CompileSQLExpr(a, env)
				if err != nil {
					return nil, err
				}
				items[i] = ae
			}
			return sqlgen.TupleExpr(items), nil

		case "caseWhen", "caseOf":
			v, err := e.EvalExpr(call, env)
			if err != nil {
				return nil, err
			}
			return e.valueToSQLExpr(v)

		case "exists", "notExists":
			if len(call.Args) != 1 {
				return nil, fmt.Errorf("%s expects 1 query argument", id.Name)
			}
			v, err := e.EvalExpr(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			qv, ok := v.(*QueryVal)
			if !ok {
				return nil, fmt.Errorf("%s argument must be a query", id.Name)
			}
			if id.Name == "exists" {
				return sqlgen.RawExpr("EXISTS (" + qv.Q.ToSQL() + ")"), nil
			}
			return sqlgen.RawExpr("NOT EXISTS (" + qv.Q.ToSQL() + ")"), nil

		case "subquery":
			if len(call.Args) != 1 {
				return nil, fmt.Errorf("subquery expects 1 query argument")
			}
			v, err := e.EvalExpr(call.Args[0], env)
			if err != nil {
				return nil, err
			}
			qv, ok := v.(*QueryVal)
			if !ok {
				return nil, fmt.Errorf("subquery argument must be a query")
			}
			return sqlgen.RawExpr("(" + qv.Q.ToSQL() + ")"), nil

		case "raise":
			if len(call.Args) == 1 {
				act, err := e.evalStringArg(call.Args[0], env)
				if err != nil {
					return nil, err
				}
				if strings.EqualFold(act, "IGNORE") {
					return sqlgen.RawExpr("RAISE(IGNORE)"), nil
				}
				return nil, fmt.Errorf("raise(%q) requires a message argument", act)
			}
			if len(call.Args) == 2 {
				act, err := e.evalStringArg(call.Args[0], env)
				if err != nil {
					return nil, err
				}
				msg, err := e.evalStringArg(call.Args[1], env)
				if err != nil {
					return nil, err
				}
				return sqlgen.RawExpr(fmt.Sprintf("RAISE(%s, %s)", strings.ToUpper(act), sqlgen.FormatLiteral(msg))), nil
			}
			return nil, fmt.Errorf("raise expects (action, message) or (\"IGNORE\")")

		case "raiseIgnore":
			return sqlgen.RawExpr("RAISE(IGNORE)"), nil

		case "from", "selectExpr", "with", "withRecursive", "values":
			// Scalar subquery directly inside an expression!
			v, err := e.EvalExpr(call, env)
			if err != nil {
				return nil, err
			}
			return e.valueToSQLExpr(v)
		}

		// If the function is a registered SQLite UDF, emit it as a SQL function call!
		if _, isUDF := e.udfs[strings.ToLower(id.Name)]; !isUDF {
			// Check if it's a ScriptGo macro/helper function that returns a *sqlgen.Expr or *QueryVal
			if fnVal, ok := env.Get(id.Name); ok {
				if fn, isFn := fnVal.(*FuncVal); isFn && !e.isSQLiteBuiltinName(id.Name) {
					// If any argument can only be compiled as SQL (unbound column), emit as SQL call unless it's a query helper.
					res, err := e.tryCallGoHelper(fn, call.Args, env)
					if err == nil {
						if exprVal, err2 := e.valueToSQLExpr(res); err2 == nil {
							return exprVal, nil
						}
					}
				}
			}
		}

		// Generic SQLite function call (covers ALL SQLite scalar, aggregate, window, math, date, JSON, FTS5 functions & UDFs!)
		sqlArgs := make([]*sqlgen.Expr, len(call.Args))
		for i, a := range call.Args {
			if lit, isLit := a.(*ast.BasicLit); isLit && lit.Kind == token.STRING && (lit.Value == `"*"` || lit.Value == "`*`") {
				sqlArgs[i] = sqlgen.RawExpr("*")
				continue
			}
			ae, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			sqlArgs[i] = ae
		}
		return sqlgen.FuncExpr(id.Name, sqlArgs), nil
	}

	// Fallback: evaluate as Go expression
	v, err := e.EvalExpr(call, env)
	if err != nil {
		return nil, err
	}
	return e.valueToSQLExpr(v)
}

func (e *Engine) compileExprMethodSQL(recv *sqlgen.Expr, method string, args []ast.Expr, env *Env) (*sqlgen.Expr, error) {
	switch method {
	case "As":
		alias, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.As(alias), nil
	case "Asc":
		return recv.Asc(), nil
	case "Desc":
		return recv.Desc(), nil
	case "NullsFirst":
		return recv.NullsFirst(), nil
	case "NullsLast":
		return recv.NullsLast(), nil
	case "IsNull":
		return recv.IsNull(), nil
	case "IsNotNull":
		return recv.IsNotNull(), nil
	case "Is":
		other, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Is(other), nil
	case "IsNot":
		other, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.IsNot(other), nil
	case "Like":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Like(pat), nil
	case "NotLike":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.NotLike(pat), nil
	case "LikeEscape":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		esc, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		return recv.LikeEscape(pat, esc), nil
	case "Glob":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Glob(pat), nil
	case "NotGlob":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.NotGlob(pat), nil
	case "Regexp":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Regexp(pat), nil
	case "NotRegexp":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.NotRegexp(pat), nil
	case "Match":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Match(pat), nil
	case "NotMatch":
		pat, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.NotMatch(pat), nil
	case "Between":
		lo, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		hi, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		return recv.Between(lo, hi), nil
	case "NotBetween":
		lo, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		hi, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		return recv.NotBetween(lo, hi), nil
	case "In", "NotIn":
		neg := method == "NotIn"
		if len(args) == 1 {
			if v, err := e.EvalExpr(args[0], env); err == nil {
				if qv, ok := v.(*QueryVal); ok {
					if neg {
						return recv.NotInQuery(qv.Q), nil
					}
					return recv.InQuery(qv.Q), nil
				}
				if slice, ok := v.([]any); ok {
					items := make([]*sqlgen.Expr, len(slice))
					for i, sv := range slice {
						items[i] = sqlgen.LitExpr(sv)
					}
					if neg {
						return recv.NotIn(items), nil
					}
					return recv.In(items), nil
				}
			}
		}
		items := make([]*sqlgen.Expr, len(args))
		for i, a := range args {
			ae, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			items[i] = ae
		}
		if neg {
			return recv.NotIn(items), nil
		}
		return recv.In(items), nil
	case "Collate":
		c, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Collate(c), nil
	case "Cast":
		t, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Cast(t), nil
	case "Filter":
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.Filter(cond), nil
	case "Over":
		if len(args) == 0 {
			return recv.Over(sqlgen.NewWindowSpec()), nil
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		switch w := v.(type) {
		case *sqlgen.WindowSpec:
			return recv.Over(w), nil
		case string:
			return recv.OverNamed(w), nil
		default:
			return nil, fmt.Errorf("Over expects WindowSpec or window name string, got %T", v)
		}
	case "JsonGet":
		p, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.JsonGet(p), nil
	case "JsonText":
		p, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return recv.JsonText(p), nil
	default:
		return nil, fmt.Errorf("unknown SQL expression method .%s()", method)
	}
}

func (e *Engine) valueToSQLExpr(v any) (*sqlgen.Expr, error) {
	switch x := v.(type) {
	case *sqlgen.Expr:
		return x, nil
	case *sqlgen.CaseExpr:
		return x.ToExpr(), nil
	case *QueryVal:
		return sqlgen.RawExpr("(" + x.Q.ToSQL() + ")"), nil
	case *TableVal:
		return sqlgen.RawExpr(sqlgen.QuoteQualified(x.Qualifier())), nil
	default:
		return sqlgen.LitExpr(v), nil
	}
}

func isCaseExprChain(expr ast.Expr) bool {
	switch x := expr.(type) {
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok {
			return id.Name == "caseWhen" || id.Name == "caseOf"
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			return isCaseExprChain(sel.X)
		}
	}
	return false
}

func (e *Engine) tryCallGoHelper(fn *FuncVal, argExprs []ast.Expr, env *Env) (any, error) {
	vals := make([]any, len(argExprs))
	for i, a := range argExprs {
		v, err := e.EvalExpr(a, env)
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	return e.callFuncVal(fn, vals)
}

func (e *Engine) isSQLiteBuiltinName(name string) bool {
	switch strings.ToLower(name) {
	case "count", "sum", "avg", "min", "max", "total", "group_concat",
		"coalesce", "ifnull", "nullif", "iif", "typeof", "length", "lower", "upper",
		"substr", "substring", "trim", "ltrim", "rtrim", "replace", "instr", "printf", "format",
		"abs", "round", "random", "sign", "ceil", "ceiling", "floor", "sqrt", "pow", "power",
		"date", "time", "datetime", "julianday", "unixepoch", "strftime", "timediff",
		"json", "json_extract", "json_object", "json_array", "json_group_array", "json_group_object",
		"json_set", "json_insert", "json_replace", "json_remove", "json_type", "json_valid", "json_array_length",
		"row_number", "rank", "dense_rank", "ntile", "lag", "lead", "first_value", "last_value", "nth_value",
		"percent_rank", "cume_dist", "bm25", "highlight", "snippet":
		return true
	}
	return false
}
