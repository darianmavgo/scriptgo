package runtime

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"scriptgo/pkg/sqlgen"
)

// installBuiltins populates the global environment with Go and SQLite ScriptGo builtins.
func (e *Engine) installBuiltins(env *Env) {
	// Special SQLite trigger / upsert table qualifiers
	env.SetLocal("NEW", &TableVal{Name: "NEW"})
	env.SetLocal("OLD", &TableVal{Name: "OLD"})
	env.SetLocal("excluded", &TableVal{Name: "excluded"})

	// DDL Builder namespaces: create.*, alter.*, drop.*
	env.SetLocal("create", &NamespaceVal{Name: "create"})
	env.SetLocal("alter", &NamespaceVal{Name: "alter"})
	env.SetLocal("drop", &NamespaceVal{Name: "drop"})

	// Table reference constructor: table("users") or table("archive", "users")
	env.SetLocal("table", &BuiltinVal{Name: "table", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 1 {
			name, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			return &TableVal{Name: name}, nil
		}
		if len(args) == 2 {
			schema, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			name, err := e.evalStringArg(args[1], env)
			if err != nil {
				return nil, err
			}
			return &TableVal{Schema: schema, Name: name}, nil
		}
		return nil, fmt.Errorf("table expects 1 or 2 arguments")
	}})

	// Table-valued function source: tvf("json_each", u.data) or tvf("generate_series", 1, 10)
	env.SetLocal("tvf", &BuiltinVal{Name: "tvf", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("tvf expects (funcName, args...)")
		}
		fnName, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		sqlArgs := make([]*sqlgen.Expr, len(args)-1)
		for i, a := range args[1:] {
			ae, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			sqlArgs[i] = ae
		}
		return &TableSourceVal{Source: sqlgen.TableSource{Raw: sqlgen.FuncExpr(fnName, sqlArgs).SQL}}, nil
	}})

	// Query builders (from, Get, Select, selectExpr)
	env.SetLocal("from", &BuiltinVal{Name: "from", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("from expects 1 argument (table, subquery, or string)")
		}
		if cl, ok := args[0].(*ast.CompositeLit); ok && cl.Type != nil {
			if qv, ok, err := e.tryBuildStructProjectionQuery(cl, env); err != nil {
				return nil, err
			} else if ok {
				return qv, nil
			}
		}
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		q := sqlgen.NewQuery()
		q.From = &src
		return &QueryVal{Q: q}, nil
	}})

	getFn := &BuiltinVal{Name: "Get", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 0 {
			return &QueryVal{Q: sqlgen.NewQuery()}, nil
		}
		if len(args) == 1 {
			if cl, ok := args[0].(*ast.CompositeLit); ok && cl.Type != nil {
				if qv, ok, err := e.tryBuildStructProjectionQuery(cl, env); err != nil {
					return nil, err
				} else if ok {
					return qv, nil
				}
			}
		}
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		q := sqlgen.NewQuery()
		q.From = &src
		if len(args) > 1 {
			cols := make([]*sqlgen.Expr, len(args)-1)
			for i, a := range args[1:] {
				ex, err := e.compileSelectCol(a, env)
				if err != nil {
					return nil, err
				}
				cols[i] = ex
			}
			q.Columns = cols
		}
		return &QueryVal{Q: q}, nil
	}}
	env.SetLocal("Get", getFn)
	env.SetLocal("get", getFn)
	env.SetLocal("Select", getFn)

	for _, clauseName := range []string{"GroupBy", "group", "Having", "having", "OrderBy", "order", "Limit", "limit", "Offset", "offset"} {
		cn := clauseName
		env.SetLocal(cn, &BuiltinVal{Name: cn, Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
			return nil, fmt.Errorf("%s requires a preceding From block", cn)
		}})
	}

	env.SetLocal("selectExpr", &BuiltinVal{Name: "selectExpr", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		q := sqlgen.NewQuery()
		for _, a := range args {
			ex, err := e.compileSelectCol(a, env)
			if err != nil {
				return nil, err
			}
			q.Columns = append(q.Columns, ex)
		}
		return &QueryVal{Q: q}, nil
	}})

	env.SetLocal("values", &BuiltinVal{Name: "values", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		q := sqlgen.NewQuery()
		q.IsValues = true
		for _, a := range args {
			v, err := e.EvalExpr(a, env)
			if err != nil {
				return nil, err
			}
			sl, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("values expects row slices, got %T", v)
			}
			row := make([]*sqlgen.Expr, len(sl))
			for i, cell := range sl {
				ex, err := e.valueToSQLExpr(cell)
				if err != nil {
					return nil, err
				}
				row[i] = ex
			}
			q.ValuesRows = append(q.ValuesRows, row)
		}
		return &QueryVal{Q: q}, nil
	}})

	// CTEs: cte("name", query) or cte("name", []string{"c1", "c2"}, query)
	env.SetLocal("cte", &BuiltinVal{Name: "cte", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 2 && len(args) != 3 {
			return nil, fmt.Errorf("cte expects (name, query) or (name, cols, query)")
		}
		name, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		var cols []string
		var qArg ast.Expr
		if len(args) == 2 {
			qArg = args[1]
		} else {
			cv, err := e.EvalExpr(args[1], env)
			if err != nil {
				return nil, err
			}
			cols, err = toStringSlice(cv)
			if err != nil {
				return nil, err
			}
			qArg = args[2]
		}
		qvRaw, err := e.EvalExpr(qArg, env)
		if err != nil {
			return nil, err
		}
		qv, ok := qvRaw.(*QueryVal)
		if !ok {
			return nil, fmt.Errorf("cte query must be a Query, got %T", qvRaw)
		}
		return &CTEVal{CTE: sqlgen.CTE{Name: name, Columns: cols, Query: qv.Q}}, nil
	}})

	env.SetLocal("with", &BuiltinVal{Name: "with", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return e.buildWith(false, args, env)
	}})
	env.SetLocal("withRecursive", &BuiltinVal{Name: "withRecursive", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return e.buildWith(true, args, env)
	}})

	// DML builders: insert/Insert, replaceInto, Set (upsert), update/Update, deleteFrom/Delete, set
	insertFn := &BuiltinVal{Name: "insert", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("insert expects 1 table argument")
		}
		tbl, err := e.evalTableRef(args[0], env)
		if err != nil {
			return nil, err
		}
		return &InsertVal{
			Table: tbl,
			Stmt: &sqlgen.InsertStmt{
				Schema: tbl.Schema,
				Table:  tbl.Name,
				Alias:  tbl.Alias,
			},
		}, nil
	}}
	env.SetLocal("insert", insertFn)
	env.SetLocal("Insert", insertFn)

	replaceFn := &BuiltinVal{Name: "replaceInto", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("replaceInto expects 1 table argument")
		}
		tbl, err := e.evalTableRef(args[0], env)
		if err != nil {
			return nil, err
		}
		return &InsertVal{
			Table: tbl,
			Stmt: &sqlgen.InsertStmt{
				IsReplace: true,
				Schema:    tbl.Schema,
				Table:     tbl.Name,
				Alias:     tbl.Alias,
			},
		}, nil
	}}
	env.SetLocal("replaceInto", replaceFn)

	updateFn := &BuiltinVal{Name: "update", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("update expects 1 table argument")
		}
		tbl, err := e.evalTableRef(args[0], env)
		if err != nil {
			return nil, err
		}
		return &UpdateVal{
			Table: tbl,
			Stmt: &sqlgen.UpdateStmt{
				Schema: tbl.Schema,
				Table:  tbl.Name,
				Alias:  tbl.Alias,
			},
		}, nil
	}}
	env.SetLocal("update", updateFn)
	env.SetLocal("Update", updateFn)

	deleteFromFn := &BuiltinVal{Name: "deleteFrom", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("deleteFrom expects 1 table argument")
		}
		tbl, err := e.evalTableRef(args[0], env)
		if err != nil {
			return nil, err
		}
		return &DeleteVal{
			Table: tbl,
			Stmt: &sqlgen.DeleteStmt{
				Schema: tbl.Schema,
				Table:  tbl.Name,
				Alias:  tbl.Alias,
			},
		}, nil
	}}
	env.SetLocal("deleteFrom", deleteFromFn)
	env.SetLocal("Delete", deleteFromFn)

	setFn := &BuiltinVal{Name: "set", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 1 {
			// Set(table) -> Upsert (INSERT OR REPLACE INTO table ...)
			tbl, err := e.evalTableRef(args[0], env)
			if err != nil {
				return nil, err
			}
			return &InsertVal{
				Table: tbl,
				Stmt: &sqlgen.InsertStmt{
					OrAction: "REPLACE",
					Schema:   tbl.Schema,
					Table:    tbl.Name,
					Alias:    tbl.Alias,
				},
			}, nil
		}
		if len(args) != 2 {
			return nil, fmt.Errorf("set expects (column, expr) or Set(table)")
		}
		colName, err := e.extractColumnName(args[0], env)
		if err != nil {
			return nil, err
		}
		valExpr, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		return &SetItemVal{Item: sqlgen.SetItem{Column: colName, Value: valExpr}}, nil
	}}
	env.SetLocal("set", setFn)
	env.SetLocal("Set", setFn)

	// SQL expression helpers usable outside query calls too
	env.SetLocal("expr", &BuiltinVal{Name: "expr", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("expr expects 1 argument")
		}
		return e.CompileSQLExpr(args[0], env)
	}})
	env.SetLocal("raw", &BuiltinVal{Name: "raw", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("raw expects 1 string argument")
		}
		s, err := e.evalStringArg(args[0], env)
		return sqlgen.RawExpr(s), err
	}})
	env.SetLocal("rawStmt", &BuiltinVal{Name: "rawStmt", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("rawStmt expects 1 string argument")
		}
		s, err := e.evalStringArg(args[0], env)
		return &AdminStmtVal{Stmt: &sqlgen.RawStmt{SQL: s}}, err
	}})
	env.SetLocal("col", &BuiltinVal{Name: "col", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 1 {
			s, err := e.evalStringArg(args[0], env)
			return sqlgen.ColExpr("", s), err
		}
		t, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		c, err := e.evalStringArg(args[1], env)
		return sqlgen.ColExpr(t, c), err
	}})
	env.SetLocal("star", &BuiltinVal{Name: "star", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 0 {
			return sqlgen.RawExpr("*"), nil
		}
		t, err := e.evalStringArg(args[0], env)
		return sqlgen.ColExpr(t, "*"), err
	}})
	env.SetLocal("param", &BuiltinVal{Name: "param", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 0 {
			return sqlgen.ParamExpr(""), nil
		}
		s, err := e.evalStringArg(args[0], env)
		return sqlgen.ParamExpr(s), err
	}})

	// Window spec helpers
	env.SetLocal("window", &BuiltinVal{Name: "window", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return sqlgen.NewWindowSpec(), nil
	}})
	env.SetLocal("partitionBy", &BuiltinVal{Name: "partitionBy", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		exprs, err := e.compileSQLExprs(args, env)
		if err != nil {
			return nil, err
		}
		return sqlgen.NewWindowSpec().PartitionBy(exprs...), nil
	}})

	// CASE expression builders
	env.SetLocal("caseWhen", &BuiltinVal{Name: "caseWhen", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("caseWhen expects (cond, thenExpr)")
		}
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		then, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		return sqlgen.NewCase(nil).When(cond, then), nil
	}})
	env.SetLocal("caseOf", &BuiltinVal{Name: "caseOf", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("caseOf expects 1 target expression")
		}
		target, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return sqlgen.NewCase(target), nil
	}})

	// SQLite Administration & Transaction builtins
	env.SetLocal("pragma", &BuiltinVal{Name: "pragma", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) < 1 || len(args) > 2 {
			return nil, fmt.Errorf("pragma expects (name) or (name, value)")
		}
		name, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		st := &sqlgen.PragmaStmt{Name: name}
		if len(args) == 2 {
			v, err := e.EvalExpr(args[1], env)
			if err != nil {
				return nil, err
			}
			st.HasVal = true
			switch x := v.(type) {
			case bool:
				if x {
					st.Value = "ON"
				} else {
					st.Value = "OFF"
				}
			case int64:
				st.Value = strconv.FormatInt(x, 10)
			case float64:
				st.Value = strconv.FormatFloat(x, 'g', -1, 64)
			case string:
				st.Value = x
			default:
				st.Value = fmt.Sprint(x)
			}
		}
		return &AdminStmtVal{Stmt: st, ReturnsRows: !st.HasVal}, nil
	}})

	env.SetLocal("pragmaCall", &BuiltinVal{Name: "pragmaCall", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("pragmaCall expects (name, arg)")
		}
		name, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		v, err := e.EvalExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		st := &sqlgen.PragmaStmt{Name: name, HasVal: true, IsCall: true, Value: sqlgen.FormatLiteral(v)}
		return &AdminStmtVal{Stmt: st, ReturnsRows: true}, nil
	}})

	env.SetLocal("attach", &BuiltinVal{Name: "attach", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("attach expects (filePath, schemaName)")
		}
		fp, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		sc, err := e.evalStringArg(args[1], env)
		if err != nil {
			return nil, err
		}
		return &AdminStmtVal{Stmt: &sqlgen.AttachStmt{FilePath: fp, Schema: sc}}, nil
	}})

	env.SetLocal("detach", &BuiltinVal{Name: "detach", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("detach expects (schemaName)")
		}
		sc, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return &AdminStmtVal{Stmt: &sqlgen.DetachStmt{Schema: sc}}, nil
	}})

	env.SetLocal("vacuum", &BuiltinVal{Name: "vacuum", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		st := &sqlgen.VacuumStmt{}
		if len(args) == 1 {
			sc, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			st.Schema = sc
		}
		return &AdminStmtVal{Stmt: st}, nil
	}})

	env.SetLocal("vacuumInto", &BuiltinVal{Name: "vacuumInto", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("vacuumInto expects (filePath)")
		}
		fp, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return &AdminStmtVal{Stmt: &sqlgen.VacuumStmt{IntoFile: fp}}, nil
	}})

	env.SetLocal("analyze", &BuiltinVal{Name: "analyze", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		st := &sqlgen.AnalyzeStmt{}
		if len(args) == 1 {
			v, err := e.EvalExpr(args[0], env)
			if err != nil {
				return nil, err
			}
			if tv, ok := v.(*TableVal); ok {
				st.Target = tv.Name
			} else {
				st.Target = fmt.Sprint(v)
			}
		}
		return &AdminStmtVal{Stmt: st}, nil
	}})

	env.SetLocal("reindex", &BuiltinVal{Name: "reindex", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		st := &sqlgen.ReindexStmt{}
		if len(args) == 1 {
			v, err := e.EvalExpr(args[0], env)
			if err != nil {
				return nil, err
			}
			if tv, ok := v.(*TableVal); ok {
				st.Target = tv.Name
			} else {
				st.Target = fmt.Sprint(v)
			}
		}
		return &AdminStmtVal{Stmt: st}, nil
	}})

	env.SetLocal("explain", &BuiltinVal{Name: "explain", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("explain expects 1 statement")
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		st, ok := ExecutableStmt(v)
		if !ok {
			return nil, fmt.Errorf("explain expects a SQL statement, got %T", v)
		}
		return &AdminStmtVal{Stmt: &sqlgen.ExplainStmt{QueryPlan: false, Inner: st}, ReturnsRows: true}, nil
	}})

	env.SetLocal("explainQueryPlan", &BuiltinVal{Name: "explainQueryPlan", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("explainQueryPlan expects 1 statement")
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		st, ok := ExecutableStmt(v)
		if !ok {
			return nil, fmt.Errorf("explainQueryPlan expects a SQL statement, got %T", v)
		}
		return &AdminStmtVal{Stmt: &sqlgen.ExplainStmt{QueryPlan: true, Inner: st}, ReturnsRows: true}, nil
	}})

	// Explicit transaction statements
	env.SetLocal("begin", &BuiltinVal{Name: "begin", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		mode := ""
		if len(args) == 1 {
			m, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			mode = m
		}
		return &AdminStmtVal{Stmt: &sqlgen.TxStmt{Kind: "BEGIN", Mode: mode}}, nil
	}})
	env.SetLocal("commit", &BuiltinVal{Name: "commit", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return &AdminStmtVal{Stmt: &sqlgen.TxStmt{Kind: "COMMIT"}}, nil
	}})
	env.SetLocal("rollback", &BuiltinVal{Name: "rollback", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		name := ""
		if len(args) == 1 {
			n, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			name = n
		}
		return &AdminStmtVal{Stmt: &sqlgen.TxStmt{Kind: "ROLLBACK", Name: name}}, nil
	}})
	env.SetLocal("release", &BuiltinVal{Name: "release", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("release expects savepoint name")
		}
		n, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return &AdminStmtVal{Stmt: &sqlgen.TxStmt{Kind: "RELEASE", Name: n}}, nil
	}})

	// Scoped Go-idiomatic transactions: tx(func() { ... }), txImmediate(func() { ... }), savepoint("sp", func() { ... })
	env.SetLocal("tx", &BuiltinVal{Name: "tx", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return e.runScopedTx("", args, env)
	}})
	env.SetLocal("txDeferred", &BuiltinVal{Name: "txDeferred", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return e.runScopedTx("DEFERRED", args, env)
	}})
	env.SetLocal("txImmediate", &BuiltinVal{Name: "txImmediate", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return e.runScopedTx("IMMEDIATE", args, env)
	}})
	env.SetLocal("txExclusive", &BuiltinVal{Name: "txExclusive", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		return e.runScopedTx("EXCLUSIVE", args, env)
	}})
	env.SetLocal("savepoint", &BuiltinVal{Name: "savepoint", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 1 {
			name, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			return &AdminStmtVal{Stmt: &sqlgen.TxStmt{Kind: "SAVEPOINT", Name: name}}, nil
		}
		if len(args) == 2 {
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
				return nil, fmt.Errorf("savepoint second arg must be a function")
			}
			return nil, e.runSavepointBlock(name, fn)
		}
		return nil, fmt.Errorf("savepoint expects (name) or (name, func())")
	}})

	// Standard Go builtins
	env.SetLocal("len", &BuiltinVal{Name: "len", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("len expects 1 argument")
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		switch x := v.(type) {
		case string:
			return int64(len(x)), nil
		case []any:
			return int64(len(x)), nil
		case map[string]any:
			return int64(len(x)), nil
		case *RowVal:
			return int64(len(x.Columns)), nil
		case nil:
			return int64(0), nil
		default:
			return nil, fmt.Errorf("len not supported for %T", v)
		}
	}})

	env.SetLocal("append", &BuiltinVal{Name: "append", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("append expects at least 1 argument")
		}
		vals, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		var base []any
		if vals[0] != nil {
			sl, ok := vals[0].([]any)
			if !ok {
				return nil, fmt.Errorf("append first argument must be a slice, got %T", vals[0])
			}
			base = append([]any(nil), sl...)
		}
		return append(base, vals[1:]...), nil
	}})

	env.SetLocal("delete", &BuiltinVal{Name: "delete", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 1 {
			tbl, err := e.evalTableRef(args[0], env)
			if err != nil {
				return nil, err
			}
			return &DeleteVal{
				Table: tbl,
				Stmt: &sqlgen.DeleteStmt{
					Schema: tbl.Schema,
					Table:  tbl.Name,
					Alias:  tbl.Alias,
				},
			}, nil
		}
		if len(args) != 2 {
			return nil, fmt.Errorf("delete expects (map, key) or (table)")
		}
		mv, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		k, err := e.evalStringArg(args[1], env)
		if err != nil {
			return nil, err
		}
		if m, ok := mv.(map[string]any); ok {
			delete(m, k)
		}
		return nil, nil
	}})

	env.SetLocal("make", &BuiltinVal{Name: "make", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("make expects type argument")
		}
		switch args[0].(type) {
		case *ast.MapType:
			return map[string]any{}, nil
		case *ast.ArrayType:
			n := int64(0)
			if len(args) >= 2 {
				v, err := e.EvalExpr(args[1], env)
				if err != nil {
					return nil, err
				}
				n, _ = toInt64(v)
			}
			return make([]any, n), nil
		default:
			return []any{}, nil
		}
	}})

	env.SetLocal("int", &BuiltinVal{Name: "int", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		n, ok := toInt64(v)
		if !ok {
			if s, isStr := v.(string); isStr {
				n, err = strconv.ParseInt(strings.TrimSpace(s), 10, 64)
				return n, err
			}
			return nil, fmt.Errorf("cannot convert %T to int", v)
		}
		return n, nil
	}})
	env.SetLocal("int64", env.Vars["int"])

	env.SetLocal("float64", &BuiltinVal{Name: "float64", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		f, ok := toFloat64(v)
		if !ok {
			if s, isStr := v.(string); isStr {
				f, err = strconv.ParseFloat(strings.TrimSpace(s), 64)
				return f, err
			}
			return nil, fmt.Errorf("cannot convert %T to float64", v)
		}
		return f, nil
	}})

	env.SetLocal("string", &BuiltinVal{Name: "string", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		if b, ok := v.([]byte); ok {
			return string(b), nil
		}
		return fmt.Sprint(v), nil
	}})

	env.SetLocal("bool", &BuiltinVal{Name: "bool", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return isTruthy(v), nil
	}})

	env.SetLocal("panic", &BuiltinVal{Name: "panic", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("panic")
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("panic: %v", v)
	}})

	env.SetLocal("println", &BuiltinVal{Name: "println", Fn: func(e *Engine, env *Env, args []ast.Expr) (any, error) {
		vals, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = formatDisplay(v)
		}
		fmt.Fprintln(e.Stdout, strings.Join(parts, " "))
		return nil, nil
	}})
}

