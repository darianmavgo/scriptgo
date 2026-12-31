package runtime

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"

	"scriptgo/pkg/sqlgen"
)

type flowSignal int

const (
	flowNone flowSignal = iota
	flowReturn
	flowBreak
	flowContinue
)

type execResult struct {
	signal flowSignal
	value  any
}

func (e *Engine) evalBlock(block *ast.BlockStmt, env *Env) (execResult, error) {
	var defers []func() error
	defer func() {
		for i := len(defers) - 1; i >= 0; i-- {
			_ = defers[i]()
		}
	}()

	for _, stmt := range block.List {
		if ds, ok := stmt.(*ast.DeferStmt); ok {
			call := ds.Call
			defers = append(defers, func() error {
				_, err := e.EvalExpr(call, env)
				return err
			})
			continue
		}
		res, err := e.evalStmt(stmt, env)
		if err != nil {
			return execResult{}, err
		}
		if res.signal != flowNone {
			return res, nil
		}
	}
	return execResult{}, nil
}

func (e *Engine) evalStmt(stmt ast.Stmt, env *Env) (execResult, error) {
	switch s := stmt.(type) {
	case *ast.EmptyStmt:
		return execResult{}, nil

	case *ast.BlockStmt:
		return e.evalBlock(s, NewEnv(env))

	case *ast.DeclStmt:
		return execResult{}, e.evalDeclStmt(s, env)

	case *ast.AssignStmt:
		return execResult{}, e.evalAssignStmt(s, env)

	case *ast.IncDecStmt:
		return execResult{}, e.evalIncDecStmt(s, env)

	case *ast.ExprStmt:
		v, err := e.EvalExpr(s.X, env)
		if err != nil {
			return execResult{}, err
		}
		if err := e.autoExecOrEmitStmtValue(v); err != nil {
			return execResult{}, err
		}
		return execResult{value: v}, nil

	case *ast.ReturnStmt:
		if len(s.Results) == 0 {
			return execResult{signal: flowReturn, value: nil}, nil
		}
		if len(s.Results) == 1 {
			v, err := e.EvalExpr(s.Results[0], env)
			if err != nil {
				return execResult{}, err
			}
			return execResult{signal: flowReturn, value: v}, nil
		}
		vals := make([]any, len(s.Results))
		for i, r := range s.Results {
			v, err := e.EvalExpr(r, env)
			if err != nil {
				return execResult{}, err
			}
			vals[i] = v
		}
		return execResult{signal: flowReturn, value: vals}, nil

	case *ast.BranchStmt:
		switch s.Tok {
		case token.BREAK:
			return execResult{signal: flowBreak}, nil
		case token.CONTINUE:
			return execResult{signal: flowContinue}, nil
		default:
			return execResult{}, fmt.Errorf("unsupported branch statement %s", s.Tok)
		}

	case *ast.IfStmt:
		ifEnv := NewEnv(env)
		if s.Init != nil {
			if _, err := e.evalStmt(s.Init, ifEnv); err != nil {
				return execResult{}, err
			}
		}
		condVal, err := e.EvalExpr(s.Cond, ifEnv)
		if err != nil {
			return execResult{}, err
		}
		if isTruthy(condVal) {
			return e.evalBlock(s.Body, NewEnv(ifEnv))
		}
		if s.Else != nil {
			return e.evalStmt(s.Else, ifEnv)
		}
		return execResult{}, nil

	case *ast.ForStmt:
		forEnv := NewEnv(env)
		if s.Init != nil {
			if _, err := e.evalStmt(s.Init, forEnv); err != nil {
				return execResult{}, err
			}
		}
		for {
			if s.Cond != nil {
				condVal, err := e.EvalExpr(s.Cond, forEnv)
				if err != nil {
					return execResult{}, err
				}
				if !isTruthy(condVal) {
					break
				}
			}
			res, err := e.evalBlock(s.Body, NewEnv(forEnv))
			if err != nil {
				return execResult{}, err
			}
			if res.signal == flowReturn {
				return res, nil
			}
			if res.signal == flowBreak {
				break
			}
			if s.Post != nil {
				if _, err := e.evalStmt(s.Post, forEnv); err != nil {
					return execResult{}, err
				}
			}
		}
		return execResult{}, nil

	case *ast.RangeStmt:
		return e.evalRangeStmt(s, env)

	case *ast.SwitchStmt:
		return e.evalSwitchStmt(s, env)

	default:
		return execResult{}, fmt.Errorf("unsupported statement %T", stmt)
	}
}

