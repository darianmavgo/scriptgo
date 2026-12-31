package runtime

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"strings"

	"scriptgo/pkg/sqlgen"
)

func (e *Engine) callMethod(recv any, method string, args []ast.Expr, env *Env) (any, error) {
	switch r := recv.(type) {
	case *ModuleVal:
		return e.callModuleMethod(r, method, args, env)
	case *NamespaceVal:
		return e.callNamespaceMethod(r, method, args, env)
	case *SchemaVal:
		return e.callSchemaMethod(r, method, args, env)
	case *TableVal:
		return e.callTableMethod(r, method, args, env)
	case *TableSourceVal:
		return e.callTableSourceMethod(r, method, args, env)
	case *QueryVal:
		return e.callQueryMethod(r, method, args, env)
	case *InsertVal:
		return e.callInsertMethod(r, method, args, env)
	case *UpsertPendingVal:
		return e.callUpsertPendingMethod(r, method, args, env)
	case *UpdateVal:
		return e.callUpdateMethod(r, method, args, env)
	case *DeleteVal:
		return e.callDeleteMethod(r, method, args, env)
	case *CreateTableVal:
		return e.callCreateTableMethod(r, method, args, env)
	case *CreateIndexVal:
		return e.callCreateIndexMethod(r, method, args, env)
	case *CreateViewVal:
		return e.callCreateViewMethod(r, method, args, env)
	case *CreateTriggerVal:
		return e.callCreateTriggerMethod(r, method, args, env)
	case *CreateVTableVal:
		return e.callCreateVTableMethod(r, method, args, env)
	case *AlterTableVal:
		return e.callAlterTableMethod(r, method, args, env)
	case *DropVal:
		return e.callDropMethod(r, method, args, env)
	case *AdminStmtVal:
		return e.callAdminMethod(r, method, args, env)
	case *WithVal:
		return e.callWithMethod(r, method, args, env)
	case *CTEVal:
		return e.callCTEMethod(r, method, args, env)
	case *sqlgen.WindowSpec:
		return e.callWindowSpecMethod(r, method, args, env)
	case *sqlgen.CaseExpr:
		return e.callCaseExprMethod(r, method, args, env)
	case *sqlgen.Expr:
		return e.compileExprMethodSQL(r, method, args, env)
	default:
		return nil, fmt.Errorf("type %T has no method .%s()", recv, method)
	}
}

func (e *Engine) callModuleMethod(mod *ModuleVal, method string, args []ast.Expr, env *Env) (any, error) {
	exp, ok := mod.Exports[method]
	if !ok {
		return nil, fmt.Errorf("module %q has no export %q", mod.Name, method)
	}
	switch fn := exp.(type) {
	case *BuiltinVal:
		return fn.Fn(e, env, args)
	case *FuncVal:
		vals, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		return e.callFuncVal(fn, vals)
	default:
		return nil, fmt.Errorf("%s.%s is not callable (%T)", mod.Name, method, exp)
	}
}

func (e *Engine) callSchemaMethod(sc *SchemaVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Table":
		name, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return &TableVal{Schema: sc.Name, Name: name}, nil
	case "Detach":
		return &AdminStmtVal{Stmt: &sqlgen.DetachStmt{Schema: sc.Name}}, nil
	default:
		return nil, fmt.Errorf("schema %q has no method .%s()", sc.Name, method)
	}
}

func (e *Engine) callTableMethod(t *TableVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "As":
		alias, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := t.Clone()
		cp.Alias = alias
		return cp, nil
	case "IndexedBy":
		idx, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := t.Clone()
		cp.IndexedBy = idx
		cp.NotIndexed = false
		return cp, nil
	case "NotIndexed":
		cp := t.Clone()
		cp.IndexedBy = ""
		cp.NotIndexed = true
		return cp, nil
	case "Star":
		return sqlgen.ColExpr(t.Qualifier(), "*"), nil
	case "Col":
		col, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return sqlgen.ColExpr(t.Qualifier(), t.ColumnName(col)), nil
	default:
		return nil, fmt.Errorf("table %q has no method .%s()", t.Name, method)
	}
}

func (e *Engine) callTableSourceMethod(ts *TableSourceVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "As":
		alias, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := ts.Source
		cp.Alias = alias
		return &TableSourceVal{Source: cp}, nil
	default:
		return nil, fmt.Errorf("table source has no method .%s()", method)
	}
}

// --- DDL Namespaces: create.*, alter.*, drop.* ---

