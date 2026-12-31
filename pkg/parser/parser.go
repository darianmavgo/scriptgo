package parser

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"regexp"
	"strconv"
	"strings"
)

// ImportSpec represents a single entry in a ScriptGo import block.
// It can reference code (.sgo), data (.csv, .tsv, .json, .jsonl, .sqlite, .db, .sql),
// or a built-in standard library package ("fmt", "sql", "strings", "math", "json").
type ImportSpec struct {
	Alias string // "", ".", "_", or explicit identifier
	Path  string // unquoted import path
	Pos   token.Position
}

// Program is the parsed representation of a ScriptGo source file.
type Program struct {
	Filename string
	PkgName  string
	Imports  []ImportSpec
	Types    []*ast.TypeSpec
	Funcs    []*ast.FuncDecl
	TopStmts []ast.Stmt
	FileSet  *token.FileSet
}

type segmentKind int

const (
	segPackage segmentKind = iota
	segImport
	segType
	segFunc
	segStmt
)

type segment struct {
	kind      segmentKind
	start     int
	end       int
	startLine int
}

// Parse parses ScriptGo source code (strict Go syntax, optionally with top-level
// script statements and optional package clause).
func Parse(filename, src string) (*Program, error) {
	src = preprocessFromBlocks(src)
	fset := token.NewFileSet()
	rawFile := fset.AddFile(filename, fset.Base(), len(src))

	segs, hasPackage, hasTopStmts, err := scanTopLevelSegments(rawFile, src)
	if err != nil {
		return nil, err
	}

	var parseSrc string
	if hasPackage && !hasTopStmts {
		parseSrc = src
	} else {
		parseSrc = assembleSyntheticGo(filename, src, segs, hasPackage)
	}

	parseFset := token.NewFileSet()
	astFile, err := parser.ParseFile(parseFset, filename, parseSrc, parser.AllErrors)
	if err != nil {
		return nil, fmt.Errorf("syntax error in %s: %w", filename, err)
	}

	prog := &Program{
		Filename: filename,
		PkgName:  astFile.Name.Name,
		FileSet:  parseFset,
	}

	for _, imp := range astFile.Imports {
		path, unqErr := strconv.Unquote(imp.Path.Value)
		if unqErr != nil {
			path = strings.Trim(imp.Path.Value, `"`+"`")
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		prog.Imports = append(prog.Imports, ImportSpec{
			Alias: alias,
			Path:  path,
			Pos:   parseFset.Position(imp.Pos()),
		})
	}

	for _, decl := range astFile.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						prog.Types = append(prog.Types, ts)
					}
				}
			case token.VAR, token.CONST:
				// When parsed as a standard Go file (no top-level statements),
				// top-level var/const declarations run before main().
				prog.TopStmts = append(prog.TopStmts, &ast.DeclStmt{Decl: d})
			}
		case *ast.FuncDecl:
			if d.Name.Name == "__scriptgo_top__" && d.Recv == nil {
				if d.Body != nil {
					prog.TopStmts = append(prog.TopStmts, d.Body.List...)
				}
			} else {
				prog.Funcs = append(prog.Funcs, d)
			}
		}
	}

	return prog, nil
}

// ParseExpr parses a single Go expression (used by REPL and helpers).
func ParseExpr(src string) (ast.Expr, error) {
	return parser.ParseExpr(src)
}

type tokInfo struct {
	tok    token.Token
	lit    string
	offset int
	end    int
	line   int
}

func scanTopLevelSegments(file *token.File, src string) ([]segment, bool, bool, error) {
	var s scanner.Scanner
	var scanErr error
	s.Init(file, []byte(src), func(pos token.Position, msg string) {
		if scanErr == nil {
			scanErr = fmt.Errorf("%s:%d:%d: %s", pos.Filename, pos.Line, pos.Column, msg)
		}
	}, 0)

	var toks []tokInfo
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		off := file.Offset(pos)
		endOff := off + len(lit)
		if lit == "" {
			if tok == token.SEMICOLON {
				// Auto-inserted semicolons have lit == "\n" or ""
				endOff = off
			} else {
				endOff = off + len(tok.String())
			}
		}
		if endOff > len(src) {
			endOff = len(src)
		}
		toks = append(toks, tokInfo{
			tok:    tok,
			lit:    lit,
			offset: off,
			end:    endOff,
			line:   file.Line(pos),
		})
	}
	if scanErr != nil {
		return nil, false, false, scanErr
	}

	var segs []segment
	hasPackage := false
	hasTopStmts := false

	depth := 0
	segStartIdx := 0

	flushSeg := func(endIdx int, includeEndTok bool) {
		// Skip leading bare semicolons
		for segStartIdx < endIdx && toks[segStartIdx].tok == token.SEMICOLON {
			segStartIdx++
		}
		if segStartIdx >= endIdx {
			return
		}
		first := toks[segStartIdx]
		lastIdx := endIdx - 1
		if includeEndTok {
			lastIdx = endIdx
		}
		for lastIdx >= segStartIdx && toks[lastIdx].tok == token.SEMICOLON && toks[lastIdx].lit == "\n" {
			lastIdx--
		}
		if lastIdx < segStartIdx {
			return
		}
		last := toks[lastIdx]
		endByte := last.end
		if endByte > len(src) {
			endByte = len(src)
		}
		if endByte < first.offset {
			endByte = first.offset
		}

		kind := classifySegment(toks[segStartIdx : lastIdx+1])
		switch kind {
		case segPackage:
			hasPackage = true
		case segStmt:
			hasTopStmts = true
		}
		segs = append(segs, segment{
			kind:      kind,
			start:     first.offset,
			end:       endByte,
			startLine: first.line,
		})
	}

	for i := 0; i < len(toks); i++ {
		t := toks[i].tok
		switch t {
		case token.LBRACE, token.LPAREN, token.LBRACK:
			depth++
		case token.RBRACE, token.RPAREN, token.RBRACK:
			if depth > 0 {
				depth--
			}
		case token.SEMICOLON:
			if depth == 0 {
				flushSeg(i, false)
				segStartIdx = i + 1
			}
		}
	}
	if segStartIdx < len(toks) {
		flushSeg(len(toks), false)
	}

	return segs, hasPackage, hasTopStmts, nil
}