func (e *Engine) autoExecOrEmitStmtValue(v any) error {
	if v == nil {
		return nil
	}
	st, ok := ExecutableStmt(v)
	if !ok {
		return nil
	}
	if e.EmitOnly {
		e.emitStmt(st)
		return nil
	}
	// In run mode, DDL/DML/Admin statements auto-execute when used as standalone expression statements.
	// Standalone SELECT queries execute only if explicitly requested (.All/.One/.Scalar/PrintTable) or in REPL.
	switch x := v.(type) {
	case *QueryVal:
		rows, err := e.queryRows(x.Q.ToSQL())
		if err != nil {
			return err
		}
		printFormattedTable(e.Stdout, rows)
		return nil
	case *AdminStmtVal:
		if x.ReturnsRows && e.REPLMode {
			rows, err := e.queryRows(x.Stmt.ToSQL())
			if err != nil {
				return err
			}
			printFormattedTable(e.Stdout, rows)
			return nil
		}
		_, err := e.execSQL(x.Stmt.ToSQL())
		return err
	default:
		_, err := e.execSQL(st.ToSQL())
		return err
	}
}

func (e *Engine) evalDeclStmt(ds *ast.DeclStmt, env *Env) error {
	gd, ok := ds.Decl.(*ast.GenDecl)
	if !ok {
		return nil
	}
	switch gd.Tok {
	case token.TYPE:
		for _, spec := range gd.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok {
				tbl, err := BuildTableFromTypeSpec(ts)
				if err != nil {
					return err
				}
				if tbl != nil {
					env.SetLocal(ts.Name.Name, tbl)
				}
			}
		}
	case token.VAR, token.CONST:
		isConst := gd.Tok == token.CONST
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				var val any
				if i < len(vs.Values) {
					var err error
					val, err = e.EvalExpr(vs.Values[i], env)
					if err != nil {
						return err
					}
				} else {
					val = zeroValueForType(vs.Type)
				}
				if name.Name == "_" {
					continue
				}
				if isConst {
					env.SetConst(name.Name, val)
				} else {
					env.SetLocal(name.Name, val)
				}
			}
		}
	}
	return nil
}

func zeroValueForType(expr ast.Expr) any {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	switch id.Name {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint64":
		return int64(0)
	case "float32", "float64":
		return float64(0)
	case "string":
		return ""
	case "bool":
		return false
	default:
		return nil
	}
}

func (e *Engine) evalAssignStmt(as *ast.AssignStmt, env *Env) error {
	rhsVals := make([]any, 0, len(as.Rhs))
	for _, r := range as.Rhs {
		v, err := e.EvalExpr(r, env)
		if err != nil {
			return err
		}
		rhsVals = append(rhsVals, v)
	}
	// Unpack multi-return slice if len(Lhs) > 1 && len(Rhs) == 1
	if len(as.Lhs) > 1 && len(rhsVals) == 1 {
		if sl, ok := rhsVals[0].([]any); ok && len(sl) == len(as.Lhs) {
			rhsVals = sl
		}
	}
	if len(as.Lhs) != len(rhsVals) {
		return fmt.Errorf("assignment count mismatch: %d = %d", len(as.Lhs), len(rhsVals))
	}

	for i, lhs := range as.Lhs {
		val := rhsVals[i]
		if as.Tok != token.DEFINE && as.Tok != token.ASSIGN {
			cur, err := e.EvalExpr(lhs, env)
			if err != nil {
				return err
			}
			val, err = applyCompoundOp(as.Tok, cur, val)
			if err != nil {
				return err
			}
		}
		switch target := lhs.(type) {
		case *ast.Ident:
			if target.Name == "_" {
				continue
			}
			if as.Tok == token.DEFINE {
				env.SetLocal(target.Name, val)
			} else {
				if err := env.Assign(target.Name, val); err != nil {
					return err
				}
			}
		case *ast.IndexExpr:
			coll, err := e.EvalExpr(target.X, env)
			if err != nil {
				return err
			}
			idx, err := e.EvalExpr(target.Index, env)
			if err != nil {
				return err
			}
			switch c := coll.(type) {
			case map[string]any:
				c[fmt.Sprint(idx)] = val
			case []any:
				n, ok := toInt64(idx)
				if !ok || n < 0 || int(n) >= len(c) {
					return fmt.Errorf("slice index out of range: %v", idx)
				}
				c[n] = val
			case *RowVal:
				c.Values[fmt.Sprint(idx)] = val
			default:
				return fmt.Errorf("cannot assign to index of %T", coll)
			}
		case *ast.SelectorExpr:
			obj, err := e.EvalExpr(target.X, env)
			if err != nil {
				return err
			}
			switch o := obj.(type) {
			case *StructVal:
				if _, exists := o.Fields[target.Sel.Name]; !exists {
					o.Order = append(o.Order, target.Sel.Name)
				}
				o.Fields[target.Sel.Name] = val
			case *RowVal:
				o.Values[target.Sel.Name] = val
			default:
				return fmt.Errorf("cannot assign field .%s on %T", target.Sel.Name, obj)
			}
		default:
			return fmt.Errorf("unsupported assignment target %T", lhs)
		}
	}
	return nil
}