func (e *Engine) callNamespaceMethod(ns *NamespaceVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch ns.Name {
	case "create":
		switch method {
		case "Table":
			if len(args) < 1 {
				return nil, fmt.Errorf("create.Table expects a struct type or table name")
			}
			tbl, err := e.evalTableRef(args[0], env)
			if err != nil {
				return nil, err
			}
			st := &sqlgen.CreateTableStmt{
				Schema:       tbl.Schema,
				Name:         tbl.Name,
				Temp:         tbl.Temp,
				Columns:      append([]sqlgen.ColumnDef(nil), tbl.Columns...),
				Constraints:  append([]string(nil), tbl.Constraints...),
				WithoutRowID: tbl.WithoutRowID,
				Strict:       tbl.Strict,
			}
			return &CreateTableVal{Stmt: st}, nil

		case "TableAs":
			if len(args) != 2 {
				return nil, fmt.Errorf("create.TableAs expects (tableName, query)")
			}
			tbl, err := e.evalTableRef(args[0], env)
			if err != nil {
				return nil, err
			}
			qvRaw, err := e.EvalExpr(args[1], env)
			if err != nil {
				return nil, err
			}
			qv, ok := qvRaw.(*QueryVal)
			if !ok {
				return nil, fmt.Errorf("create.TableAs second arg must be a Query")
			}
			return &CreateTableVal{Stmt: &sqlgen.CreateTableStmt{
				Schema:  tbl.Schema,
				Name:    tbl.Name,
				Temp:    tbl.Temp,
				AsQuery: qv.Q,
			}}, nil

		case "VirtualTable":
			if len(args) < 2 {
				return nil, fmt.Errorf("create.VirtualTable expects (name, module, args...)")
			}
			name, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			mod, err := e.evalStringArg(args[1], env)
			if err != nil {
				return nil, err
			}
			vArgs := make([]string, len(args)-2)
			for i, a := range args[2:] {
				s, err := e.evalStringArg(a, env)
				if err != nil {
					return nil, err
				}
				vArgs[i] = s
			}
			return &CreateVTableVal{Stmt: &sqlgen.CreateVirtualTableStmt{
				Name:   name,
				Module: mod,
				Args:   vArgs,
			}}, nil

		case "Index":
			if len(args) < 3 {
				return nil, fmt.Errorf("create.Index expects (indexName, table, cols...)")
			}
			name, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			tbl, err := e.evalTableRef(args[1], env)
			if err != nil {
				return nil, err
			}
			cols := make([]*sqlgen.Expr, len(args)-2)
			prevUnqual := e.unqualifyTbl
			e.unqualifyTbl = tbl.Name
			defer func() { e.unqualifyTbl = prevUnqual }()
			for i, a := range args[2:] {
				if lit, isLit := a.(*ast.BasicLit); isLit {
					s, err := e.evalStringArg(lit, env)
					if err != nil {
						return nil, err
					}
					// Allow strings like "total DESC" or bare column names "email"
					if strings.ContainsAny(s, " ()+-*/") {
						cols[i] = sqlgen.RawExpr(s)
					} else {
						cols[i] = sqlgen.ColExpr("", tbl.ColumnName(s))
					}
					continue
				}
				ex, err := e.CompileSQLExpr(a, env)
				if err != nil {
					return nil, err
				}
				cols[i] = ex
			}
			return &CreateIndexVal{Stmt: &sqlgen.CreateIndexStmt{
				Name:    name,
				Table:   tbl.Name,
				Columns: cols,
			}}, nil

		case "View":
			if len(args) != 2 && len(args) != 3 {
				return nil, fmt.Errorf("create.View expects (viewName, query) or (viewName, cols, query)")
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
				return nil, fmt.Errorf("create.View expects a Query")
			}
			return &CreateViewVal{Stmt: &sqlgen.CreateViewStmt{
				Name:    name,
				Columns: cols,
				Query:   qv.Q,
			}}, nil

		case "Trigger":
			if len(args) != 1 {
				return nil, fmt.Errorf("create.Trigger expects (triggerName)")
			}
			name, err := e.evalStringArg(args[0], env)
			if err != nil {
				return nil, err
			}
			return &CreateTriggerVal{Stmt: &sqlgen.CreateTriggerStmt{
				Name:       name,
				ForEachRow: true,
			}}, nil
		}

	case "alter":
		if method == "Table" {
			if len(args) != 1 {
				return nil, fmt.Errorf("alter.Table expects 1 table argument")
			}
			tbl, err := e.evalTableRef(args[0], env)
			if err != nil {
				return nil, err
			}
			return &AlterTableVal{
				Table: tbl,
				Stmt: &sqlgen.AlterTableStmt{
					Schema: tbl.Schema,
					Table:  tbl.Name,
				},
			}, nil
		}

	case "drop":
		kind := ""
		switch method {
		case "Table":
			kind = "TABLE"
		case "Index":
			kind = "INDEX"
		case "View":
			kind = "VIEW"
		case "Trigger":
			kind = "TRIGGER"
		}
		if kind != "" {
			if len(args) != 1 {
				return nil, fmt.Errorf("drop.%s expects 1 argument", method)
			}
			v, err := e.EvalExpr(args[0], env)
			if err != nil {
				return nil, err
			}
			st := &sqlgen.DropStmt{Kind: kind}
			if tv, ok := v.(*TableVal); ok {
				st.Schema = tv.Schema
				st.Name = tv.Name
			} else {
				st.Name = fmt.Sprint(v)
			}
			return &DropVal{Stmt: st}, nil
		}
	}

	return nil, fmt.Errorf("%s has no method .%s()", ns.Name, method)
}

// --- QueryVal fluent methods ---