func classifySegment(toks []tokInfo) segmentKind {
	if len(toks) == 0 {
		return segStmt
	}
	switch toks[0].tok {
	case token.PACKAGE:
		return segPackage
	case token.IMPORT:
		return segImport
	case token.TYPE:
		return segType
	case token.FUNC:
		// Top-level function declaration: `func Name(...)` or method `func (r T) Name(...)`
		if len(toks) >= 2 && toks[1].tok == token.IDENT {
			return segFunc
		}
		if len(toks) >= 3 && toks[1].tok == token.LPAREN && toks[2].tok != token.RPAREN {
			// Find matching ')' for receiver list
			d := 0
			for i := 1; i < len(toks); i++ {
				if toks[i].tok == token.LPAREN {
					d++
				} else if toks[i].tok == token.RPAREN {
					d--
					if d == 0 {
						if i+1 < len(toks) && toks[i+1].tok == token.IDENT {
							return segFunc
						}
						break
					}
				}
			}
		}
		return segStmt
	default:
		return segStmt
	}
}

func assembleSyntheticGo(filename, src string, segs []segment, hasPackage bool) string {
	var buf bytes.Buffer

	writeSeg := func(seg segment) {
		fmt.Fprintf(&buf, "//line %s:%d\n", filename, seg.startLine)
		buf.WriteString(src[seg.start:seg.end])
		buf.WriteByte('\n')
	}

	if hasPackage {
		for _, seg := range segs {
			if seg.kind == segPackage {
				writeSeg(seg)
				break
			}
		}
	} else {
		buf.WriteString("package main\n")
	}

	for _, seg := range segs {
		if seg.kind == segImport {
			writeSeg(seg)
		}
	}

	for _, seg := range segs {
		if seg.kind == segType {
			writeSeg(seg)
		}
	}

	for _, seg := range segs {
		if seg.kind == segFunc {
			writeSeg(seg)
		}
	}

	hasStmts := false
	for _, seg := range segs {
		if seg.kind == segStmt {
			hasStmts = true
			break
		}
	}
	if hasStmts {
		buf.WriteString("func __scriptgo_top__() {\n")
		for _, seg := range segs {
			if seg.kind == segStmt {
				writeSeg(seg)
			}
		}
		buf.WriteString("}\n")
	}

	return buf.String()
}