func (e *Engine) evalIncDecStmt(s *ast.IncDecStmt, env *Env) error {
	cur, err := e.EvalExpr(s.X, env)
	if err != nil {
		return err
	}
	delta := int64(1)
	if s.Tok == token.DEC {
		delta = -1
	}
	var next any
	switch x := cur.(type) {
	case int64:
		next = x + delta
	case float64:
		next = x + float64(delta)
	default:
		return fmt.Errorf("cannot apply %s to %T", s.Tok, cur)
	}
	id, ok := s.X.(*ast.Ident)
	if !ok {
		return fmt.Errorf("unsupported inc/dec target %T", s.X)
	}
	return env.Assign(id.Name, next)
}

func (e *Engine) evalRangeStmt(rs *ast.RangeStmt, env *Env) (execResult, error) {
	iterVal, err := e.EvalExpr(rs.X, env)
	if err != nil {
		return execResult{}, err
	}

	// Convenience: `for _, row := range from(User).Select(...)` automatically runs the query!
	if qv, ok := iterVal.(*QueryVal); ok {
		if e.EmitOnly {
			e.emitStmt(qv.Q)
			return execResult{}, nil
		}
		rows, err := e.queryRows(qv.Q.ToSQL())
		if err != nil {
			return execResult{}, err
		}
		sl := make([]any, len(rows))
		for i, r := range rows {
			sl[i] = r
		}
		iterVal = sl
	}

	runBody := func(k, v any) (execResult, error) {
		loopEnv := NewEnv(env)
		if rs.Key != nil {
			if id, ok := rs.Key.(*ast.Ident); ok && id.Name != "_" {
				if rs.Tok == token.DEFINE {
					loopEnv.SetLocal(id.Name, k)
				} else {
					if err := env.Assign(id.Name, k); err != nil {
						return execResult{}, err
					}
				}
			}
		}
		if rs.Value != nil {
			if id, ok := rs.Value.(*ast.Ident); ok && id.Name != "_" {
				if rs.Tok == token.DEFINE {
					loopEnv.SetLocal(id.Name, v)
				} else {
					if err := env.Assign(id.Name, v); err != nil {
						return execResult{}, err
					}
				}
			}
		}
		return e.evalBlock(rs.Body, loopEnv)
	}

	switch coll := iterVal.(type) {
	case []any:
		for i, item := range coll {
			res, err := runBody(int64(i), item)
			if err != nil {
				return execResult{}, err
			}
			if res.signal == flowReturn {
				return res, nil
			}
			if res.signal == flowBreak {
				break
			}
		}
	case map[string]any:
		for k, v := range coll {
			res, err := runBody(k, v)
			if err != nil {
				return execResult{}, err
			}
			if res.signal == flowReturn {
				return res, nil
			}
			if res.signal == flowBreak {
				break
			}
		}
	case *RowVal:
		for _, k := range coll.Columns {
			res, err := runBody(k, coll.Values[k])
			if err != nil {
				return execResult{}, err
			}
			if res.signal == flowReturn {
				return res, nil
			}
			if res.signal == flowBreak {
				break
			}
		}
	case int64:
		// Go 1.22+ `for i := range 10`
		for i := int64(0); i < coll; i++ {
			res, err := runBody(i, nil)
			if err != nil {
				return execResult{}, err
			}
			if res.signal == flowReturn {
				return res, nil
			}
			if res.signal == flowBreak {
				break
			}
		}
	case string:
		for i, r := range coll {
			res, err := runBody(int64(i), string(r))
			if err != nil {
				return execResult{}, err
			}
			if res.signal == flowReturn {
				return res, nil
			}
			if res.signal == flowBreak {
				break
			}
		}
	case nil:
		return execResult{}, nil
	default:
		return execResult{}, fmt.Errorf("cannot range over %T", iterVal)
	}
	return execResult{}, nil
}