func (e *Engine) callQueryMethod(qv *QueryVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "As":
		alias, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return &TableSourceVal{Source: sqlgen.TableSource{Subquery: qv.Q, Alias: alias}}, nil

	case "Distinct":
		cp := qv.Q.Clone()
		cp.Distinct = true
		return &QueryVal{Q: cp}, nil

	case "Select", "Get":
		cp := qv.Q.Clone()
		cols := make([]*sqlgen.Expr, len(args))
		for i, a := range args {
			ex, err := e.compileSelectCol(a, env)
			if err != nil {
				return nil, err
			}
			cols[i] = ex
		}
		cp.Columns = cols
		return &QueryVal{Q: cp}, nil

	case "AddSelect":
		cp := qv.Q.Clone()
		for _, a := range args {
			ex, err := e.compileSelectCol(a, env)
			if err != nil {
				return nil, err
			}
			cp.Columns = append(cp.Columns, ex)
		}
		return &QueryVal{Q: cp}, nil

	case "Join", "InnerJoin":
		return e.addJoin(qv, "INNER", args, env)
	case "LeftJoin":
		return e.addJoin(qv, "LEFT", args, env)
	case "RightJoin":
		return e.addJoin(qv, "RIGHT", args, env)
	case "FullJoin":
		return e.addJoin(qv, "FULL", args, env)
	case "CrossJoin":
		if len(args) != 1 {
			return nil, fmt.Errorf("CrossJoin expects 1 table source")
		}
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := qv.Q.Clone()
		cp.Joins = append(cp.Joins, sqlgen.JoinClause{Type: "CROSS", Target: src})
		return &QueryVal{Q: cp}, nil
	case "NaturalJoin":
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := qv.Q.Clone()
		cp.Joins = append(cp.Joins, sqlgen.JoinClause{Type: "NATURAL INNER", Target: src})
		return &QueryVal{Q: cp}, nil
	case "NaturalLeftJoin":
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := qv.Q.Clone()
		cp.Joins = append(cp.Joins, sqlgen.JoinClause{Type: "NATURAL LEFT", Target: src})
		return &QueryVal{Q: cp}, nil
	case "JoinUsing", "LeftJoinUsing":
		if len(args) < 2 {
			return nil, fmt.Errorf("%s expects (table, cols...)", method)
		}
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		cols := make([]string, len(args)-1)
		for i, a := range args[1:] {
			c, err := e.extractColumnName(a, env)
			if err != nil {
				return nil, err
			}
			cols[i] = c
		}
		jType := "INNER"
		if method == "LeftJoinUsing" {
			jType = "LEFT"
		}
		cp := qv.Q.Clone()
		cp.Joins = append(cp.Joins, sqlgen.JoinClause{Type: jType, Target: src, Using: cols})
		return &QueryVal{Q: cp}, nil

	case "On":
		if len(args) != 1 {
			return nil, fmt.Errorf("On expects 1 condition argument")
		}
		cp := qv.Q.Clone()
		if len(cp.Joins) == 0 {
			return nil, fmt.Errorf("On requires at least one JOIN")
		}
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.Joins[len(cp.Joins)-1].On = cond
		return &QueryVal{Q: cp}, nil

	case "Where":
		cp := qv.Q.Clone()
		for _, a := range args {
			cond, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			cp.Wheres = append(cp.Wheres, cond)
		}
		return &QueryVal{Q: cp}, nil

	case "GroupBy":
		cp := qv.Q.Clone()
		exprs, err := e.compileSQLExprs(args, env)
		if err != nil {
			return nil, err
		}
		cp.GroupBys = append(cp.GroupBys, exprs...)
		return &QueryVal{Q: cp}, nil

	case "Having":
		cp := qv.Q.Clone()
		for _, a := range args {
			cond, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			cp.Havings = append(cp.Havings, cond)
		}
		return &QueryVal{Q: cp}, nil

	case "Window":
		if len(args) != 2 {
			return nil, fmt.Errorf("Window expects (name, windowSpec)")
		}
		name, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		v, err := e.EvalExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		ws, ok := v.(*sqlgen.WindowSpec)
		if !ok {
			return nil, fmt.Errorf("Window expects *WindowSpec, got %T", v)
		}
		cp := qv.Q.Clone()
		cp.Windows = append(cp.Windows, sqlgen.NamedWindow{Name: name, Spec: ws})
		return &QueryVal{Q: cp}, nil

	case "OrderBy":
		cp := qv.Q.Clone()
		exprs, err := e.compileSQLExprs(args, env)
		if err != nil {
			return nil, err
		}
		cp.OrderBys = append(cp.OrderBys, exprs...)
		return &QueryVal{Q: cp}, nil

	case "Limit":
		if len(args) != 1 {
			return nil, fmt.Errorf("Limit expects 1 argument")
		}
		lim, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := qv.Q.Clone()
		cp.LimitExpr = lim
		return &QueryVal{Q: cp}, nil

	case "Offset":
		if len(args) != 1 {
			return nil, fmt.Errorf("Offset expects 1 argument")
		}
		off, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := qv.Q.Clone()
		cp.Offset = off
		return &QueryVal{Q: cp}, nil

	case "Union", "UnionAll", "Intersect", "Except":
		if len(args) != 1 {
			return nil, fmt.Errorf("%s expects 1 Query argument", method)
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		other, ok := v.(*QueryVal)
		if !ok {
			return nil, fmt.Errorf("%s expects a Query, got %T", method, v)
		}
		op := map[string]string{
			"Union":     "UNION",
			"UnionAll":  "UNION ALL",
			"Intersect": "INTERSECT",
			"Except":    "EXCEPT",
		}[method]
		cp := qv.Q.Clone()
		cp.Compounds = append(cp.Compounds, sqlgen.CompoundPart{Op: op, Query: other.Q})
		return &QueryVal{Q: cp}, nil

	case "SQL":
		return qv.Q.ToSQL(), nil

	case "All":
		if e.EmitOnly {
			e.emitStmt(qv.Q)
			return []any{}, nil
		}
		extra, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		rows, err := e.queryRows(qv.Q.ToSQL(), extra...)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(rows))
		for i, r := range rows {
			out[i] = r
		}
		return out, nil

	case "One":
		if e.EmitOnly {
			e.emitStmt(qv.Q)
			return nil, nil
		}
		extra, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		rows, err := e.queryRows(qv.Q.ToSQL(), extra...)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, nil
		}
		return rows[0], nil

	case "Scalar":
		if e.EmitOnly {
			e.emitStmt(qv.Q)
			return nil, nil
		}
		extra, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		rows, err := e.queryRows(qv.Q.ToSQL(), extra...)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 || len(rows[0].Columns) == 0 {
			return nil, nil
		}
		return rows[0].Values[rows[0].Columns[0]], nil

	case "CSV":
		rows, err := e.queryRows(qv.Q.ToSQL())
		if err != nil {
			return nil, err
		}
		return formatRowsCSV(rows), nil

	case "JSON":
		rows, err := e.queryRows(qv.Q.ToSQL())
		if err != nil {
			return nil, err
		}
		return formatRowsJSON(rows)

	case "Markdown":
		rows, err := e.queryRows(qv.Q.ToSQL())
		if err != nil {
			return nil, err
		}
		return formatRowsMarkdown(rows), nil

	case "Save":
		if len(args) != 1 {
			return nil, fmt.Errorf("Save expects 1 file path argument")
		}
		outPath, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		rows, err := e.queryRows(qv.Q.ToSQL())
		if err != nil {
			return nil, err
		}
		var content string
		switch strings.ToLower(filepath.Ext(outPath)) {
		case ".json":
			content, err = formatRowsJSON(rows)
			if err != nil {
				return nil, err
			}
		case ".md", ".markdown":
			content = formatRowsMarkdown(rows)
		default:
			content = formatRowsCSV(rows)
		}
		if err := os.WriteFile(outPath, []byte(content), 0644); err != nil {
			return nil, err
		}
		return int64(len(rows)), nil

	default:
		return nil, fmt.Errorf("Query has no method .%s()", method)
	}
}