// preprocessFromBlocks desugars Go-for-loop-style query blocks:
//   From (Person p, Job j; Person.JobID == Job.ID; where filter Salary > 30000) { p.FirstName, p.LastName, j.JobDescription }
// into valid Go IIFE builder expressions.
func preprocessFromBlocks(src string) string {
	var out bytes.Buffer
	i := 0
	n := len(src)

	for i < n {
		// Skip string literals and comments
		if src[i] == '"' || src[i] == '`' || src[i] == '\'' {
			end := scanQuoted(src, i)
			out.WriteString(src[i:end])
			i = end
			continue
		}
		if i+1 < n && src[i] == '/' && src[i+1] == '/' {
			end := strings.IndexByte(src[i:], '\n')
			if end < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+end+1])
			i += end + 1
			continue
		}
		if i+1 < n && src[i] == '/' && src[i+1] == '*' {
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+2+end+2])
			i += 2 + end + 2
			continue
		}

		// Match `index Name on Table[; unique, !exists, cond] { cols... }`
		if hasKeywordAt(src, i, "index") {
			j := skipWS(src, i+5)
			if j < n && isIdentChar(src[j]) {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						hdr := strings.TrimSpace(src[j:bracePos])
						parts := splitTopLevel(hdr, ';')
						// Parse `Name on Table`
						onRe := regexp.MustCompile(`(?i)^(\w+)\s+on\s+(\w+)$`)
						if m := onRe.FindStringSubmatch(strings.TrimSpace(parts[0])); m != nil {
							idxName, tblName := m[1], m[2]
							body := strings.TrimSpace(src[bracePos+1 : braceEnd])
							cols := splitTopLevel(strings.ReplaceAll(body, "\n", ","), ',')
							var colArgs []string
							for _, c := range cols {
								c = strings.TrimSpace(c)
								if c != "" {
									colArgs = append(colArgs, fmt.Sprintf("%q", c))
								}
							}
							mods := ""
							if len(parts) >= 2 {
								for _, mp := range splitTopLevel(parts[1], ',') {
									mp = strings.TrimSpace(mp)
									lm := strings.ToLower(mp)
									switch {
									case lm == "unique":
										mods += ".Unique()"
									case lm == "!exists" || lm == "! exists" || lm == "not exists" || lm == "if not exists":
										mods += ".IfNotExists()"
									case mp != "":
										cond := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(mp, "where "), "WHERE "))
										mods += fmt.Sprintf(".Where(%s)", cond)
									}
								}
							}
							out.WriteString(fmt.Sprintf("create.Index(%q, %s, %s)%s", idxName, tblName, strings.Join(colArgs, ", "), mods))
							i = braceEnd + 1
							continue
						}
					}
				}
			}
		}

		// Match `vtable Name using Module[; !exists] { args... }`
		if hasKeywordAt(src, i, "vtable") {
			j := skipWS(src, i+6)
			if j < n && isIdentChar(src[j]) {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						hdr := strings.TrimSpace(src[j:bracePos])
						parts := splitTopLevel(hdr, ';')
						vtRe := regexp.MustCompile(`(?i)^(\w+)\s+using\s+(\w+)$`)
						if m := vtRe.FindStringSubmatch(strings.TrimSpace(parts[0])); m != nil {
							vtName, modName := m[1], m[2]
							body := strings.TrimSpace(src[bracePos+1 : braceEnd])
							args := splitTopLevel(strings.ReplaceAll(body, "\n", ","), ',')
							var argLits []string
							for _, a := range args {
								a = strings.TrimSpace(a)
								if a != "" {
									argLits = append(argLits, fmt.Sprintf("%q", a))
								}
							}
							mods := ""
							if len(parts) >= 2 {
								lm := strings.ToLower(parts[1])
								if strings.Contains(lm, "not exists") || strings.Contains(lm, "!exists") || strings.Contains(lm, "! exists") {
									mods += ".IfNotExists()"
								}
							}
							out.WriteString(fmt.Sprintf("create.VirtualTable(%q, %q, %s)%s", vtName, modName, strings.Join(argLits, ", "), mods))
							i = braceEnd + 1
							continue
						}
					}
				}
			}
		}

		// Match `trigger Name <timing> <event> on Table[; !exists, temp, when] { body... }`
		if hasKeywordAt(src, i, "trigger") {
			j := skipWS(src, i+7)
			if j < n && isIdentChar(src[j]) {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						hdr := strings.TrimSpace(src[j:bracePos])
						parts := splitTopLevel(hdr, ';')
						trgRe := regexp.MustCompile(`(?i)^(\w+)\s+(before|after|instead\s+of)\s+(insert|delete|update(?:\s+of\s+.+)?)\s+on\s+(\w+)$`)
						if m := trgRe.FindStringSubmatch(strings.TrimSpace(parts[0])); m != nil {
							trgName := m[1]
							timing := strings.ToLower(strings.Join(strings.Fields(m[2]), " "))
							event := strings.TrimSpace(m[3])
							tblName := m[4]
							body := preprocessFromBlocks(strings.TrimSpace(src[bracePos+1 : braceEnd]))
							var sb strings.Builder
							sb.WriteString(fmt.Sprintf("create.Trigger(%q)", trgName))
							switch timing {
							case "before":
								sb.WriteString(".Before()")
							case "after":
								sb.WriteString(".After()")
							case "instead of":
								sb.WriteString(".InsteadOf()")
							}
							evLower := strings.ToLower(event)
							switch {
							case evLower == "insert":
								sb.WriteString(".Insert()")
							case evLower == "delete":
								sb.WriteString(".Delete()")
							case evLower == "update":
								sb.WriteString(".Update()")
							case strings.HasPrefix(evLower, "update of "):
								cols := strings.TrimSpace(event[len("update of "):])
								sb.WriteString(fmt.Sprintf(".UpdateOf(%q)", cols))
							}
							sb.WriteString(fmt.Sprintf(".On(%s).ForEachRow()", tblName))
							if len(parts) >= 2 {
								for _, mp := range splitTopLevel(parts[1], ',') {
									mp = strings.TrimSpace(mp)
									lm := strings.ToLower(mp)
									switch {
									case lm == "!exists" || lm == "! exists" || lm == "not exists" || lm == "if not exists":
										sb.WriteString(".IfNotExists()")
									case lm == "temp":
										sb.WriteString(".Temp()")
									case mp != "":
										sb.WriteString(fmt.Sprintf(".When(%s)", mp))
									}
								}
							}
							sb.WriteString(fmt.Sprintf(".Do(%s)", body))
							out.WriteString(sb.String())
							i = braceEnd + 1
							continue
						}
					}
				}
			}
		}

		// Match `table Name[; mods] { ... }`
		if hasKeywordAt(src, i, "table") {
			j := skipWS(src, i+5)
			if j < n && isIdentChar(src[j]) {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						hdr := strings.TrimSpace(src[j:bracePos])
						parts := splitTopLevel(hdr, ';')
						tblName := strings.TrimSpace(parts[0])
						if isSimpleIdent(tblName) {
							body := src[bracePos+1 : braceEnd]
							mods := ""
							if len(parts) >= 2 {
								lowerM := strings.ToLower(parts[1])
								if strings.Contains(lowerM, "not exists") || strings.Contains(lowerM, "!exists") || strings.Contains(lowerM, "! exists") {
									mods += ".IfNotExists()"
								}
								if strings.Contains(lowerM, "temp") {
									mods += ".Temp()"
								}
								if strings.Contains(lowerM, "strict") {
									mods += ".Strict()"
								}
								if strings.Contains(lowerM, "without rowid") {
									mods += ".WithoutRowID()"
								}
							}
							out.WriteString(fmt.Sprintf("type %s struct {\n%s\n}\ncreate.Table(%s)%s", tblName, body, tblName, mods))
							i = braceEnd + 1
							continue
						}
					}
				}
			}
		}

		// Match `view Name[; mods] { ... }`
		if hasKeywordAt(src, i, "view") {
			j := skipWS(src, i+4)
			if j < n && isIdentChar(src[j]) {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						hdr := strings.TrimSpace(src[j:bracePos])
						parts := splitTopLevel(hdr, ';')
						viewName := strings.TrimSpace(parts[0])
						if isSimpleIdent(viewName) {
							body := preprocessFromBlocks(strings.TrimSpace(src[bracePos+1 : braceEnd]))
							mods := ""
							if len(parts) >= 2 {
								lowerM := strings.ToLower(parts[1])
								if strings.Contains(lowerM, "not exists") || strings.Contains(lowerM, "!exists") || strings.Contains(lowerM, "! exists") {
									mods += ".IfNotExists()"
								}
								if strings.Contains(lowerM, "temp") {
									mods += ".Temp()"
								}
							}
							out.WriteString(fmt.Sprintf("create.View(%q, %s)%s", viewName, body, mods))
							i = braceEnd + 1
							continue
						}
					}
				}
			}
		}

		// Match `struct Name { ... }` (shorthand for `type Name struct { ... }` + `create.Table(Name).IfNotExists()`)
		if hasKeywordAt(src, i, "struct") {
			j := skipWS(src, i+6)
			if j < n && isIdentChar(src[j]) {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						tblName := strings.TrimSpace(src[j:bracePos])
						if isSimpleIdent(tblName) {
							body := src[bracePos+1 : braceEnd]
							out.WriteString(fmt.Sprintf("type %s struct {\n%s\n}\ncreate.Table(%s).IfNotExists()", tblName, body, tblName))
							i = braceEnd + 1
							continue
						}
					}
				}
			}
		}

		// Match `create table Name { ... }`
		if hasKeywordAt(src, i, "create") {
			j := skipWS(src, i+6)
			if hasKeywordAt(src, j, "table") {
				k := skipWS(src, j+5)
				if bracePos, ok := findHeaderBrace(src, k); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						tblName := strings.TrimSpace(src[k:bracePos])
						body := src[bracePos+1 : braceEnd]
						out.WriteString(fmt.Sprintf("type %s struct {\n%s\n}\ncreate.Table(%s).IfNotExists()", tblName, body, tblName))
						i = braceEnd + 1
						continue
					}
				}
			}
		}

		// Match `insert`, `Insert`, `update`, `Update`, `delete`, `Delete`, `upsert`, `Upsert`, `set`, `Set` blocks
		dmlKW := ""
		for _, kw := range []string{"insert", "Insert", "update", "Update", "delete", "Delete", "upsert", "Upsert", "set", "Set"} {
			if hasKeywordAt(src, i, kw) {
				dmlKW = kw
				break
			}
		}
		if dmlKW != "" {
			j := skipWS(src, i+len(dmlKW))
			// Only treat as block syntax if NOT followed by `(` (which is function call `Update(...)` / `set(...)`)
			if j < n && src[j] != '(' && src[j] != '.' && src[j] != ':' && src[j] != '=' {
				if bracePos, ok := findHeaderBrace(src, j); ok {
					if braceEnd, ok2 := findMatchingDelim(src, bracePos, '{', '}'); ok2 {
						header := src[j:bracePos]
						body := src[bracePos+1 : braceEnd]
						out.WriteString(desugarDMLBlock(strings.ToLower(dmlKW), header, body))
						i = braceEnd + 1
						continue
					}
				}
			}
		}

		// Match `from`, `From`, `Get`, `get` followed by either `(header) { body }` or `header { body }`
		kwLen := 0
		for _, kw := range []string{"from", "From", "Get", "get"} {
			if hasKeywordAt(src, i, kw) {
				kwLen = len(kw)
				break
			}
		}
		if kwLen > 0 {
			j := skipWS(src, i+kwLen)
			var header string
			var bodyStart int
			var matched bool
			if j < n && src[j] == '(' {
				if parenEnd, ok := findMatchingDelim(src, j, '(', ')'); ok {
					k := skipWS(src, parenEnd+1)
					if k < n && src[k] == '{' {
						header = src[j+1 : parenEnd]
						bodyStart = k
						matched = true
					}
				}
			} else if j < n && src[j] != '.' && src[j] != ':' && src[j] != '=' {
				// Parenthesis-free Go `for`-style: `from Person p, Job j; p.JobID == j.ID; Salary > 30000 { ... }`
				if bracePos, ok := findHeaderBrace(src, j); ok {
					header = src[j:bracePos]
					bodyStart = bracePos
					matched = true
				} else if kwLen == 3 {
					// `get 1+1, sqlite_version()` (SELECT without FROM)
					lineEnd := strings.IndexByte(src[j:], '\n')
					if lineEnd < 0 {
						lineEnd = n - j
					}
					exprList := strings.TrimSpace(src[j : j+lineEnd])
					if exprList != "" {
						out.WriteString(fmt.Sprintf("selectExpr(%s)", desugarSelectAliases(exprList)))
						i = j + lineEnd
						continue
					}
				}
			}
			if matched {
				if braceEnd, ok2 := findMatchingDelim(src, bodyStart, '{', '}'); ok2 {
					body := src[bodyStart+1 : braceEnd]
					var trailing []string
					cur := braceEnd + 1
					for {
						m := skipWS(src, cur)
						methodName := ""
						clauseLen := 0
						for _, cand := range []struct {
							kw     string
							method string
						}{
							{"group", "GroupBy"}, {"GroupBy", "GroupBy"},
							{"having", "Having"}, {"Having", "Having"},
							{"order", "OrderBy"}, {"OrderBy", "OrderBy"},
							{"limit", "Limit"}, {"Limit", "Limit"},
							{"offset", "Offset"}, {"Offset", "Offset"},
						} {
							if hasKeywordAt(src, m, cand.kw) {
								methodName = cand.method
								clauseLen = len(cand.kw)
								break
							}
						}
						if methodName == "" {
							break
						}
						pStart := skipWS(src, m+clauseLen)
						if pStart >= n {
							break
						}
						if src[pStart] == '(' {
							pEnd, ok3 := findMatchingDelim(src, pStart, '(', ')')
							if !ok3 {
								break
							}
							trailing = append(trailing, fmt.Sprintf(".%s(%s)", methodName, src[pStart+1:pEnd]))
							cur = pEnd + 1
						} else if src[pStart] == '{' {
							pEnd, ok3 := findMatchingDelim(src, pStart, '{', '}')
							if !ok3 {
								break
							}
							trailing = append(trailing, fmt.Sprintf(".%s(%s)", methodName, src[pStart+1:pEnd]))
							cur = pEnd + 1
						} else {
							// Parenthesis-free: read until end of line
							lineEnd := strings.IndexByte(src[pStart:], '\n')
							if lineEnd < 0 {
								lineEnd = n - pStart
							}
							argText := strings.TrimSpace(src[pStart : pStart+lineEnd])
							trailing = append(trailing, fmt.Sprintf(".%s(%s)", methodName, argText))
							cur = pStart + lineEnd
						}
					}
					out.WriteString(desugarFromBlock(header, body, trailing))
					i = cur
					continue
				}
			}
		}

		out.WriteByte(src[i])
		i++
	}
	return out.String()
}