func (e *Engine) evalSwitchStmt(sw *ast.SwitchStmt, env *Env) (execResult, error) {
	swEnv := NewEnv(env)
	if sw.Init != nil {
		if _, err := e.evalStmt(sw.Init, swEnv); err != nil {
			return execResult{}, err
		}
	}
	var tagVal any = true
	if sw.Tag != nil {
		var err error
		tagVal, err = e.EvalExpr(sw.Tag, swEnv)
		if err != nil {
			return execResult{}, err
		}
	}
	var defaultClause *ast.CaseClause
	for _, stmt := range sw.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		if len(cc.List) == 0 {
			defaultClause = cc
			continue
		}
		matched := false
		for _, expr := range cc.List {
			cv, err := e.EvalExpr(expr, swEnv)
			if err != nil {
				return execResult{}, err
			}
			if valuesEqual(tagVal, cv) {
				matched = true
				break
			}
		}
		if matched {
			return e.evalCaseBody(cc.Body, swEnv)
		}
	}
	if defaultClause != nil {
		return e.evalCaseBody(defaultClause.Body, swEnv)
	}
	return execResult{}, nil
}

func (e *Engine) evalCaseBody(stmts []ast.Stmt, env *Env) (execResult, error) {
	caseEnv := NewEnv(env)
	for _, st := range stmts {
		res, err := e.evalStmt(st, caseEnv)
		if err != nil {
			return execResult{}, err
		}
		if res.signal == flowBreak {
			return execResult{}, nil
		}
		if res.signal != flowNone {
			return res, nil
		}
	}
	return execResult{}, nil
}

// EvalExpr evaluates any Go expression in normal ScriptGo runtime context.
func (e *Engine) EvalExpr(expr ast.Expr, env *Env) (any, error) {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return e.EvalExpr(x.X, env)

	case *ast.BasicLit:
		return evalBasicLit(x)

	case *ast.Ident:
		switch x.Name {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "nil":
			return nil, nil
		}
		if v, ok := env.Get(x.Name); ok {
			return v, nil
		}
		return nil, fmt.Errorf("undefined identifier %q", x.Name)

	case *ast.UnaryExpr:
		v, err := e.EvalExpr(x.X, env)
		if err != nil {
			return nil, err
		}
		switch x.Op {
		case token.NOT:
			return !isTruthy(v), nil
		case token.SUB:
			if n, ok := v.(int64); ok {
				return -n, nil
			}
			if f, ok := v.(float64); ok {
				return -f, nil
			}
			return nil, fmt.Errorf("cannot negate %T", v)
		case token.ADD:
			return v, nil
		case token.XOR:
			if n, ok := toInt64(v); ok {
				return ^n, nil
			}
			return nil, fmt.Errorf("cannot bitwise-not %T", v)
		default:
			return nil, fmt.Errorf("unsupported unary operator %s", x.Op)
		}

	case *ast.BinaryExpr:
		return e.evalBinaryExpr(x, env)

	case *ast.FuncLit:
		params := extractParamNames(x.Type)
		return &FuncVal{
			Name:   "<closure>",
			Params: params,
			Body:   x.Body,
			Env:    env,
		}, nil

	case *ast.CompositeLit:
		return e.evalCompositeLit(x, env)

	case *ast.SelectorExpr:
		return e.evalSelectorExpr(x, env)

	case *ast.IndexExpr:
		return e.evalIndexExpr(x, env)

	case *ast.SliceExpr:
		return e.evalSliceExpr(x, env)

	case *ast.CallExpr:
		return e.evalCallExpr(x, env)

	default:
		return nil, fmt.Errorf("unsupported expression %T", expr)
	}
}

