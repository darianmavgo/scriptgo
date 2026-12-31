package runtime

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"modernc.org/sqlite"

	"scriptgo/pkg/importer"
	"scriptgo/pkg/parser"
	"scriptgo/pkg/sqlgen"
)

var (
	udfMu                sync.RWMutex
	registeredDriverUDFs = map[string]bool{}
	activeUDFDispatch    = map[string]func(args []driver.Value) (driver.Value, error){}
)

// Options configures a ScriptGo Engine.
type Options struct {
	DBPath   string    // ":memory:" (default) or path to SQLite database file
	EmitOnly bool      // true = compile to pure SQLite SQL without executing against SQLite
	REPLMode bool      // true = print query results for bare SELECT statements
	Stdout   io.Writer // defaults to os.Stdout
	BaseDir  string    // base directory for resolving relative imports when running from string
}

// Engine executes ScriptGo programs in hybrid mode or compiles them to SQLite SQL.
type Engine struct {
	DBPath   string
	EmitOnly bool
	REPLMode bool
	Stdout   io.Writer
	BaseDir  string

	db            *sql.DB
	emitted       []string
	udfs          map[string]*FuncVal
	loadedModules map[string]*ModuleVal
	loadingStack  map[string]bool
	rootEnv       *Env
	unqualifyTbl  string // when set (e.g. inside CREATE INDEX), omit table qualifier for this table
}

// NewEngine creates a new ScriptGo execution/compilation engine.
func NewEngine(opts Options) *Engine {
	if opts.DBPath == "" {
		opts.DBPath = ":memory:"
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	e := &Engine{
		DBPath:        opts.DBPath,
		EmitOnly:      opts.EmitOnly,
		REPLMode:      opts.REPLMode,
		Stdout:        opts.Stdout,
		BaseDir:       opts.BaseDir,
		udfs:          make(map[string]*FuncVal),
		loadedModules: make(map[string]*ModuleVal),
		loadingStack:  make(map[string]bool),
	}
	e.rootEnv = NewEnv(nil)
	e.installBuiltins(e.rootEnv)
	return e
}

// Close releases the underlying SQLite connection if opened.
func (e *Engine) Close() error {
	if e.db != nil {
		err := e.db.Close()
		e.db = nil
		return err
	}
	return nil
}

// EmittedSQL returns all SQLite SQL statements emitted in EmitOnly mode.
func (e *Engine) EmittedSQL() string {
	if len(e.emitted) == 0 {
		return ""
	}
	return strings.Join(e.emitted, "\n\n") + "\n"
}

func (e *Engine) emitStmt(stmt sqlgen.Statement) {
	s := strings.TrimSpace(stmt.ToSQL())
	if s == "" {
		return
	}
	if !strings.HasSuffix(s, ";") {
		s += ";"
	}
	e.emitted = append(e.emitted, s)
}

func (e *Engine) emitComment(comment string) {
	e.emitted = append(e.emitted, "-- "+comment)
}

func (e *Engine) ensureDB() (*sql.DB, error) {
	if e.db != nil {
		return e.db, nil
	}
	db, err := sql.Open("sqlite", e.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", e.DBPath, err)
	}
	// Crucial: single connection preserves :memory:, TEMP tables, ATTACH DATABASE, PRAGMAs, and transactions.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite %q: %w", e.DBPath, err)
	}
	e.db = db
	return db, nil
}

// RegisterUDF registers a ScriptGo function as a SQLite scalar UDF.
func (e *Engine) RegisterUDF(name string, fn *FuncVal) error {
	lower := strings.ToLower(name)
	e.udfs[lower] = fn

	udfMu.Lock()
	activeUDFDispatch[lower] = func(args []driver.Value) (driver.Value, error) {
		goArgs := make([]any, len(args))
		for i, a := range args {
			goArgs[i] = a
		}
		res, err := e.callFuncVal(fn, goArgs)
		if err != nil {
			return nil, err
		}
		return toDriverValue(res), nil
	}
	already := registeredDriverUDFs[lower]
	if !already {
		registeredDriverUDFs[lower] = true
		udfMu.Unlock()
		if err := sqlite.RegisterScalarFunction(name, -1, func(ctx *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			udfMu.RLock()
			dispatch := activeUDFDispatch[lower]
			udfMu.RUnlock()
			if dispatch == nil {
				return nil, fmt.Errorf("UDF %q not active", name)
			}
			return dispatch(args)
		}); err != nil {
			return fmt.Errorf("register sqlite UDF %q: %w", name, err)
		}
		return nil
	}
	udfMu.Unlock()
	return nil
}