func desugarFromBlock(header, body string, trailing []string) string {
	body = desugarSwitchExprs(body)
	clauses := splitTopLevel(header, ';')
	sourcesStr := ""
	joinOnStr := ""
	whereStr := ""

	if len(clauses) >= 1 {
		sourcesStr = strings.TrimSpace(clauses[0])
	}
	if len(clauses) == 2 {
		c2 := strings.TrimSpace(clauses[1])
		if stripped, isWhere := stripWherePrefix(c2); isWhere {
			whereStr = stripped
		} else {
			joinOnStr = c2
		}
	} else if len(clauses) >= 3 {
		joinOnStr = strings.TrimSpace(clauses[1])
		c3 := strings.TrimSpace(clauses[2])
		if stripped, isWhere := stripWherePrefix(c3); isWhere {
			whereStr = stripped
		} else {
			whereStr = c3
		}
	}

	// Parse sources: "Person p, Job j" or "Person, Job"
	rawSources := splitTopLevel(sourcesStr, ',')
	var aliasDecls []string
	var sourceExprs []string
	for _, rs := range rawSources {
		rs = strings.TrimSpace(rs)
		if rs == "" {
			continue
		}
		parts := strings.Fields(rs)
		if len(parts) == 2 && isSimpleIdent(parts[1]) {
			tblExpr := parts[0]
			alias := parts[1]
			aliasDecls = append(aliasDecls, fmt.Sprintf(`%s := %s.As(%q)`, alias, tblExpr, alias))
			sourceExprs = append(sourceExprs, alias)
		} else {
			sourceExprs = append(sourceExprs, rs)
		}
	}

	var b strings.Builder
	b.WriteString("func() any { ")
	for _, d := range aliasDecls {
		b.WriteString(d)
		b.WriteString("; ")
	}
	b.WriteString("return ")
	if len(sourceExprs) == 0 {
		b.WriteString("selectExpr()")
	} else {
		b.WriteString("from(")
		b.WriteString(sourceExprs[0])
		b.WriteByte(')')
		for _, s := range sourceExprs[1:] {
			b.WriteString(".Join(")
			b.WriteString(s)
			b.WriteByte(')')
		}
	}
	if joinOnStr != "" && len(sourceExprs) > 1 {
		b.WriteString(".On(")
		b.WriteString(joinOnStr)
		b.WriteByte(')')
	} else if joinOnStr != "" && len(sourceExprs) == 1 && whereStr == "" {
		b.WriteString(".Where(")
		b.WriteString(joinOnStr)
		b.WriteByte(')')
	}
	if whereStr != "" {
		b.WriteString(".Where(")
		b.WriteString(whereStr)
		b.WriteByte(')')
	}
	// Extract optional group/order/having/limit/offset/get lines inside { ... }
	var selectParts []string
	var bodyClauses []string
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		matchedClause := false
		for _, cand := range []struct {
			kw     string
			method string
		}{
			{"group", "GroupBy"}, {"GroupBy", "GroupBy"},
			{"having", "Having"}, {"Having", "Having"},
			{"order", "OrderBy"}, {"OrderBy", "OrderBy"},
			{"limit", "Limit"}, {"Limit", "Limit"},
			{"offset", "Offset"}, {"Offset", "Offset"},
		} {
			if hasKeywordAt(line, 0, cand.kw) {
				rest := strings.TrimSpace(line[len(cand.kw):])
				if (strings.HasPrefix(rest, "(") && strings.HasSuffix(rest, ")")) ||
					(strings.HasPrefix(rest, "{") && strings.HasSuffix(rest, "}")) {
					rest = strings.TrimSpace(rest[1 : len(rest)-1])
				}
				if cand.method == "OrderBy" {
					rest = formatOrderClause(rest)
				}
				bodyClauses = append(bodyClauses, fmt.Sprintf(".%s(%s)", cand.method, rest))
				matchedClause = true
				break
			}
		}
		if matchedClause {
			continue
		}
		if hasKeywordAt(line, 0, "get") || hasKeywordAt(line, 0, "Get") {
			line = strings.TrimSpace(line[3:])
		}
		line = strings.TrimRight(line, ",")
		if line != "" {
			selectParts = append(selectParts, line)
		}
	}

	trimmedBody := strings.Join(selectParts, ", ")
	if trimmedBody != "" {
		if trimmedBody == "*" {
			trimmedBody = `"*"`
		} else {
			trimmedBody = desugarSelectAliases(trimmedBody)
		}
		b.WriteString(".Select(")
		b.WriteString(trimmedBody)
		b.WriteByte(')')
	}
	for _, bc := range bodyClauses {
		b.WriteString(bc)
	}
	for _, tr := range trailing {
		b.WriteString(tr)
	}
	b.WriteString(" }()")
	return b.String()
}