func evalBasicLit(lit *ast.BasicLit) (any, error) {
	switch lit.Kind {
	case token.INT:
		return strconv.ParseInt(lit.Value, 0, 64)
	case token.FLOAT:
		return strconv.ParseFloat(lit.Value, 64)
	case token.STRING:
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return strings.Trim(lit.Value, `"`+"`"), nil
		}
		return s, nil
	case token.CHAR:
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return strings.Trim(lit.Value, "'"), nil
		}
		return s, nil
	default:
		return lit.Value, nil
	}
}

func (e *Engine) evalBinaryExpr(b *ast.BinaryExpr, env *Env) (any, error) {
	// Short-circuit boolean operators
	if b.Op == token.LAND {
		lv, err := e.EvalExpr(b.X, env)
		if err != nil {
			return nil, err
		}
		if !isTruthy(lv) {
			return false, nil
		}
		rv, err := e.EvalExpr(b.Y, env)
		if err != nil {
			return nil, err
		}
		return isTruthy(rv), nil
	}
	if b.Op == token.LOR {
		lv, err := e.EvalExpr(b.X, env)
		if err != nil {
			return nil, err
		}
		if isTruthy(lv) {
			return true, nil
		}
		rv, err := e.EvalExpr(b.Y, env)
		if err != nil {
			return nil, err
		}
		return isTruthy(rv), nil
	}

	lv, err := e.EvalExpr(b.X, env)
	if err != nil {
		return nil, err
	}
	rv, err := e.EvalExpr(b.Y, env)
	if err != nil {
		return nil, err
	}

	// If either side is a *sqlgen.Expr, compose SQL expressions!
	if _, lSQL := lv.(*sqlgen.Expr); lSQL {
		le, _ := e.valueToSQLExpr(lv)
		re, _ := e.valueToSQLExpr(rv)
		return combineSQLExprOp(b.Op, le, re)
	}
	if _, rSQL := rv.(*sqlgen.Expr); rSQL {
		le, _ := e.valueToSQLExpr(lv)
		re, _ := e.valueToSQLExpr(rv)
		return combineSQLExprOp(b.Op, le, re)
	}

	switch b.Op {
	case token.EQL:
		return valuesEqual(lv, rv), nil
	case token.NEQ:
		return !valuesEqual(lv, rv), nil
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		cmp, err := compareValues(lv, rv)
		if err != nil {
			return nil, err
		}
		switch b.Op {
		case token.LSS:
			return cmp < 0, nil
		case token.LEQ:
			return cmp <= 0, nil
		case token.GTR:
			return cmp > 0, nil
		case token.GEQ:
			return cmp >= 0, nil
		}
	case token.ADD:
		if ls, ok := lv.(string); ok {
			return ls + fmt.Sprint(rv), nil
		}
		if rs, ok := rv.(string); ok {
			return fmt.Sprint(lv) + rs, nil
		}
		return numericOp(b.Op, lv, rv)
	case token.SUB, token.MUL, token.QUO, token.REM, token.AND, token.OR, token.XOR, token.SHL, token.SHR:
		return numericOp(b.Op, lv, rv)
	}
	return nil, fmt.Errorf("unsupported binary operator %s", b.Op)
}

func combineSQLExprOp(op token.Token, l, r *sqlgen.Expr) (*sqlgen.Expr, error) {
	ops := map[token.Token]string{
		token.EQL: "=", token.NEQ: "!=", token.LSS: "<", token.LEQ: "<=",
		token.GTR: ">", token.GEQ: ">=", token.ADD: "+", token.SUB: "-",
		token.MUL: "*", token.QUO: "/", token.REM: "%",
	}
	if s, ok := ops[op]; ok {
		return sqlgen.BinaryExpr(l, s, r), nil
	}
	return nil, fmt.Errorf("unsupported SQL expr op %s", op)
}