func (e *Engine) addJoin(qv *QueryVal, jType string, args []ast.Expr, env *Env) (*QueryVal, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("%s JOIN expects (table) or (table, onCondition)", jType)
	}
	src, err := e.evalTableSource(args[0], env)
	if err != nil {
		return nil, err
	}
	jc := sqlgen.JoinClause{Type: jType, Target: src}
	if len(args) == 2 {
		onExpr, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		jc.On = onExpr
	}
	cp := qv.Q.Clone()
	cp.Joins = append(cp.Joins, jc)
	return &QueryVal{Q: cp}, nil
}

// --- InsertVal & UpsertPendingVal ---

func (e *Engine) callInsertMethod(iv *InsertVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Or":
		act, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := iv.Stmt.Clone()
		cp.OrAction = strings.ToUpper(act)
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "OrIgnore":
		cp := iv.Stmt.Clone()
		cp.OrAction = "IGNORE"
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "OrReplace":
		cp := iv.Stmt.Clone()
		cp.OrAction = "REPLACE"
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "OrAbort", "OrFail", "OrRollback":
		cp := iv.Stmt.Clone()
		cp.OrAction = strings.ToUpper(strings.TrimPrefix(method, "Or"))
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "Columns":
		cp := iv.Stmt.Clone()
		cols := make([]string, len(args))
		for i, a := range args {
			c, err := e.extractColumnName(a, env)
			if err != nil {
				return nil, err
			}
			if iv.Table != nil {
				c = iv.Table.ColumnName(c)
			}
			cols[i] = c
		}
		cp.Columns = cols
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "DefaultValues":
		cp := iv.Stmt.Clone()
		cp.DefaultValues = true
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "From":
		if len(args) != 1 {
			return nil, fmt.Errorf("Insert.From expects 1 Query argument")
		}
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		qv, ok := v.(*QueryVal)
		if !ok {
			return nil, fmt.Errorf("Insert.From expects a Query, got %T", v)
		}
		cp := iv.Stmt.Clone()
		cp.SelectQuery = qv.Q
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "Values":
		cp := iv.Stmt.Clone()
		if len(args) == 0 {
			return &InsertVal{Stmt: cp, Table: iv.Table}, nil
		}
		// Check if args are StructVals, maps, or raw positional values
		vals, err := e.evalArgs(args, env)
		if err != nil {
			return nil, err
		}
		if _, isStruct := vals[0].(*StructVal); isStruct {
			if err := appendStructInsertRows(cp, vals); err != nil {
				return nil, err
			}
			return &InsertVal{Stmt: cp, Table: iv.Table}, nil
		}
		if _, isMap := vals[0].(map[string]any); isMap {
			if err := appendMapInsertRows(cp, iv.Table, vals); err != nil {
				return nil, err
			}
			return &InsertVal{Stmt: cp, Table: iv.Table}, nil
		}
		if sliceVal, isSlice := vals[0].([]any); isSlice && len(vals) == 1 && len(sliceVal) > 0 {
			if _, isSt := sliceVal[0].(*StructVal); isSt {
				if err := appendStructInsertRows(cp, sliceVal); err != nil {
					return nil, err
				}
				return &InsertVal{Stmt: cp, Table: iv.Table}, nil
			}
			if _, isMp := sliceVal[0].(map[string]any); isMp {
				if err := appendMapInsertRows(cp, iv.Table, sliceVal); err != nil {
					return nil, err
				}
				return &InsertVal{Stmt: cp, Table: iv.Table}, nil
			}
		}
		// Positional values: Values(v1, v2, v3)
		row := make([]*sqlgen.Expr, len(vals))
		for i, v := range vals {
			ex, err := e.valueToSQLExpr(v)
			if err != nil {
				return nil, err
			}
			row[i] = ex
		}
		cp.ValuesRows = append(cp.ValuesRows, row)
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "OnConflict":
		cols := make([]string, len(args))
		for i, a := range args {
			c, err := e.extractColumnName(a, env)
			if err != nil {
				return nil, err
			}
			if iv.Table != nil {
				c = iv.Table.ColumnName(c)
			}
			cols[i] = c
		}
		return &UpsertPendingVal{
			Insert: iv,
			Clause: sqlgen.UpsertClause{TargetCols: cols},
		}, nil

	case "Returning":
		cp := iv.Stmt.Clone()
		for _, a := range args {
			ex, err := e.compileSelectCol(a, env)
			if err != nil {
				return nil, err
			}
			cp.Returning = append(cp.Returning, ex)
		}
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "SQL":
		return iv.Stmt.ToSQL(), nil

	case "Exec":
		return e.execOrEmitDML(iv.Stmt, args, env)

	case "All", "One", "Scalar":
		return e.queryReturning(iv.Stmt, method, args, env)

	default:
		return nil, fmt.Errorf("Insert has no method .%s()", method)
	}
}