func stripWherePrefix(s string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(lower, "where filter ") {
		return strings.TrimSpace(s[len("where filter "):]), true
	}
	if strings.HasPrefix(lower, "where ") {
		return strings.TrimSpace(s[len("where "):]), true
	}
	if strings.HasPrefix(lower, "filter ") {
		return strings.TrimSpace(s[len("filter "):]), true
	}
	return s, false
}

func hasKeywordAt(s string, idx int, kw string) bool {
	if idx+len(kw) > len(s) || s[idx:idx+len(kw)] != kw {
		return false
	}
	if idx > 0 && isIdentChar(s[idx-1]) {
		return false
	}
	if idx+len(kw) < len(s) && isIdentChar(s[idx+len(kw)]) {
		return false
	}
	return true
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isSimpleIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isIdentChar(s[i]) {
			return false
		}
	}
	return true
}

func skipWS(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
		i++
	}
	return i
}

func scanQuoted(s string, i int) int {
	q := s[i]
	i++
	for i < len(s) {
		if q != '`' && s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == q {
			return i + 1
		}
		i++
	}
	return len(s)
}

func findMatchingDelim(s string, openIdx int, openCh, closeCh byte) (int, bool) {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		if s[i] == '"' || s[i] == '`' || s[i] == '\'' {
			i = scanQuoted(s, i) - 1
			continue
		}
		if s[i] == openCh {
			depth++
		} else if s[i] == closeCh {
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return -1, false
}

func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '`' || s[i] == '\'' {
			i = scanQuoted(s, i) - 1
			continue
		}
		switch s[i] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			if depth > 0 {
				depth--
			}
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func findHeaderBrace(src string, start int) (int, bool) {
	depth := 0
	for i := start; i < len(src); i++ {
		if src[i] == '"' || src[i] == '`' || src[i] == '\'' {
			i = scanQuoted(src, i) - 1
			continue
		}
		if src[i] == '\n' && depth == 0 {
			return -1, false
		}
		switch src[i] {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case '{':
			if depth == 0 {
				return i, true
			}
		}
	}
	return -1, false
}

// formatOrderClause converts `j.JobDescription; asc` (or `col1; desc, col2; asc`)
// into `j.JobDescription.Asc()` (or `col1.Desc(), col2.Asc()`).
func formatOrderClause(rest string) string {
	items := splitTopLevel(rest, ',')
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := splitTopLevel(item, ';')
		expr := strings.TrimSpace(parts[0])
		if len(parts) >= 2 {
			dir := strings.ToLower(strings.TrimSpace(parts[1]))
			switch dir {
			case "asc":
				expr += ".Asc()"
			case "desc":
				expr += ".Desc()"
			case "asc nulls first":
				expr += ".Asc().NullsFirst()"
			case "asc nulls last":
				expr += ".Asc().NullsLast()"
			case "desc nulls first":
				expr += ".Desc().NullsFirst()"
			case "desc nulls last":
				expr += ".Desc().NullsLast()"
			}
		}
		out = append(out, expr)
	}
	return strings.Join(out, ", ")
}