func (e *Engine) buildWith(recursive bool, args []ast.Expr, env *Env) (*WithVal, error) {
	w := &WithVal{Recursive: recursive}
	for _, a := range args {
		v, err := e.EvalExpr(a, env)
		if err != nil {
			return nil, err
		}
		cv, ok := v.(*CTEVal)
		if !ok {
			return nil, fmt.Errorf("with expects cte(...) arguments, got %T", v)
		}
		w.CTEs = append(w.CTEs, cv.CTE)
	}
	return w, nil
}

// tryBuildStructProjectionQuery handles `Get(Person{LastName, FirstName, DOB, Job.SalaryScale})`
// and `from(Person{...})`, compiling each element as a SQL projection and auto-joining
// any other TableVals referenced (e.g. Job.SalaryScale).
func (e *Engine) tryBuildStructProjectionQuery(cl *ast.CompositeLit, env *Env) (*QueryVal, bool, error) {
	tvRaw, err := e.EvalExpr(cl.Type, env)
	if err != nil {
		return nil, false, nil
	}
	baseTbl, ok := tvRaw.(*TableVal)
	if !ok {
		return nil, false, nil
	}

	q := sqlgen.NewQuery()
	src := baseTbl.ToSource()
	q.From = &src

	joined := map[string]bool{baseTbl.Name: true}
	var joinTables []*TableVal

	for _, elt := range cl.Elts {
		// Unqualified identifier inside Person{FirstName, DOB} -> Person.FirstName
		if id, isIdent := elt.(*ast.Ident); isIdent {
			if _, exists := env.Get(id.Name); !exists {
				q.Columns = append(q.Columns, sqlgen.ColExpr(baseTbl.Qualifier(), baseTbl.ColumnName(id.Name)))
				continue
			}
		}

		// Track any other TableVal referenced in selectors (e.g. Job.SalaryScale)
		ast.Inspect(elt, func(n ast.Node) bool {
			if sel, isSel := n.(*ast.SelectorExpr); isSel {
				if id, isID := sel.X.(*ast.Ident); isID {
					if v, exists := env.Get(id.Name); exists {
						if otherTbl, isTbl := v.(*TableVal); isTbl && !joined[otherTbl.Name] {
							joined[otherTbl.Name] = true
							joinTables = append(joinTables, otherTbl)
						}
					}
				}
			}
			return true
		})

		ex, err := e.CompileSQLExpr(elt, env)
		if err != nil {
			return nil, true, err
		}
		q.Columns = append(q.Columns, ex)
	}

	for _, jt := range joinTables {
		jc := sqlgen.JoinClause{
			Type:   "INNER",
			Target: jt.ToSource(),
			On:     inferFKJoinCondition(baseTbl, jt),
		}
		q.Joins = append(q.Joins, jc)
	}

	return &QueryVal{Q: q}, true, nil
}

