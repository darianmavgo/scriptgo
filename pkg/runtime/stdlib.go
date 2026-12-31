package runtime

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"math"
	"os"
	"strings"

	"scriptgo/pkg/sqlgen"
)

func (e *Engine) getStdlibModule(name string) (*ModuleVal, bool) {
	switch name {
	case "fmt":
		return e.buildFmtModule(), true
	case "sql":
		return e.buildSQLModule(), true
	case "strings":
		return e.buildStringsModule(), true
	case "math":
		return e.buildMathModule(), true
	case "json":
		return e.buildJSONModule(), true
	case "os":
		return e.buildOSModule(), true
	default:
		return nil, false
	}
}

func (e *Engine) buildFmtModule() *ModuleVal {
	return &ModuleVal{
		Name: "fmt",
		Exports: map[string]any{
			"Println": &BuiltinVal{Name: "fmt.Println", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				vals, err := e.evalArgs(args, env)
				if err != nil {
					return nil, err
				}
				strs := make([]string, len(vals))
				for i, v := range vals {
					strs[i] = formatDisplay(v)
				}
				fmt.Fprintln(e.Stdout, strings.Join(strs, " "))
				return nil, nil
			}},
			"Print": &BuiltinVal{Name: "fmt.Print", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				vals, err := e.evalArgs(args, env)
				if err != nil {
					return nil, err
				}
				for _, v := range vals {
					fmt.Fprint(e.Stdout, formatDisplay(v))
				}
				return nil, nil
			}},
			"Printf": &BuiltinVal{Name: "fmt.Printf", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				vals, err := e.evalArgs(args, env)
				if err != nil {
					return nil, err
				}
				if len(vals) == 0 {
					return nil, nil
				}
				format := fmt.Sprint(vals[0])
				fmt.Fprintf(e.Stdout, format, vals[1:]...)
				return nil, nil
			}},
			"Sprintf": &BuiltinVal{Name: "fmt.Sprintf", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				vals, err := e.evalArgs(args, env)
				if err != nil {
					return nil, err
				}
				if len(vals) == 0 {
					return "", nil
				}
				format := fmt.Sprint(vals[0])
				return fmt.Sprintf(format, vals[1:]...), nil
			}},
			"PrintTable": &BuiltinVal{Name: "fmt.PrintTable", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				if len(args) != 1 {
					return nil, fmt.Errorf("fmt.PrintTable expects 1 argument (query or []Row)")
				}
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				var rows []*RowVal
				switch x := v.(type) {
				case *QueryVal:
					if e.EmitOnly {
						e.emitStmt(x.Q)
						return nil, nil
					}
					rows, err = e.queryRows(x.Q.ToSQL())
					if err != nil {
						return nil, err
					}
				case *AdminStmtVal:
					if e.EmitOnly {
						e.emitStmt(x.Stmt)
						return nil, nil
					}
					rows, err = e.queryRows(x.Stmt.ToSQL())
					if err != nil {
						return nil, err
					}
				case []any:
					for _, item := range x {
						if r, ok := item.(*RowVal); ok {
							rows = append(rows, r)
						}
					}
				default:
					return nil, fmt.Errorf("fmt.PrintTable expects Query or rows, got %T", v)
				}
				printFormattedTable(e.Stdout, rows)
				return nil, nil
			}},
		},
	}
}