// desugarSelectAliases converts Go-import-style `alias expr` (e.g. `headcount count(p.ID)`)
// into `(expr).As("alias")` for SQLite SELECT projections.
func desugarSelectAliases(colsStr string) string {
	items := splitTopLevel(colsStr, ',')
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		// Check if item starts with `<ident> <expr>`
		i := 0
		for i < len(item) && isIdentChar(item[i]) {
			i++
		}
		if i > 0 && i < len(item) && (item[i] == ' ' || item[i] == '\t') {
			alias := item[:i]
			rest := strings.TrimSpace(item[i:])
			if rest != "" && isExprStartChar(rest[0]) {
				out = append(out, fmt.Sprintf("(%s).As(%q)", rest, alias))
				continue
			}
		}
		out = append(out, item)
	}
	return strings.Join(out, ", ")
}

func isExprStartChar(b byte) bool {
	return isIdentChar(b) || b == '(' || b == '"' || b == '`' || b == '\''
}

func desugarDMLBlock(kind, header, body string) string {
	body = desugarSwitchExprs(body)
	clauses := splitTopLevel(header, ';')
	tblStr := ""
	if len(clauses) >= 1 {
		tblStr = strings.TrimSpace(clauses[0])
	}

	var b strings.Builder
	switch kind {
	case "update":
		// update Person; Salary > 30000 { Salary = Salary * 1.1 }
		// or update Person p, Raise r; p.Dept == r.Dept; r.Pct > 1 { p.Salary = p.Salary * r.Pct }
		rawSources := splitTopLevel(tblStr, ',')
		var aliasDecls []string
		var sourceExprs []string
		for _, rs := range rawSources {
			rs = strings.TrimSpace(rs)
			if rs == "" {
				continue
			}
			parts := strings.Fields(rs)
			if len(parts) == 2 && isSimpleIdent(parts[1]) {
				aliasDecls = append(aliasDecls, fmt.Sprintf(`%s := %s.As(%q)`, parts[1], parts[0], parts[1]))
				sourceExprs = append(sourceExprs, parts[1])
			} else {
				sourceExprs = append(sourceExprs, rs)
			}
		}

		b.WriteString("func() any { ")
		for _, d := range aliasDecls {
			b.WriteString(d)
			b.WriteString("; ")
		}
		b.WriteString("return update(")
		if len(sourceExprs) > 0 {
			b.WriteString(sourceExprs[0])
		}
		b.WriteByte(')')

		var setItems []string
		var returning string
		for _, rawLine := range strings.Split(strings.ReplaceAll(body, ";", "\n"), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" {
				continue
			}
			if hasKeywordAt(line, 0, "returning") {
				returning = strings.TrimSpace(line[len("returning"):])
				continue
			}
			if eqIdx := strings.IndexByte(line, '='); eqIdx > 0 {
				col := strings.TrimSpace(line[:eqIdx])
				val := strings.TrimSpace(line[eqIdx+1:])
				setItems = append(setItems, fmt.Sprintf(`set(%q, %s)`, col, val))
			}
		}
		if len(setItems) > 0 {
			b.WriteString(".Set(")
			b.WriteString(strings.Join(setItems, ", "))
			b.WriteByte(')')
		}
		if len(sourceExprs) > 1 {
			b.WriteString(".From(")
			b.WriteString(sourceExprs[1])
			b.WriteByte(')')
			for _, s := range sourceExprs[2:] {
				b.WriteString(".Join(")
				b.WriteString(s)
				b.WriteByte(')')
			}
		}
		if len(clauses) == 2 {
			c2 := strings.TrimSpace(clauses[1])
			if c2 != "" {
				b.WriteString(".Where(")
				b.WriteString(c2)
				b.WriteByte(')')
			}
		} else if len(clauses) >= 3 {
			c2 := strings.TrimSpace(clauses[1])
			c3 := strings.TrimSpace(clauses[2])
			if c2 != "" {
				b.WriteString(".Where(")
				b.WriteString(c2)
				b.WriteByte(')')
			}
			if c3 != "" {
				b.WriteString(".Where(")
				b.WriteString(c3)
				b.WriteByte(')')
			}
		}
		if returning != "" {
			b.WriteString(".Returning(")
			b.WriteString(returning)
			b.WriteByte(')')
		}
		b.WriteString(" }()")
		return b.String()

	case "delete":
		// delete Person; Salary < 30000 { returning ID }
		b.WriteString("deleteFrom(")
		b.WriteString(tblStr)
		b.WriteByte(')')
		if len(clauses) >= 2 {
			whereStr := strings.TrimSpace(clauses[1])
			if whereStr != "" {
				b.WriteString(".Where(")
				b.WriteString(whereStr)
				b.WriteByte(')')
			}
		}
		for _, rawLine := range strings.Split(strings.ReplaceAll(body, ";", "\n"), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" {
				continue
			}
			if hasKeywordAt(line, 0, "returning") {
				ret := strings.TrimSpace(line[len("returning"):])
				b.WriteString(".Returning(")
				b.WriteString(ret)
				b.WriteByte(')')
			}
		}
		return b.String()

	case "insert", "set", "upsert":
		// Positional (all columns): insert Staff { 1, "ada@example.com", "Ada", 80000 }
		// Named columns:            insert Staff { Email = "ada@example.com"; Name = "Ada" }
		// Upsert:                   upsert Staff; Email { Email = "ada@example.com"; Name = "Ada" }
		var cols []string
		var vals []string
		var posVals []string
		var doUpdates []string
		var returning string
		for _, rawLine := range strings.Split(strings.ReplaceAll(body, ";", "\n"), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" {
				continue
			}
			if hasKeywordAt(line, 0, "returning") {
				returning = strings.TrimSpace(line[len("returning"):])
				continue
			}
			if eqIdx := strings.IndexByte(line, '='); eqIdx > 0 {
				col := strings.TrimSpace(line[:eqIdx])
				val := strings.TrimSpace(line[eqIdx+1:])
				cols = append(cols, fmt.Sprintf("%q", col))
				vals = append(vals, val)
				doUpdates = append(doUpdates, fmt.Sprintf("set(%q, excluded.%s)", col, col))
			} else {
				posVals = append(posVals, strings.TrimRight(line, ","))
			}
		}
		if kind == "set" {
			b.WriteString("Set(")
			b.WriteString(tblStr)
			b.WriteByte(')')
		} else {
			b.WriteString("insert(")
			b.WriteString(tblStr)
			b.WriteByte(')')
		}
		if len(cols) > 0 {
			b.WriteString(".Columns(")
			b.WriteString(strings.Join(cols, ", "))
			b.WriteString(").Values(")
			b.WriteString(strings.Join(vals, ", "))
			b.WriteByte(')')
		} else if len(posVals) > 0 {
			b.WriteString(".Values(")
			b.WriteString(strings.Join(posVals, ", "))
			b.WriteByte(')')
		}
		if kind == "upsert" && len(clauses) >= 2 {
			confCols := strings.TrimSpace(clauses[1])
			if confCols != "" {
				b.WriteString(".OnConflict(")
				b.WriteString(confCols)
				b.WriteString(").DoUpdate(")
				b.WriteString(strings.Join(doUpdates, ", "))
				b.WriteByte(')')
			}
		}
		if returning != "" {
			b.WriteString(".Returning(")
			b.WriteString(returning)
			b.WriteByte(')')
		}
		return b.String()
	}
	return ""
}