// inferFKJoinCondition checks if either table declares a `fk:"other(col)"` tag
// pointing to the other table and returns `a.fk_col = b.pk_col` if found.
func inferFKJoinCondition(a, b *TableVal) *sqlgen.Expr {
	if cond := findFKBetween(a, b); cond != nil {
		return cond
	}
	return findFKBetween(b, a)
}

func findFKBetween(fromTbl, toTbl *TableVal) *sqlgen.Expr {
	for _, col := range fromTbl.Columns {
		if col.ForeignKey == "" {
			continue
		}
		fk := strings.TrimSpace(col.ForeignKey)
		// Strip optional "REFERENCES " prefix
		if len(fk) >= 11 && strings.EqualFold(fk[:11], "REFERENCES ") {
			fk = strings.TrimSpace(fk[11:])
		}
		lp := strings.IndexByte(fk, '(')
		rp := strings.IndexByte(fk, ')')
		if lp <= 0 || rp <= lp {
			continue
		}
		refTable := strings.TrimSpace(fk[:lp])
		refCol := strings.TrimSpace(fk[lp+1 : rp])
		if strings.EqualFold(refTable, toTbl.Name) {
			return sqlgen.BinaryExpr(
				sqlgen.ColExpr(fromTbl.Qualifier(), col.Name),
				"=",
				sqlgen.ColExpr(toTbl.Qualifier(), refCol),
			)
		}
	}
	return nil
}