func (e *Engine) evalCompositeLit(cl *ast.CompositeLit, env *Env) (any, error) {
	switch cl.Type.(type) {
	case *ast.ArrayType:
		out := make([]any, len(cl.Elts))
		for i, elt := range cl.Elts {
			v, err := e.EvalExpr(elt, env)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil

	case *ast.MapType:
		m := make(map[string]any, len(cl.Elts))
		for _, elt := range cl.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				return nil, fmt.Errorf("map literal requires key: value pairs")
			}
			k, err := e.EvalExpr(kv.Key, env)
			if err != nil {
				return nil, err
			}
			v, err := e.EvalExpr(kv.Value, env)
			if err != nil {
				return nil, err
			}
			m[fmt.Sprint(k)] = v
		}
		return m, nil

	default:
		// Struct literal: User{Name: "Alice", Age: 30} or helpers.User{...}
		var tbl *TableVal
		if cl.Type != nil {
			tv, err := e.EvalExpr(cl.Type, env)
			if err == nil {
				tbl, _ = tv.(*TableVal)
			}
		}
		sv := &StructVal{
			Type:   tbl,
			Fields: make(map[string]any),
		}
		for i, elt := range cl.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				keyName := ""
				if id, isID := kv.Key.(*ast.Ident); isID {
					keyName = id.Name
				} else {
					kVal, err := e.EvalExpr(kv.Key, env)
					if err != nil {
						return nil, err
					}
					keyName = fmt.Sprint(kVal)
				}
				val, err := e.EvalExpr(kv.Value, env)
				if err != nil {
					return nil, err
				}
				sv.Fields[keyName] = val
				sv.Order = append(sv.Order, keyName)
			} else {
				// Positional struct literal
				val, err := e.EvalExpr(elt, env)
				if err != nil {
					return nil, err
				}
				fieldName := fmt.Sprintf("field_%d", i)
				if tbl != nil && i < len(tbl.Columns) {
					fieldName = tbl.Columns[i].GoField
				}
				sv.Fields[fieldName] = val
				sv.Order = append(sv.Order, fieldName)
			}
		}
		return sv, nil
	}
}