func (e *Engine) callUpsertPendingMethod(up *UpsertPendingVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Where":
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := *up
		cp.Clause.TargetWhere = cond
		return &cp, nil

	case "DoNothing":
		cl := up.Clause
		cl.DoNothing = true
		stmt := up.Insert.Stmt.Clone()
		stmt.Upserts = append(stmt.Upserts, cl)
		return &InsertVal{Stmt: stmt, Table: up.Insert.Table}, nil

	case "DoUpdate", "Set":
		cl := up.Clause
		items, err := e.parseSetArgs(up.Insert.Table, args, env)
		if err != nil {
			return nil, err
		}
		cl.SetItems = items
		stmt := up.Insert.Stmt.Clone()
		stmt.Upserts = append(stmt.Upserts, cl)
		return &InsertVal{Stmt: stmt, Table: up.Insert.Table}, nil

	case "DoUpdateWhere":
		if len(args) < 2 {
			return nil, fmt.Errorf("DoUpdateWhere expects (cond, setItems...)")
		}
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		items, err := e.parseSetArgs(up.Insert.Table, args[1:], env)
		if err != nil {
			return nil, err
		}
		cl := up.Clause
		cl.SetItems = items
		cl.Where = cond
		stmt := up.Insert.Stmt.Clone()
		stmt.Upserts = append(stmt.Upserts, cl)
		return &InsertVal{Stmt: stmt, Table: up.Insert.Table}, nil

	default:
		return nil, fmt.Errorf("OnConflict has no method .%s()", method)
	}
}

// --- UpdateVal ---

func (e *Engine) callUpdateMethod(uv *UpdateVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Or":
		act, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := uv.Stmt.Clone()
		cp.OrAction = strings.ToUpper(act)
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "Set":
		items, err := e.parseSetArgs(uv.Table, args, env)
		if err != nil {
			return nil, err
		}
		cp := uv.Stmt.Clone()
		cp.SetItems = append(cp.SetItems, items...)
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "From":
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := uv.Stmt.Clone()
		cp.From = &src
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "Join", "LeftJoin":
		src, err := e.evalTableSource(args[0], env)
		if err != nil {
			return nil, err
		}
		jc := sqlgen.JoinClause{Type: "INNER", Target: src}
		if method == "LeftJoin" {
			jc.Type = "LEFT"
		}
		if len(args) == 2 {
			onExpr, err := e.CompileSQLExpr(args[1], env)
			if err != nil {
				return nil, err
			}
			jc.On = onExpr
		}
		cp := uv.Stmt.Clone()
		cp.Joins = append(cp.Joins, jc)
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "Where":
		cp := uv.Stmt.Clone()
		for _, a := range args {
			cond, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			cp.Wheres = append(cp.Wheres, cond)
		}
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "OrderBy":
		cp := uv.Stmt.Clone()
		exprs, err := e.compileSQLExprs(args, env)
		if err != nil {
			return nil, err
		}
		cp.OrderBys = append(cp.OrderBys, exprs...)
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "Limit":
		lim, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := uv.Stmt.Clone()
		cp.LimitExpr = lim
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "Returning":
		cp := uv.Stmt.Clone()
		for _, a := range args {
			ex, err := e.compileSelectCol(a, env)
			if err != nil {
				return nil, err
			}
			cp.Returning = append(cp.Returning, ex)
		}
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "SQL":
		return uv.Stmt.ToSQL(), nil

	case "Exec":
		return e.execOrEmitDML(uv.Stmt, args, env)

	case "All", "One", "Scalar":
		return e.queryReturning(uv.Stmt, method, args, env)

	default:
		return nil, fmt.Errorf("Update has no method .%s()", method)
	}
}

// --- DeleteVal ---

func (e *Engine) callDeleteMethod(dv *DeleteVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Where":
		cp := dv.Stmt.Clone()
		for _, a := range args {
			cond, err := e.CompileSQLExpr(a, env)
			if err != nil {
				return nil, err
			}
			cp.Wheres = append(cp.Wheres, cond)
		}
		return &DeleteVal{Stmt: cp, Table: dv.Table}, nil

	case "OrderBy":
		cp := dv.Stmt.Clone()
		exprs, err := e.compileSQLExprs(args, env)
		if err != nil {
			return nil, err
		}
		cp.OrderBys = append(cp.OrderBys, exprs...)
		return &DeleteVal{Stmt: cp, Table: dv.Table}, nil

	case "Limit":
		lim, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp := dv.Stmt.Clone()
		cp.LimitExpr = lim
		return &DeleteVal{Stmt: cp, Table: dv.Table}, nil

	case "Returning":
		cp := dv.Stmt.Clone()
		for _, a := range args {
			ex, err := e.compileSelectCol(a, env)
			if err != nil {
				return nil, err
			}
			cp.Returning = append(cp.Returning, ex)
		}
		return &DeleteVal{Stmt: cp, Table: dv.Table}, nil

	case "SQL":
		return dv.Stmt.ToSQL(), nil

	case "Exec":
		return e.execOrEmitDML(dv.Stmt, args, env)

	case "All", "One", "Scalar":
		return e.queryReturning(dv.Stmt, method, args, env)

	default:
		return nil, fmt.Errorf("Delete has no method .%s()", method)
	}
}

// --- DDL statement builders ---

func (e *Engine) callCreateTableMethod(ct *CreateTableVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := ct.Stmt.Clone()
	switch method {
	case "IfNotExists":
		cp.IfNotExists = true
		return &CreateTableVal{Stmt: cp}, nil
	case "Temp":
		cp.Temp = true
		return &CreateTableVal{Stmt: cp}, nil
	case "Strict":
		cp.Strict = true
		return &CreateTableVal{Stmt: cp}, nil
	case "WithoutRowID":
		cp.WithoutRowID = true
		return &CreateTableVal{Stmt: cp}, nil
	case "Named":
		name, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.Name = name
		return &CreateTableVal{Stmt: cp}, nil
	case "Constraint":
		c, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.Constraints = append(cp.Constraints, c)
		return &CreateTableVal{Stmt: cp}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(cp, args, env)
	default:
		return nil, fmt.Errorf("CreateTable has no method .%s()", method)
	}
}