// desugarSwitchExprs converts Go `switch [tag] { case cond: val ... default: val }`
// inside SQL blocks into `caseWhen(...)` / `caseOf(...)` expressions.
func desugarSwitchExprs(s string) string {
	var out bytes.Buffer
	i := 0
	n := len(s)
	for i < n {
		if s[i] == '"' || s[i] == '`' || s[i] == '\'' {
			end := scanQuoted(s, i)
			out.WriteString(s[i:end])
			i = end
			continue
		}
		if hasKeywordAt(s, i, "switch") {
			j := skipWS(s, i+len("switch"))
			if bracePos, ok := findHeaderBrace(s, j); ok {
				if braceEnd, ok2 := findMatchingDelim(s, bracePos, '{', '}'); ok2 {
					tag := strings.TrimSpace(s[j:bracePos])
					swBody := s[bracePos+1 : braceEnd]
					out.WriteString(compileSwitchToCase(tag, swBody))
					i = braceEnd + 1
					continue
				}
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func compileSwitchToCase(tag, swBody string) string {
	// Normalize newlines and semicolons between branches
	var b strings.Builder
	hasTag := tag != ""
	if hasTag {
		b.WriteString("caseOf(")
		b.WriteString(tag)
		b.WriteByte(')')
	}

	// Split branches by `case` / `default` keywords at top level
	type branch struct {
		isDefault bool
		cond      string
		val       string
	}
	var branches []branch
	i := 0
	n := len(swBody)
	for i < n {
		i = skipWS(swBody, i)
		if i >= n {
			break
		}
		if swBody[i] == ';' {
			i++
			continue
		}
		if hasKeywordAt(swBody, i, "case") {
			cStart := skipWS(swBody, i+4)
			colon := findTopLevelColon(swBody, cStart)
			if colon < 0 {
				break
			}
			cond := strings.TrimSpace(swBody[cStart:colon])
			vStart := skipWS(swBody, colon+1)
			vEnd := findNextBranch(swBody, vStart)
			val := strings.TrimSpace(strings.TrimRight(swBody[vStart:vEnd], ";"))
			branches = append(branches, branch{cond: cond, val: val})
			i = vEnd
		} else if hasKeywordAt(swBody, i, "default") {
			cStart := skipWS(swBody, i+7)
			if cStart < n && swBody[cStart] == ':' {
				vStart := skipWS(swBody, cStart+1)
				vEnd := findNextBranch(swBody, vStart)
				val := strings.TrimSpace(strings.TrimRight(swBody[vStart:vEnd], ";"))
				branches = append(branches, branch{isDefault: true, val: val})
				i = vEnd
			} else {
				i++
			}
		} else {
			i++
		}
	}

	started := hasTag
	for _, br := range branches {
		if br.isDefault {
			if started {
				b.WriteString(".Else(")
				b.WriteString(br.val)
				b.WriteByte(')')
			}
			continue
		}
		if !started {
			b.WriteString("caseWhen(")
			b.WriteString(br.cond)
			b.WriteString(", ")
			b.WriteString(br.val)
			b.WriteByte(')')
			started = true
		} else {
			b.WriteString(".When(")
			b.WriteString(br.cond)
			b.WriteString(", ")
			b.WriteString(br.val)
			b.WriteByte(')')
		}
	}
	if !started {
		return "NULL"
	}
	return b.String()
}

func findTopLevelColon(s string, start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '"' || s[i] == '`' || s[i] == '\'' {
			i = scanQuoted(s, i) - 1
			continue
		}
		switch s[i] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findNextBranch(s string, start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '"' || s[i] == '`' || s[i] == '\'' {
			i = scanQuoted(s, i) - 1
			continue
		}
		switch s[i] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && (hasKeywordAt(s, i, "case") || hasKeywordAt(s, i, "default")) {
				return i
			}
		}
	}
	return len(s)
}