func (e *Engine) evalSelectorExpr(sel *ast.SelectorExpr, env *Env) (any, error) {
	obj, err := e.EvalExpr(sel.X, env)
	if err != nil {
		return nil, err
	}
	switch x := obj.(type) {
	case *ModuleVal:
		v, ok := x.Exports[sel.Sel.Name]
		if !ok {
			return nil, fmt.Errorf("module %q has no export %q", x.Name, sel.Sel.Name)
		}
		return v, nil
	case *SchemaVal:
		// archive.orders -> TableVal{Schema: "archive", Name: "orders"}
		return &TableVal{Schema: x.Name, Name: sel.Sel.Name}, nil
	case *TableVal:
		// User.Email -> *sqlgen.Expr ("user"."email")
		return sqlgen.ColExpr(x.Qualifier(), x.ColumnName(sel.Sel.Name)), nil
	case *RowVal:
		if v, ok := x.Values[sel.Sel.Name]; ok {
			return v, nil
		}
		// Fallback to snake_case lookup on RowVal (e.g. row.UserID -> row["user_id"])
		sc := ToSnakeCase(sel.Sel.Name)
		if v, ok := x.Values[sc]; ok {
			return v, nil
		}
		return nil, nil
	case *StructVal:
		if v, ok := x.Fields[sel.Sel.Name]; ok {
			return v, nil
		}
		return nil, nil
	case *ResultVal:
		switch sel.Sel.Name {
		case "LastInsertID":
			return x.LastInsertID, nil
		case "RowsAffected":
			return x.RowsAffected, nil
		}
		return nil, fmt.Errorf("Result has no field %q", sel.Sel.Name)
	case map[string]any:
		return x[sel.Sel.Name], nil
	case nil:
		if e.EmitOnly {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot select field .%s on <nil>", sel.Sel.Name)
	default:
		return nil, fmt.Errorf("cannot select field .%s on %T", sel.Sel.Name, obj)
	}
}

func (e *Engine) evalIndexExpr(ix *ast.IndexExpr, env *Env) (any, error) {
	coll, err := e.EvalExpr(ix.X, env)
	if err != nil {
		return nil, err
	}
	idx, err := e.EvalExpr(ix.Index, env)
	if err != nil {
		return nil, err
	}
	switch c := coll.(type) {
	case []any:
		n, ok := toInt64(idx)
		if !ok || n < 0 || int(n) >= len(c) {
			if e.EmitOnly {
				return nil, nil
			}
			return nil, fmt.Errorf("slice index out of range: %v", idx)
		}
		return c[n], nil
	case map[string]any:
		return c[fmt.Sprint(idx)], nil
	case *RowVal:
		key := fmt.Sprint(idx)
		if v, ok := c.Values[key]; ok {
			return v, nil
		}
		return c.Values[ToSnakeCase(key)], nil
	case string:
		n, ok := toInt64(idx)
		if !ok || n < 0 || int(n) >= len(c) {
			return nil, fmt.Errorf("string index out of range: %v", idx)
		}
		return string(c[n]), nil
	default:
		return nil, fmt.Errorf("cannot index %T", coll)
	}
}

func (e *Engine) evalSliceExpr(sx *ast.SliceExpr, env *Env) (any, error) {
	coll, err := e.EvalExpr(sx.X, env)
	if err != nil {
		return nil, err
	}
	switch c := coll.(type) {
	case *QueryVal:
		lo := int64(0)
		hasLow := sx.Low != nil
		hasHigh := sx.High != nil
		if hasLow {
			v, err := e.EvalExpr(sx.Low, env)
			if err != nil {
				return nil, err
			}
			lo, _ = toInt64(v)
		}
		cp := c.Q.Clone()
		if hasHigh {
			v, err := e.EvalExpr(sx.High, env)
			if err != nil {
				return nil, err
			}
			hi, _ := toInt64(v)
			limit := hi - lo
			if limit < 0 {
				limit = 0
			}
			cp.LimitExpr = sqlgen.LitExpr(limit)
		}
		if hasLow {
			cp.Offset = sqlgen.LitExpr(lo)
		}
		return &QueryVal{Q: cp}, nil

	case []any:
		lo := int64(0)
		hi := int64(len(c))
		if sx.Low != nil {
			v, err := e.EvalExpr(sx.Low, env)
			if err != nil {
				return nil, err
			}
			lo, _ = toInt64(v)
		}
		if sx.High != nil {
			v, err := e.EvalExpr(sx.High, env)
			if err != nil {
				return nil, err
			}
			hi, _ = toInt64(v)
		}
		return append([]any(nil), c[lo:hi]...), nil
	case string:
		lo := int64(0)
		hi := int64(len(c))
		if sx.Low != nil {
			v, err := e.EvalExpr(sx.Low, env)
			if err != nil {
				return nil, err
			}
			lo, _ = toInt64(v)
		}
		if sx.High != nil {
			v, err := e.EvalExpr(sx.High, env)
			if err != nil {
				return nil, err
			}
			hi, _ = toInt64(v)
		}
		return c[lo:hi], nil
	default:
		return nil, fmt.Errorf("cannot slice %T", coll)
	}
}

func (e *Engine) evalCallExpr(call *ast.CallExpr, env *Env) (any, error) {
	// Method call: receiver.Method(args...)
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		recv, err := e.EvalExpr(sel.X, env)
		if err != nil {
			return nil, err
		}
		return e.callMethod(recv, sel.Sel.Name, call.Args, env)
	}

	// Regular function / builtin call
	fnVal, err := e.EvalExpr(call.Fun, env)
	if err != nil {
		return nil, err
	}
	switch fn := fnVal.(type) {
	case *BuiltinVal:
		return fn.Fn(e, env, call.Args)
	case *FuncVal:
		vals, err := e.evalArgs(call.Args, env)
		if err != nil {
			return nil, err
		}
		return e.callFuncVal(fn, vals)
	default:
		return nil, fmt.Errorf("value of type %T is not callable", fnVal)
	}
}

func (e *Engine) callFuncVal(fn *FuncVal, argVals []any) (any, error) {
	fnEnv := NewEnv(fn.Env)
	for i, name := range fn.Params {
		if i < len(argVals) {
			fnEnv.SetLocal(name, argVals[i])
		} else {
			fnEnv.SetLocal(name, nil)
		}
	}
	res, err := e.evalBlock(fn.Body, fnEnv)
	if err != nil {
		return nil, err
	}
	return res.value, nil
}