func toDriverValue(v any) driver.Value {
	switch x := v.(type) {
	case nil:
		return nil
	case int64, float64, bool, string, []byte:
		return x
	case int:
		return int64(x)
	default:
		return fmt.Sprint(x)
	}
}

func (e *Engine) execSQL(query string, args ...any) (*ResultVal, error) {
	db, err := e.ensureDB()
	if err != nil {
		return nil, err
	}
	res, err := db.Exec(query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite exec error: %w\nSQL: %s", err, query)
	}
	lastID, _ := res.LastInsertId()
	affected, _ := res.RowsAffected()
	return &ResultVal{LastInsertID: lastID, RowsAffected: affected}, nil
}

func (e *Engine) queryRows(query string, args ...any) ([]*RowVal, error) {
	db, err := e.ensureDB()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite query error: %w\nSQL: %s", err, query)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var result []*RowVal
	for rows.Next() {
		rawVals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range rawVals {
			ptrs[i] = &rawVals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		rv := &RowVal{
			Columns: cols,
			Values:  make(map[string]any, len(cols)),
		}
		for i, c := range cols {
			val := rawVals[i]
			if b, ok := val.([]byte); ok {
				// Preserve text nicely while keeping raw bytes if non-printable
				rv.Values[c] = string(b)
			} else {
				rv.Values[c] = val
			}
		}
		result = append(result, rv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// RunFile parses and executes a ScriptGo (.sgo) file.
func (e *Engine) RunFile(filePath string) error {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return err
	}
	srcBytes, err := os.ReadFile(absPath)
	if err != nil {
		return fmt.Errorf("read %q: %w", filePath, err)
	}
	e.BaseDir = filepath.Dir(absPath)
	return e.RunString(absPath, string(srcBytes))
}

// RunString parses and executes ScriptGo source code.
func (e *Engine) RunString(filename, src string) error {
	prog, err := parser.Parse(filename, src)
	if err != nil {
		return err
	}
	baseDir := e.BaseDir
	if baseDir == "" && filename != "" && filename != "<stdin>" && filename != "<repl>" {
		baseDir = filepath.Dir(filename)
	}
	modEnv := NewEnv(e.rootEnv)
	_, err = e.executeProgram(prog, baseDir, modEnv, true)
	return err
}

// EvalREPLLine executes a single snippet in the persistent root REPL environment.
func (e *Engine) EvalREPLLine(src string) error {
	prog, err := parser.Parse("<repl>", src)
	if err != nil {
		return err
	}
	_, err = e.executeProgram(prog, e.BaseDir, e.rootEnv, false)
	return err
}

func (e *Engine) executeProgram(prog *parser.Program, baseDir string, env *Env, runMain bool) (*ModuleVal, error) {
	// 1. Register top-level struct types -> TableVal schemas first
	for _, ts := range prog.Types {
		tbl, err := BuildTableFromTypeSpec(ts)
		if err != nil {
			return nil, fmt.Errorf("%s: type %s: %w", prog.Filename, ts.Name.Name, err)
		}
		if tbl != nil {
			env.SetLocal(ts.Name.Name, tbl)
		}
	}

	// 2. Register top-level functions (and pre-register scalar UDFs before DB opens!)
	var mainFn *FuncVal
	for _, fd := range prog.Funcs {
		if fd.Recv != nil {
			continue
		}
		fn := &FuncVal{
			Name:   fd.Name.Name,
			Params: extractParamNames(fd.Type),
			Body:   fd.Body,
			Env:    env,
		}
		env.SetLocal(fd.Name.Name, fn)
		if fd.Name.Name == "main" {
			mainFn = fn
		} else if !e.EmitOnly && !e.isSQLiteBuiltinName(fd.Name.Name) {
			// Register every top-level ScriptGo function as a callable SQLite UDF!
			_ = e.RegisterUDF(fd.Name.Name, fn)
		}
	}

	// 3. Process unified `import (...)` block (code AND data!)
	for _, imp := range prog.Imports {
		if err := e.processImport(imp, baseDir, env); err != nil {
			return nil, fmt.Errorf("%s:%d: import %q: %w", prog.Filename, imp.Pos.Line, imp.Path, err)
		}
	}

	// 4. Execute top-level statements (var/const/DDL/DML/script logic)
	for _, stmt := range prog.TopStmts {
		res, err := e.evalStmt(stmt, env)
		if err != nil {
			return nil, err
		}
		if res.signal == flowReturn {
			break
		}
	}

	// 5. Call `main()` if present and this is the entry program
	if runMain && mainFn != nil {
		if _, err := e.callFuncVal(mainFn, nil); err != nil {
			return nil, err
		}
	}

	// Build module exports (all identifiers bound in this module's top-level env)
	mod := &ModuleVal{
		Name:    prog.PkgName,
		Exports: make(map[string]any, len(env.Vars)),
	}
	for k, v := range env.Vars {
		mod.Exports[k] = v
	}
	return mod, nil
}

func (e *Engine) processImport(imp parser.ImportSpec, baseDir string, env *Env) error {
	kind, defaultName := importer.Classify(imp.Path)
	bindName := defaultName
	if imp.Alias != "" {
		bindName = imp.Alias
	}

	switch kind {
	case importer.KindStdlib:
		mod, ok := e.getStdlibModule(imp.Path)
		if !ok {
			return fmt.Errorf("unknown standard package %q", imp.Path)
		}
		return bindModule(mod, imp.Alias, defaultName, env)

	case importer.KindCode:
		resolved := importer.ResolvePath(baseDir, imp.Path)
		if !strings.HasSuffix(strings.ToLower(resolved), ".sgo") {
			if _, err := os.Stat(resolved + ".sgo"); err == nil {
				resolved += ".sgo"
			}
		}
		absPath, err := filepath.Abs(resolved)
		if err != nil {
			return err
		}
		if cached, ok := e.loadedModules[absPath]; ok {
			return bindModule(cached, imp.Alias, defaultName, env)
		}
		if e.loadingStack[absPath] {
			return fmt.Errorf("circular code import detected: %s", absPath)
		}
		e.loadingStack[absPath] = true
		defer delete(e.loadingStack, absPath)

		srcBytes, err := os.ReadFile(absPath)
		if err != nil {
			return fmt.Errorf("read code module %q: %w", absPath, err)
		}
		subProg, err := parser.Parse(absPath, string(srcBytes))
		if err != nil {
			return err
		}
		subEnv := NewEnv(e.rootEnv)
		mod, err := e.executeProgram(subProg, filepath.Dir(absPath), subEnv, false)
		if err != nil {
			return err
		}
		e.loadedModules[absPath] = mod
		// Prefer the imported file's package name (unless it's "main") when no explicit alias is set.
		modDefault := defaultName
		if subProg.PkgName != "" && subProg.PkgName != "main" {
			modDefault = subProg.PkgName
		}
		return bindModule(mod, imp.Alias, modDefault, env)

	case importer.KindSQLite:
		resolved := importer.ResolvePath(baseDir, imp.Path)
		schemaName := bindName
		if schemaName == "_" || schemaName == "." {
			schemaName = defaultName
		}
		attachStmt := &sqlgen.AttachStmt{
			FilePath: filepath.ToSlash(resolved),
			Schema:   schemaName,
		}
		if e.EmitOnly {
			e.emitComment(fmt.Sprintf("import sqlite database %q as %s", imp.Path, schemaName))
			e.emitStmt(attachStmt)
		} else {
			if _, err := e.execSQL(attachStmt.ToSQL()); err != nil {
				return err
			}
		}
		if imp.Alias != "_" {
			env.SetLocal(schemaName, &SchemaVal{Name: schemaName, FilePath: resolved})
		}
		return nil

	case importer.KindCSV, importer.KindTSV, importer.KindJSON, importer.KindJSONL:
		resolved := importer.ResolvePath(baseDir, imp.Path)
		tableName := bindName
		if tableName == "_" || tableName == "." {
			tableName = defaultName
		}

		var loaded *importer.LoadedTable
		var err error
		switch kind {
		case importer.KindCSV:
			loaded, err = importer.LoadDelimited(resolved, tableName, ',')
		case importer.KindTSV:
			loaded, err = importer.LoadDelimited(resolved, tableName, '\t')
		case importer.KindJSON:
			loaded, err = importer.LoadJSON(resolved, tableName)
		case importer.KindJSONL:
			loaded, err = importer.LoadJSONL(resolved, tableName)
		}
		if err != nil {
			return err
		}

		stmts := loaded.ToSQLStatements()
		if e.EmitOnly {
			e.emitComment(fmt.Sprintf("import data %q as table %s (%d rows)", imp.Path, tableName, len(loaded.Rows)))
			for _, st := range stmts {
				e.emitStmt(st)
			}
		} else {
			for _, st := range stmts {
				if _, err := e.execSQL(st.ToSQL()); err != nil {
					return err
				}
			}
		}

		if imp.Alias != "_" {
			f2c := make(map[string]string, len(loaded.Columns)*2)
			for _, c := range loaded.Columns {
				f2c[c.Name] = c.Name
				f2c[ToSnakeCase(c.Name)] = c.Name
			}
			env.SetLocal(tableName, &TableVal{
				Name:       tableName,
				Columns:    loaded.Columns,
				FieldToCol: f2c,
			})
		}
		return nil

	case importer.KindSQL:
		resolved := importer.ResolvePath(baseDir, imp.Path)
		stmts, err := importer.LoadSQLScript(resolved)
		if err != nil {
			return err
		}
		if e.EmitOnly {
			e.emitComment(fmt.Sprintf("import sql script %q", imp.Path))
			for _, st := range stmts {
				e.emitStmt(st)
			}
		} else {
			for _, st := range stmts {
				if _, err := e.execSQL(st.ToSQL()); err != nil {
					return err
				}
			}
		}
		return nil
	}

	return fmt.Errorf("unsupported import %q", imp.Path)
}

func bindModule(mod *ModuleVal, alias, defaultName string, env *Env) error {
	switch alias {
	case "_":
		return nil
	case ".":
		for k, v := range mod.Exports {
			env.SetLocal(k, v)
		}
		return nil
	case "":
		env.SetLocal(defaultName, mod)
		return nil
	default:
		env.SetLocal(alias, mod)
		return nil
	}
}

// Helper for capturing output cleanly in tests / CLI
func RunFileCapture(filePath, dbPath string) (string, error) {
	var buf bytes.Buffer
	eng := NewEngine(Options{DBPath: dbPath, Stdout: &buf})
	defer eng.Close()
	if err := eng.RunFile(filePath); err != nil {
		return buf.String(), err
	}
	return buf.String(), nil
}

// EmitFile compiles a ScriptGo file directly into pure SQLite SQL.
func EmitFile(filePath string) (string, error) {
	eng := NewEngine(Options{EmitOnly: true, Stdout: io.Discard})
	defer eng.Close()
	if err := eng.RunFile(filePath); err != nil {
		return "", err
	}
	return eng.EmittedSQL(), nil
}

// EmitString compiles ScriptGo source code directly into pure SQLite SQL.
func EmitString(filename, src, baseDir string) (string, error) {
	eng := NewEngine(Options{EmitOnly: true, Stdout: io.Discard, BaseDir: baseDir})
	defer eng.Close()
	if err := eng.RunString(filename, src); err != nil {
		return "", err
	}
	return eng.EmittedSQL(), nil
}