func (e *Engine) buildSQLModule() *ModuleVal {
	return &ModuleVal{
		Name: "sql",
		Exports: map[string]any{
			"Exec": &BuiltinVal{Name: "sql.Exec", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				if len(args) < 1 {
					return nil, fmt.Errorf("sql.Exec expects SQL string or statement")
				}
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				var stmt sqlgen.Statement
				if s, ok := v.(string); ok {
					stmt = &sqlgen.RawStmt{SQL: s}
				} else if st, ok := ExecutableStmt(v); ok {
					stmt = st
				} else {
					return nil, fmt.Errorf("sql.Exec expects string or statement, got %T", v)
				}
				if e.EmitOnly {
					e.emitStmt(stmt)
					return &ResultVal{}, nil
				}
				extra, err := e.evalArgs(args[1:], env)
				if err != nil {
					return nil, err
				}
				return e.execSQL(stmt.ToSQL(), extra...)
			}},
			"Query": &BuiltinVal{Name: "sql.Query", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				if len(args) < 1 {
					return nil, fmt.Errorf("sql.Query expects SQL string or query")
				}
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				var sqlText string
				if s, ok := v.(string); ok {
					sqlText = s
				} else if st, ok := ExecutableStmt(v); ok {
					sqlText = st.ToSQL()
				} else {
					return nil, fmt.Errorf("sql.Query expects string or query, got %T", v)
				}
				if e.EmitOnly {
					e.emitStmt(&sqlgen.RawStmt{SQL: sqlText})
					return []any{}, nil
				}
				extra, err := e.evalArgs(args[1:], env)
				if err != nil {
					return nil, err
				}
				rows, err := e.queryRows(sqlText, extra...)
				if err != nil {
					return nil, err
				}
				out := make([]any, len(rows))
				for i, r := range rows {
					out[i] = r
				}
				return out, nil
			}},
			"RegisterFunc": &BuiltinVal{Name: "sql.RegisterFunc", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				if len(args) != 2 {
					return nil, fmt.Errorf("sql.RegisterFunc expects (name, fn)")
				}
				name, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				fnVal, err := e.EvalExpr(args[1], env)
				if err != nil {
					return nil, err
				}
				fn, ok := fnVal.(*FuncVal)
				if !ok {
					return nil, fmt.Errorf("sql.RegisterFunc second argument must be a function")
				}
				return nil, e.RegisterUDF(name, fn)
			}},
			"Emit": &BuiltinVal{Name: "sql.Emit", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				if len(args) != 1 {
					return nil, fmt.Errorf("sql.Emit expects 1 statement")
				}
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				if st, ok := ExecutableStmt(v); ok {
					return st.ToSQL(), nil
				}
				return fmt.Sprint(v), nil
			}},
		},
	}
}

func (e *Engine) buildStringsModule() *ModuleVal {
	return &ModuleVal{
		Name: "strings",
		Exports: map[string]any{
			"ToUpper": &BuiltinVal{Name: "strings.ToUpper", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				s, err := e.evalStringArg(args[0], env)
				return strings.ToUpper(s), err
			}},
			"ToLower": &BuiltinVal{Name: "strings.ToLower", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				s, err := e.evalStringArg(args[0], env)
				return strings.ToLower(s), err
			}},
			"TrimSpace": &BuiltinVal{Name: "strings.TrimSpace", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				s, err := e.evalStringArg(args[0], env)
				return strings.TrimSpace(s), err
			}},
			"Contains": &BuiltinVal{Name: "strings.Contains", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				a, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := e.evalStringArg(args[1], env)
				return strings.Contains(a, b), err
			}},
			"HasPrefix": &BuiltinVal{Name: "strings.HasPrefix", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				a, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := e.evalStringArg(args[1], env)
				return strings.HasPrefix(a, b), err
			}},
			"HasSuffix": &BuiltinVal{Name: "strings.HasSuffix", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				a, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := e.evalStringArg(args[1], env)
				return strings.HasSuffix(a, b), err
			}},
			"Split": &BuiltinVal{Name: "strings.Split", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				a, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				sep, err := e.evalStringArg(args[1], env)
				if err != nil {
					return nil, err
				}
				parts := strings.Split(a, sep)
				out := make([]any, len(parts))
				for i, p := range parts {
					out[i] = p
				}
				return out, nil
			}},
			"Join": &BuiltinVal{Name: "strings.Join", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				sep, err := e.evalStringArg(args[1], env)
				if err != nil {
					return nil, err
				}
				sl, ok := v.([]any)
				if !ok {
					return nil, fmt.Errorf("strings.Join expects slice")
				}
				parts := make([]string, len(sl))
				for i, it := range sl {
					parts[i] = fmt.Sprint(it)
				}
				return strings.Join(parts, sep), nil
			}},
			"ReplaceAll": &BuiltinVal{Name: "strings.ReplaceAll", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				s, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				old, err := e.evalStringArg(args[1], env)
				if err != nil {
					return nil, err
				}
				nw, err := e.evalStringArg(args[2], env)
				return strings.ReplaceAll(s, old, nw), err
			}},
		},
	}
}