func (e *Engine) evalArgs(args []ast.Expr, env *Env) ([]any, error) {
	out := make([]any, len(args))
	for i, a := range args {
		v, err := e.EvalExpr(a, env)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (e *Engine) evalStringArg(arg ast.Expr, env *Env) (string, error) {
	v, err := e.EvalExpr(arg, env)
	if err != nil {
		return "", err
	}
	return fmt.Sprint(v), nil
}

func (e *Engine) evalFloatArg(arg ast.Expr, env *Env) (float64, error) {
	v, err := e.EvalExpr(arg, env)
	if err != nil {
		return 0, err
	}
	f, ok := toFloat64(v)
	if !ok {
		return 0, fmt.Errorf("expected number, got %T", v)
	}
	return f, nil
}

func extractParamNames(ft *ast.FuncType) []string {
	if ft == nil || ft.Params == nil {
		return nil
	}
	var names []string
	for _, field := range ft.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "_")
		} else {
			for _, id := range field.Names {
				names = append(names, id.Name)
			}
		}
	}
	return names
}

// --- Value & Numeric Helpers ---

func isTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int64:
		return x != 0
	case float64:
		return x != 0
	case string:
		return x != ""
	default:
		return true
	}
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	default:
		return 0, false
	}
}

func valuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if af, aNum := toFloat64(a); aNum {
		if bf, bNum := toFloat64(b); bNum {
			return af == bf
		}
	}
	return a == b
}

func compareValues(a, b any) (int, error) {
	if af, aNum := toFloat64(a); aNum {
		if bf, bNum := toFloat64(b); bNum {
			if af < bf {
				return -1, nil
			}
			if af > bf {
				return 1, nil
			}
			return 0, nil
		}
	}
	if as, ok := a.(string); ok {
		if bs, ok := b.(string); ok {
			return strings.Compare(as, bs), nil
		}
	}
	return 0, fmt.Errorf("cannot compare %T and %T", a, b)
}

func numericOp(op token.Token, lv, rv any) (any, error) {
	// Keep integer math as int64 when both operands are int64
	if li, lInt := lv.(int64); lInt {
		if ri, rInt := rv.(int64); rInt {
			switch op {
			case token.ADD:
				return li + ri, nil
			case token.SUB:
				return li - ri, nil
			case token.MUL:
				return li * ri, nil
			case token.QUO:
				if ri == 0 {
					return nil, fmt.Errorf("division by zero")
				}
				return li / ri, nil
			case token.REM:
				if ri == 0 {
					return nil, fmt.Errorf("modulo by zero")
				}
				return li % ri, nil
			case token.AND:
				return li & ri, nil
			case token.OR:
				return li | ri, nil
			case token.XOR:
				return li ^ ri, nil
			case token.SHL:
				return li << uint(ri), nil
			case token.SHR:
				return li >> uint(ri), nil
			}
		}
	}
	lf, lOk := toFloat64(lv)
	rf, rOk := toFloat64(rv)
	if !lOk || !rOk {
		return nil, fmt.Errorf("cannot apply %s to %T and %T", op, lv, rv)
	}
	switch op {
	case token.ADD:
		return lf + rf, nil
	case token.SUB:
		return lf - rf, nil
	case token.MUL:
		return lf * rf, nil
	case token.QUO:
		if rf == 0 {
			return nil, fmt.Errorf("division by zero")
		}
		return lf / rf, nil
	default:
		return nil, fmt.Errorf("operator %s requires integers", op)
	}
}

func applyCompoundOp(tok token.Token, cur, rhs any) (any, error) {
	switch tok {
	case token.ADD_ASSIGN:
		if ls, ok := cur.(string); ok {
			return ls + fmt.Sprint(rhs), nil
		}
		return numericOp(token.ADD, cur, rhs)
	case token.SUB_ASSIGN:
		return numericOp(token.SUB, cur, rhs)
	case token.MUL_ASSIGN:
		return numericOp(token.MUL, cur, rhs)
	case token.QUO_ASSIGN:
		return numericOp(token.QUO, cur, rhs)
	case token.REM_ASSIGN:
		return numericOp(token.REM, cur, rhs)
	default:
		return nil, fmt.Errorf("unsupported compound assignment %s", tok)
	}
}