func (e *Engine) callCreateIndexMethod(ci *CreateIndexVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := ci.Stmt.Clone()
	switch method {
	case "Unique":
		cp.Unique = true
		return &CreateIndexVal{Stmt: cp}, nil
	case "IfNotExists":
		cp.IfNotExists = true
		return &CreateIndexVal{Stmt: cp}, nil
	case "Where":
		prevUnqual := e.unqualifyTbl
		e.unqualifyTbl = cp.Table
		cond, err := e.CompileSQLExpr(args[0], env)
		e.unqualifyTbl = prevUnqual
		if err != nil {
			return nil, err
		}
		cp.Where = cond
		return &CreateIndexVal{Stmt: cp}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(cp, args, env)
	default:
		return nil, fmt.Errorf("CreateIndex has no method .%s()", method)
	}
}

func (e *Engine) callCreateViewMethod(cv *CreateViewVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := cv.Stmt.Clone()
	switch method {
	case "IfNotExists":
		cp.IfNotExists = true
		return &CreateViewVal{Stmt: cp}, nil
	case "Temp":
		cp.Temp = true
		return &CreateViewVal{Stmt: cp}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(cp, args, env)
	default:
		return nil, fmt.Errorf("CreateView has no method .%s()", method)
	}
}

func (e *Engine) callCreateTriggerMethod(ct *CreateTriggerVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := ct.Stmt.Clone()
	switch method {
	case "IfNotExists":
		cp.IfNotExists = true
		return &CreateTriggerVal{Stmt: cp}, nil
	case "Temp":
		cp.Temp = true
		return &CreateTriggerVal{Stmt: cp}, nil
	case "Before":
		cp.Timing = "BEFORE"
		return &CreateTriggerVal{Stmt: cp}, nil
	case "After":
		cp.Timing = "AFTER"
		return &CreateTriggerVal{Stmt: cp}, nil
	case "InsteadOf":
		cp.Timing = "INSTEAD OF"
		return &CreateTriggerVal{Stmt: cp}, nil
	case "Insert":
		cp.Event = "INSERT"
		return &CreateTriggerVal{Stmt: cp}, nil
	case "Delete":
		cp.Event = "DELETE"
		return &CreateTriggerVal{Stmt: cp}, nil
	case "Update":
		cp.Event = "UPDATE"
		return &CreateTriggerVal{Stmt: cp}, nil
	case "UpdateOf":
		cp.Event = "UPDATE"
		cols := make([]string, len(args))
		for i, a := range args {
			c, err := e.extractColumnName(a, env)
			if err != nil {
				return nil, err
			}
			cols[i] = c
		}
		cp.UpdateOf = cols
		return &CreateTriggerVal{Stmt: cp}, nil
	case "On":
		tbl, err := e.evalTableRef(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.Table = tbl.Name
		return &CreateTriggerVal{Stmt: cp}, nil
	case "ForEachRow":
		cp.ForEachRow = true
		return &CreateTriggerVal{Stmt: cp}, nil
	case "When":
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.When = cond
		return &CreateTriggerVal{Stmt: cp}, nil
	case "Do":
		for _, a := range args {
			v, err := e.EvalExpr(a, env)
			if err != nil {
				return nil, err
			}
			if st, ok := ExecutableStmt(v); ok {
				cp.Body = append(cp.Body, st)
			} else if s, ok := v.(string); ok {
				cp.Body = append(cp.Body, &sqlgen.RawStmt{SQL: s})
			} else {
				return nil, fmt.Errorf("Trigger.Do expects SQL statements, got %T", v)
			}
		}
		return &CreateTriggerVal{Stmt: cp}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(cp, args, env)
	default:
		return nil, fmt.Errorf("CreateTrigger has no method .%s()", method)
	}
}

func (e *Engine) callCreateVTableMethod(vt *CreateVTableVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := vt.Stmt.Clone()
	switch method {
	case "IfNotExists":
		cp.IfNotExists = true
		return &CreateVTableVal{Stmt: cp}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(cp, args, env)
	default:
		return nil, fmt.Errorf("CreateVirtualTable has no method .%s()", method)
	}
}

func (e *Engine) callAlterTableMethod(at *AlterTableVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := *at.Stmt
	switch method {
	case "RenameTo":
		newName, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.Action = "RENAME TO " + sqlgen.QuoteIdent(newName)
		return &AlterTableVal{Stmt: &cp, Table: at.Table}, nil
	case "RenameColumn":
		oldCol, err := e.extractColumnName(args[0], env)
		if err != nil {
			return nil, err
		}
		newCol, err := e.evalStringArg(args[1], env)
		if err != nil {
			return nil, err
		}
		cp.Action = fmt.Sprintf("RENAME COLUMN %s TO %s", sqlgen.QuoteIdent(oldCol), sqlgen.QuoteIdent(newCol))
		return &AlterTableVal{Stmt: &cp, Table: at.Table}, nil
	case "AddColumn":
		if len(args) < 2 {
			return nil, fmt.Errorf("AddColumn expects (colName, sqlType, [constraints...])")
		}
		colName, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		sqlType, err := e.evalStringArg(args[1], env)
		if err != nil {
			return nil, err
		}
		extra := ""
		if len(args) >= 3 {
			parts := make([]string, len(args)-2)
			for i, a := range args[2:] {
				s, err := e.evalStringArg(a, env)
				if err != nil {
					return nil, err
				}
				parts[i] = s
			}
			extra = " " + strings.Join(parts, " ")
		}
		cp.Action = fmt.Sprintf("ADD COLUMN %s %s%s", sqlgen.QuoteIdent(colName), sqlType, extra)
		return &AlterTableVal{Stmt: &cp, Table: at.Table}, nil
	case "DropColumn":
		colName, err := e.extractColumnName(args[0], env)
		if err != nil {
			return nil, err
		}
		cp.Action = "DROP COLUMN " + sqlgen.QuoteIdent(colName)
		return &AlterTableVal{Stmt: &cp, Table: at.Table}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(&cp, args, env)
	default:
		return nil, fmt.Errorf("AlterTable has no method .%s()", method)
	}
}

func (e *Engine) callDropMethod(d *DropVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := d.Stmt.Clone()
	switch method {
	case "IfExists":
		cp.IfExists = true
		return &DropVal{Stmt: cp}, nil
	case "SQL":
		return cp.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(cp, args, env)
	default:
		return nil, fmt.Errorf("Drop has no method .%s()", method)
	}
}

func (e *Engine) callAdminMethod(a *AdminStmtVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "SQL":
		return a.Stmt.ToSQL(), nil
	case "Exec":
		return e.execOrEmitDML(a.Stmt, args, env)
	case "All", "One", "Scalar":
		return e.queryReturning(a.Stmt, method, args, env)
	default:
		return nil, fmt.Errorf("statement has no method .%s()", method)
	}
}