func (e *Engine) runScopedTx(mode string, args []ast.Expr, env *Env) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("tx expects 1 function argument: tx(func() { ... })")
	}
	fnVal, err := e.EvalExpr(args[0], env)
	if err != nil {
		return nil, err
	}
	fn, ok := fnVal.(*FuncVal)
	if !ok {
		return nil, fmt.Errorf("tx argument must be a function")
	}
	beginStmt := &sqlgen.TxStmt{Kind: "BEGIN", Mode: mode}
	commitStmt := &sqlgen.TxStmt{Kind: "COMMIT"}
	rollbackStmt := &sqlgen.TxStmt{Kind: "ROLLBACK"}

	if e.EmitOnly {
		e.emitStmt(beginStmt)
		_, err := e.callFuncVal(fn, nil)
		if err != nil {
			return nil, err
		}
		e.emitStmt(commitStmt)
		return nil, nil
	}

	if _, err := e.execSQL(beginStmt.ToSQL()); err != nil {
		return nil, err
	}
	_, err = e.callFuncVal(fn, nil)
	if err != nil {
		_, _ = e.execSQL(rollbackStmt.ToSQL())
		return nil, err
	}
	if _, err := e.execSQL(commitStmt.ToSQL()); err != nil {
		return nil, err
	}
	return nil, nil
}