func (e *Engine) buildMathModule() *ModuleVal {
	return &ModuleVal{
		Name: "math",
		Exports: map[string]any{
			"Pi": math.Pi,
			"E":  math.E,
			"Abs": &BuiltinVal{Name: "math.Abs", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.evalFloatArg(args[0], env)
				return math.Abs(v), err
			}},
			"Round": &BuiltinVal{Name: "math.Round", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.evalFloatArg(args[0], env)
				return math.Round(v), err
			}},
			"Floor": &BuiltinVal{Name: "math.Floor", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.evalFloatArg(args[0], env)
				return math.Floor(v), err
			}},
			"Ceil": &BuiltinVal{Name: "math.Ceil", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.evalFloatArg(args[0], env)
				return math.Ceil(v), err
			}},
			"Sqrt": &BuiltinVal{Name: "math.Sqrt", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.evalFloatArg(args[0], env)
				return math.Sqrt(v), err
			}},
			"Pow": &BuiltinVal{Name: "math.Pow", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				a, err := e.evalFloatArg(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := e.evalFloatArg(args[1], env)
				return math.Pow(a, b), err
			}},
		},
	}
}

func (e *Engine) buildJSONModule() *ModuleVal {
	return &ModuleVal{
		Name: "json",
		Exports: map[string]any{
			"Marshal": &BuiltinVal{Name: "json.Marshal", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := json.Marshal(toPlainGo(v))
				return string(b), err
			}},
			"MarshalIndent": &BuiltinVal{Name: "json.MarshalIndent", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				v, err := e.EvalExpr(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := json.MarshalIndent(toPlainGo(v), "", "  ")
				return string(b), err
			}},
			"Unmarshal": &BuiltinVal{Name: "json.Unmarshal", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				s, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				var out any
				if err := json.Unmarshal([]byte(s), &out); err != nil {
					return nil, err
				}
				return out, nil
			}},
		},
	}
}

func (e *Engine) buildOSModule() *ModuleVal {
	return &ModuleVal{
		Name: "os",
		Exports: map[string]any{
			"Getenv": &BuiltinVal{Name: "os.Getenv", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				k, err := e.evalStringArg(args[0], env)
				return os.Getenv(k), err
			}},
			"ReadFile": &BuiltinVal{Name: "os.ReadFile", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				p, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				b, err := os.ReadFile(p)
				return string(b), err
			}},
			"WriteFile": &BuiltinVal{Name: "os.WriteFile", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
				p, err := e.evalStringArg(args[0], env)
				if err != nil {
					return nil, err
				}
				content, err := e.evalStringArg(args[1], env)
				if err != nil {
					return nil, err
				}
				return nil, os.WriteFile(p, []byte(content), 0644)
			}},
		},
	}
}

func toPlainGo(v any) any {
	switch x := v.(type) {
	case *RowVal:
		m := make(map[string]any, len(x.Columns))
		for _, c := range x.Columns {
			m[c] = x.Values[c]
		}
		return m
	case *StructVal:
		return x.Fields
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = toPlainGo(item)
		}
		return out
	default:
		return v
	}
}

func formatDisplay(v any) string {
	if v == nil {
		return "<nil>"
	}
	if st, ok := ExecutableStmt(v); ok {
		return st.ToSQL()
	}
	if e, ok := v.(*sqlgen.Expr); ok {
		return e.SQL
	}
	return fmt.Sprint(v)
}

func printFormattedTable(w interface{ Write([]byte) (int, error) }, rows []*RowVal) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "(0 rows)")
		return
	}
	cols := rows[0].Columns
	widths := make([]int, len(cols))
	for i, c := range cols {
		widths[i] = len(c)
	}
	grid := make([][]string, len(rows))
	for rIdx, r := range rows {
		line := make([]string, len(cols))
		for cIdx, c := range cols {
			val := r.Values[c]
			var s string
			if val == nil {
				s = "NULL"
			} else {
				s = fmt.Sprint(val)
			}
			line[cIdx] = s
			if len(s) > widths[cIdx] {
				widths[cIdx] = len(s)
			}
		}
		grid[rIdx] = line
	}

	writeSep := func() {
		fmt.Fprint(w, "+")
		for _, wd := range widths {
			fmt.Fprint(w, strings.Repeat("-", wd+2)+"+")
		}
		fmt.Fprintln(w)
	}

	writeRow := func(cells []string) {
		fmt.Fprint(w, "|")
		for i, cell := range cells {
			fmt.Fprintf(w, " %-*s |", widths[i], cell)
		}
		fmt.Fprintln(w)
	}

	writeSep()
	writeRow(cols)
	writeSep()
	for _, line := range grid {
		writeRow(line)
	}
	writeSep()
}