// --- With / CTE / WindowSpec / CaseExpr ---

func (e *Engine) callCTEMethod(c *CTEVal, method string, args []ast.Expr, env *Env) (any, error) {
	cp := c.CTE
	switch method {
	case "Materialized":
		cp.Materialized = "MATERIALIZED"
		return &CTEVal{CTE: cp}, nil
	case "NotMaterialized":
		cp.Materialized = "NOT MATERIALIZED"
		return &CTEVal{CTE: cp}, nil
	default:
		return nil, fmt.Errorf("CTE has no method .%s()", method)
	}
}

func (e *Engine) callWithMethod(w *WithVal, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Query":
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		qv, ok := v.(*QueryVal)
		if !ok {
			return nil, fmt.Errorf("With.Query expects a Query")
		}
		cp := qv.Q.Clone()
		cp.Recursive = w.Recursive
		cp.CTEs = append(append([]sqlgen.CTE(nil), w.CTEs...), cp.CTEs...)
		return &QueryVal{Q: cp}, nil

	case "Insert":
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		iv, ok := v.(*InsertVal)
		if !ok {
			return nil, fmt.Errorf("With.Insert expects an Insert statement")
		}
		cp := iv.Stmt.Clone()
		cp.Recursive = w.Recursive
		cp.CTEs = append(append([]sqlgen.CTE(nil), w.CTEs...), cp.CTEs...)
		return &InsertVal{Stmt: cp, Table: iv.Table}, nil

	case "Update":
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		uv, ok := v.(*UpdateVal)
		if !ok {
			return nil, fmt.Errorf("With.Update expects an Update statement")
		}
		cp := uv.Stmt.Clone()
		cp.Recursive = w.Recursive
		cp.CTEs = append(append([]sqlgen.CTE(nil), w.CTEs...), cp.CTEs...)
		return &UpdateVal{Stmt: cp, Table: uv.Table}, nil

	case "Delete":
		v, err := e.EvalExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		dv, ok := v.(*DeleteVal)
		if !ok {
			return nil, fmt.Errorf("With.Delete expects a Delete statement")
		}
		cp := dv.Stmt.Clone()
		cp.Recursive = w.Recursive
		cp.CTEs = append(append([]sqlgen.CTE(nil), w.CTEs...), cp.CTEs...)
		return &DeleteVal{Stmt: cp, Table: dv.Table}, nil

	default:
		return nil, fmt.Errorf("With has no method .%s()", method)
	}
}

func (e *Engine) callWindowSpecMethod(ws *sqlgen.WindowSpec, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "Base":
		name, err := e.evalStringArg(args[0], env)
		return ws.Base(name), err
	case "PartitionBy":
		exprs, err := e.compileSQLExprs(args, env)
		return ws.PartitionBy(exprs...), err
	case "OrderBy":
		exprs, err := e.compileSQLExprs(args, env)
		return ws.OrderBy(exprs...), err
	case "Rows", "Range", "Groups":
		start, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		end := ""
		if len(args) >= 2 {
			end, err = e.evalStringArg(args[1], env)
			if err != nil {
				return nil, err
			}
		}
		return ws.Frame(strings.ToUpper(method), start, end), nil
	case "Exclude":
		mode, err := e.evalStringArg(args[0], env)
		return ws.Exclude(mode), err
	default:
		return nil, fmt.Errorf("WindowSpec has no method .%s()", method)
	}
}

func (e *Engine) callCaseExprMethod(ce *sqlgen.CaseExpr, method string, args []ast.Expr, env *Env) (any, error) {
	switch method {
	case "When":
		if len(args) != 2 {
			return nil, fmt.Errorf("Case.When expects (cond, thenExpr)")
		}
		cond, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		then, err := e.CompileSQLExpr(args[1], env)
		if err != nil {
			return nil, err
		}
		return ce.When(cond, then), nil
	case "Else":
		if len(args) != 1 {
			return nil, fmt.Errorf("Case.Else expects 1 expression")
		}
		ex, err := e.CompileSQLExpr(args[0], env)
		if err != nil {
			return nil, err
		}
		return ce.Else(ex), nil
	case "As":
		alias, err := e.evalStringArg(args[0], env)
		if err != nil {
			return nil, err
		}
		return ce.ToExpr().As(alias), nil
	default:
		return e.compileExprMethodSQL(ce.ToExpr(), method, args, env)
	}
}

// --- Helpers for Insert/Update value extraction and execution ---