func (e *Engine) runSavepointBlock(name string, fn *FuncVal) error {
	sp := &sqlgen.TxStmt{Kind: "SAVEPOINT", Name: name}
	rel := &sqlgen.TxStmt{Kind: "RELEASE", Name: name}
	rb := &sqlgen.TxStmt{Kind: "ROLLBACK", Name: name}

	if e.EmitOnly {
		e.emitStmt(sp)
		if _, err := e.callFuncVal(fn, nil); err != nil {
			return err
		}
		e.emitStmt(rel)
		return nil
	}

	if _, err := e.execSQL(sp.ToSQL()); err != nil {
		return err
	}
	if _, err := e.callFuncVal(fn, nil); err != nil {
		_, _ = e.execSQL(rb.ToSQL())
		_, _ = e.execSQL(rel.ToSQL())
		return err
	}
	_, err := e.execSQL(rel.ToSQL())
	return err
}

func (e *Engine) compileSelectCol(arg ast.Expr, env *Env) (*sqlgen.Expr, error) {
	if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING && (lit.Value == `"*"` || lit.Value == "`*`") {
		return sqlgen.RawExpr("*"), nil
	}
	return e.CompileSQLExpr(arg, env)
}

func (e *Engine) compileSQLExprs(args []ast.Expr, env *Env) ([]*sqlgen.Expr, error) {
	out := make([]*sqlgen.Expr, len(args))
	for i, a := range args {
		ex, err := e.CompileSQLExpr(a, env)
		if err != nil {
			return nil, err
		}
		out[i] = ex
	}
	return out, nil
}

