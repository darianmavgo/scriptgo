package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"scriptgo/pkg/migrate"
	"scriptgo/pkg/parser"
	"scriptgo/pkg/runtime"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	switch cmd {
	case "run":
		os.Exit(cmdRun(os.Args[2:]))
	case "emit", "sql":
		os.Exit(cmdEmit(os.Args[2:]))
	case "check":
		os.Exit(cmdCheck(os.Args[2:]))
	case "migrate", "to-sgo":
		os.Exit(cmdMigrate(os.Args[2:], false))
	case "to-sql":
		os.Exit(cmdMigrate(os.Args[2:], true))
	case "repl":
		os.Exit(cmdREPL(os.Args[2:]))
	case "-h", "--help", "help":
		printUsage()
	default:
		// Convenience: `scriptgo file.sgo` defaults to `run`
		if strings.HasSuffix(strings.ToLower(cmd), ".sgo") {
			os.Exit(cmdRun(os.Args[1:]))
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`ScriptGo — Go-syntax scripting language with full SQLite SQL power and unified data/code imports

Usage:
  scriptgo run  [--db path.sqlite] <file.sgo>     Execute ScriptGo in hybrid Go + SQLite runtime
  scriptgo emit [-o out.sql]       <file.sgo>     Compile ScriptGo directly to pure SQLite SQL
  scriptgo check                   <file.sgo>     Parse and validate ScriptGo syntax
  scriptgo repl [--db path.sqlite]                Start interactive ScriptGo REPL

Examples:
  scriptgo run examples/01_imports_and_queries.sgo
  scriptgo emit examples/02_full_sqlite_features.sgo
  scriptgo emit -o schema.sql examples/02_full_sqlite_features.sgo
  scriptgo run --db app.sqlite examples/03_hybrid_scripting.sgo
`)
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dbPath := fs.String("db", ":memory:", "SQLite database path (default :memory:)")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "error: missing .sgo file path")
		return 1
	}

	eng := runtime.NewEngine(runtime.Options{
		DBPath: *dbPath,
		Stdout: os.Stdout,
	})
	defer eng.Close()

	if err := eng.RunFile(fs.Arg(0)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func cmdEmit(args []string) int {
	fs := flag.NewFlagSet("emit", flag.ExitOnError)
	outFile := fs.String("o", "", "Write emitted SQLite SQL to file instead of stdout")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "error: missing .sgo file path")
		return 1
	}

	sqlOut, err := runtime.EmitFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	if *outFile != "" {
		if err := os.WriteFile(*outFile, []byte(sqlOut), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "error writing %q: %v\n", *outFile, err)
			return 1
		}
		return 0
	}
	fmt.Print(sqlOut)
	return 0
}

func cmdCheck(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "error: missing .sgo file path")
		return 1
	}
	src, err := os.ReadFile(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	prog, err := parser.Parse(args[0], string(src))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	fmt.Printf("OK: %s (package %s, %d imports, %d types, %d funcs, %d top-level stmts)\n",
		args[0], prog.PkgName, len(prog.Imports), len(prog.Types), len(prog.Funcs), len(prog.TopStmts))
	return 0
}

func cmdMigrate(args []string, defaultToSQL bool) int {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	toSQL := fs.Bool("to-sql", defaultToSQL, "Convert .sgo files to .sql instead of .sql to .sgo")
	workers := fs.Int("workers", 10, "Max concurrent worker goroutines")
	_ = fs.Parse(args)

	target := "."
	if fs.NArg() >= 1 {
		target = fs.Arg(0)
	}

	n, err := migrate.MigratePath(target, *toSQL, *workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate error (%d converted): %v\n", n, err)
		return 1
	}
	dir := "SQL -> ScriptGo (.sgo)"
	if *toSQL {
		dir = "ScriptGo -> SQL (.sql)"
	}
	fmt.Printf("Migrated %d file(s) (%s) using up to %d workers.\n", n, dir, *workers)
	return 0
}

func cmdREPL(args []string) int {
	fs := flag.NewFlagSet("repl", flag.ExitOnError)
	dbPath := fs.String("db", ":memory:", "SQLite database path (default :memory:)")
	_ = fs.Parse(args)

	cwd, _ := os.Getwd()
	eng := runtime.NewEngine(runtime.Options{
		DBPath:   *dbPath,
		REPLMode: true,
		Stdout:   os.Stdout,
		BaseDir:  cwd,
	})
	defer eng.Close()

	fmt.Printf("ScriptGo REPL (SQLite: %s) — type :quit to exit, :sql <expr> to inspect SQL\n", *dbPath)
	reader := bufio.NewReader(os.Stdin)
	var buf strings.Builder

	for {
		if buf.Len() == 0 {
			fmt.Print("sgo> ")
		} else {
			fmt.Print("...> ")
		}
		line, err := reader.ReadString('\n')
		if err != nil && err != io.EOF {
			fmt.Fprintf(os.Stderr, "read error: %v\n", err)
			return 1
		}
		trimmed := strings.TrimSpace(line)
		if buf.Len() == 0 {
			if trimmed == ":quit" || trimmed == ":exit" || (err == io.EOF && trimmed == "") {
				return 0
			}
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, ":sql ") {
				snippet := strings.TrimSpace(strings.TrimPrefix(trimmed, ":sql "))
				out, emitErr := runtime.EmitString("<repl>", snippet, cwd)
				if emitErr != nil {
					fmt.Fprintf(os.Stderr, "error: %v\n", emitErr)
				} else {
					fmt.Print(out)
				}
				continue
			}
		}

		buf.WriteString(line)
		if !bracesBalanced(buf.String()) {
			continue
		}

		code := buf.String()
		buf.Reset()
		if evalErr := eng.EvalREPLLine(code); evalErr != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", evalErr)
		}
		if err == io.EOF {
			return 0
		}
	}
}

func bracesBalanced(s string) bool {
	depth := 0
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if c == '\\' && inStr == '"' {
				i++
				continue
			}
			if c == inStr {
				inStr = 0
			}
			continue
		}
		switch c {
		case '"', '`':
			inStr = c
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			depth--
		}
	}
	return depth <= 0 && inStr == 0
}