func appendStructInsertRows(stmt *sqlgen.InsertStmt, vals []any) error {
	for _, v := range vals {
		sv, ok := v.(*StructVal)
		if !ok {
			return fmt.Errorf("expected struct literal in Values, got %T", v)
		}
		if len(stmt.Columns) == 0 {
			for _, field := range sv.Order {
				col := field
				if sv.Type != nil {
					col = sv.Type.ColumnName(field)
				}
				stmt.Columns = append(stmt.Columns, col)
			}
		}
		row := make([]*sqlgen.Expr, len(stmt.Columns))
		for i, col := range stmt.Columns {
			var cell any
			found := false
			if sv.Type != nil {
				for _, f := range sv.Order {
					if sv.Type.ColumnName(f) == col {
						cell = sv.Fields[f]
						found = true
						break
					}
				}
			}
			if !found {
				cell = sv.Fields[col]
			}
			if ex, isEx := cell.(*sqlgen.Expr); isEx {
				row[i] = ex
			} else {
				row[i] = sqlgen.LitExpr(cell)
			}
		}
		stmt.ValuesRows = append(stmt.ValuesRows, row)
	}
	return nil
}

func appendMapInsertRows(stmt *sqlgen.InsertStmt, tbl *TableVal, vals []any) error {
	for _, v := range vals {
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("expected map in Values, got %T", v)
		}
		if len(stmt.Columns) == 0 {
			for k := range m {
				col := k
				if tbl != nil {
					col = tbl.ColumnName(k)
				}
				stmt.Columns = append(stmt.Columns, col)
			}
		}
		row := make([]*sqlgen.Expr, len(stmt.Columns))
		for i, col := range stmt.Columns {
			cell := m[col]
			if ex, isEx := cell.(*sqlgen.Expr); isEx {
				row[i] = ex
			} else {
				row[i] = sqlgen.LitExpr(cell)
			}
		}
		stmt.ValuesRows = append(stmt.ValuesRows, row)
	}
	return nil
}

func (e *Engine) parseSetArgs(tbl *TableVal, args []ast.Expr, env *Env) ([]sqlgen.SetItem, error) {
	var items []sqlgen.SetItem
	for _, a := range args {
		v, err := e.EvalExpr(a, env)
		if err != nil {
			return nil, err
		}
		switch x := v.(type) {
		case *SetItemVal:
			col := x.Item.Column
			if tbl != nil {
				col = tbl.ColumnName(col)
			}
			items = append(items, sqlgen.SetItem{Column: col, Value: x.Item.Value})
		case map[string]any:
			for k, val := range x {
				col := k
				if tbl != nil {
					col = tbl.ColumnName(k)
				}
				ex, err := e.valueToSQLExpr(val)
				if err != nil {
					return nil, err
				}
				items = append(items, sqlgen.SetItem{Column: col, Value: ex})
			}
		case *StructVal:
			for _, field := range x.Order {
				col := field
				if tbl != nil {
					col = tbl.ColumnName(field)
				} else if x.Type != nil {
					col = x.Type.ColumnName(field)
				}
				ex, err := e.valueToSQLExpr(x.Fields[field])
				if err != nil {
					return nil, err
				}
				items = append(items, sqlgen.SetItem{Column: col, Value: ex})
			}
		default:
			return nil, fmt.Errorf("Set expects set(col, expr), struct literal, or map, got %T", v)
		}
	}
	return items, nil
}

func (e *Engine) execOrEmitDML(stmt sqlgen.Statement, args []ast.Expr, env *Env) (any, error) {
	if e.EmitOnly {
		e.emitStmt(stmt)
		return &ResultVal{}, nil
	}
	extra, err := e.evalArgs(args, env)
	if err != nil {
		return nil, err
	}
	return e.execSQL(stmt.ToSQL(), extra...)
}

func (e *Engine) queryReturning(stmt sqlgen.Statement, mode string, args []ast.Expr, env *Env) (any, error) {
	if e.EmitOnly {
		e.emitStmt(stmt)
		if mode == "All" {
			return []any{}, nil
		}
		return nil, nil
	}
	extra, err := e.evalArgs(args, env)
	if err != nil {
		return nil, err
	}
	rows, err := e.queryRows(stmt.ToSQL(), extra...)
	if err != nil {
		return nil, err
	}
	switch mode {
	case "All":
		out := make([]any, len(rows))
		for i, r := range rows {
			out[i] = r
		}
		return out, nil
	case "One":
		if len(rows) == 0 {
			return nil, nil
		}
		return rows[0], nil
	case "Scalar":
		if len(rows) == 0 || len(rows[0].Columns) == 0 {
			return nil, nil
		}
		return rows[0].Values[rows[0].Columns[0]], nil
	}
	return nil, nil
}

func formatRowsCSV(rows []*RowVal) string {
	if len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(rows[0].Columns)
	for _, r := range rows {
		rec := make([]string, len(r.Columns))
		for i, c := range r.Columns {
			if r.Values[c] != nil {
				rec[i] = fmt.Sprint(r.Values[c])
			}
		}
		_ = w.Write(rec)
	}
	w.Flush()
	return b.String()
}

func formatRowsJSON(rows []*RowVal) (string, error) {
	objs := make([]map[string]any, len(rows))
	for i, r := range rows {
		m := make(map[string]any, len(r.Columns))
		for _, c := range r.Columns {
			m[c] = r.Values[c]
		}
		objs[i] = m
	}
	b, err := json.MarshalIndent(objs, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func formatRowsMarkdown(rows []*RowVal) string {
	if len(rows) == 0 {
		return ""
	}
	cols := rows[0].Columns
	var b strings.Builder
	b.WriteString("| " + strings.Join(cols, " | ") + " |\n")
	seps := make([]string, len(cols))
	for i := range seps {
		seps[i] = "---"
	}
	b.WriteString("| " + strings.Join(seps, " | ") + " |\n")
	for _, r := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			if r.Values[c] == nil {
				cells[i] = "NULL"
			} else {
				cells[i] = fmt.Sprint(r.Values[c])
			}
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	return b.String()
}