func (e *Engine) evalTableRef(arg ast.Expr, env *Env) (*TableVal, error) {
	v, err := e.EvalExpr(arg, env)
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case *TableVal:
		return x, nil
	case string:
		return &TableVal{Name: x}, nil
	default:
		return nil, fmt.Errorf("expected table or table name string, got %T", v)
	}
}

func (e *Engine) evalTableSource(arg ast.Expr, env *Env) (sqlgen.TableSource, error) {
	v, err := e.EvalExpr(arg, env)
	if err != nil {
		return sqlgen.TableSource{}, err
	}
	switch x := v.(type) {
	case *TableVal:
		return x.ToSource(), nil
	case *TableSourceVal:
		return x.Source, nil
	case *QueryVal:
		return sqlgen.TableSource{Subquery: x.Q}, nil
	case string:
		return sqlgen.TableSource{Name: x}, nil
	default:
		return sqlgen.TableSource{}, fmt.Errorf("expected table, query, or table name, got %T", v)
	}
}

func (e *Engine) extractColumnName(arg ast.Expr, env *Env) (string, error) {
	switch x := arg.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			if err != nil {
				return strings.Trim(x.Value, `"`+"`"), nil
			}
			return s, nil
		}
	case *ast.Ident:
		if v, ok := env.Get(x.Name); ok {
			if s, isStr := v.(string); isStr {
				return s, nil
			}
		}
		return x.Name, nil
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			if v, ok := env.Get(id.Name); ok {
				if tv, ok := v.(*TableVal); ok {
					return tv.ColumnName(x.Sel.Name), nil
				}
			}
		}
		return x.Sel.Name, nil
	}
	v, err := e.EvalExpr(arg, env)
	if err != nil {
		return "", err
	}
	return fmt.Sprint(v), nil
}

func toStringSlice(v any) ([]string, error) {
	sl, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("expected slice of strings, got %T", v)
	}
	out := make([]string, len(sl))
	for i, item := range sl {
		out[i] = fmt.Sprint(item)
	}
	return out, nil
}
