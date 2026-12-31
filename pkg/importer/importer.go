package importer

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"scriptgo/pkg/sqlgen"
)

// Kind identifies what a ScriptGo import path resolves to.
type Kind int

const (
	KindStdlib Kind = iota
	KindCode        // .sgo
	KindSQLite      // .sqlite, .sqlite3, .db
	KindCSV         // .csv
	KindTSV         // .tsv
	KindJSON        // .json
	KindJSONL       // .jsonl, .ndjson
	KindSQL         // .sql
)

var stdlibNames = map[string]bool{
	"fmt":     true,
	"sql":     true,
	"strings": true,
	"math":    true,
	"json":    true,
	"os":      true,
}

// Classify determines the import kind and default binding name for an import path.
func Classify(importPath string) (Kind, string) {
	if stdlibNames[importPath] {
		return KindStdlib, importPath
	}
	ext := strings.ToLower(filepath.Ext(importPath))
	base := filepath.Base(importPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	stem = sanitizeIdent(stem)

	switch ext {
	case ".sgo":
		return KindCode, stem
	case ".sqlite", ".sqlite3", ".db":
		return KindSQLite, stem
	case ".csv":
		return KindCSV, stem
	case ".tsv":
		return KindTSV, stem
	case ".json":
		return KindJSON, stem
	case ".jsonl", ".ndjson":
		return KindJSONL, stem
	case ".sql":
		return KindSQL, stem
	default:
		// Extensionless path: assume .sgo code module relative to importer
		return KindCode, stem
	}
}

func sanitizeIdent(s string) string {
	var b strings.Builder
	for i, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || (i > 0 && r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" {
		return "data"
	}
	return res
}

// ResolvePath resolves an import path relative to the importing file's directory.
func ResolvePath(baseDir, importPath string) string {
	if filepath.IsAbs(importPath) {
		return importPath
	}
	if baseDir == "" {
		baseDir = "."
	}
	return filepath.Join(baseDir, filepath.FromSlash(importPath))
}

// LoadedTable holds schema and rows loaded from a CSV, TSV, JSON, or JSONL data import.
type LoadedTable struct {
	TableName string
	Columns   []sqlgen.ColumnDef
	Rows      [][]any
}

// ToSQLStatements compiles a LoadedTable into CREATE TABLE IF NOT EXISTS + INSERT statements.
func (t *LoadedTable) ToSQLStatements() []sqlgen.Statement {
	var stmts []sqlgen.Statement
	create := &sqlgen.CreateTableStmt{
		Name:        t.TableName,
		IfNotExists: true,
		Columns:     t.Columns,
	}
	stmts = append(stmts, create)

	if len(t.Rows) == 0 {
		return stmts
	}

	colNames := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		colNames[i] = c.Name
	}

	// Batch inserts in chunks of 100 rows for clean, fast SQLite SQL.
	const batchSize = 100
	for start := 0; start < len(t.Rows); start += batchSize {
		end := start + batchSize
		if end > len(t.Rows) {
			end = len(t.Rows)
		}
		ins := &sqlgen.InsertStmt{
			Table:   t.TableName,
			Columns: colNames,
		}
		for _, row := range t.Rows[start:end] {
			exprs := make([]*sqlgen.Expr, len(row))
			for j, cell := range row {
				exprs[j] = sqlgen.LitExpr(cell)
			}
			ins.ValuesRows = append(ins.ValuesRows, exprs)
		}
		stmts = append(stmts, ins)
	}
	return stmts
}

// LoadDelimited loads a CSV or TSV file into a LoadedTable with automatic type inference.
func LoadDelimited(filePath, tableName string, comma rune) (*LoadedTable, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("import data %q: %w", filePath, err)
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.Comma = comma
	r.FieldsPerRecord = -1

	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse delimited file %q: %w", filePath, err)
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("delimited file %q is empty", filePath)
	}

	headers := records[0]
	for i, h := range headers {
		h = strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
		if h == "" {
			h = fmt.Sprintf("col_%d", i+1)
		}
		headers[i] = h
	}

	dataRecords := records[1:]
	colTypes := make([]string, len(headers))
	for c := range headers {
		colTypes[c] = inferCSVColumnType(dataRecords, c)
	}

	cols := make([]sqlgen.ColumnDef, len(headers))
	for i, h := range headers {
		cols[i] = sqlgen.ColumnDef{
			GoField: h,
			Name:    h,
			Type:    colTypes[i],
		}
	}

	rows := make([][]any, 0, len(dataRecords))
	for _, rec := range dataRecords {
		row := make([]any, len(headers))
		for c := range headers {
			if c >= len(rec) || strings.TrimSpace(rec[c]) == "" {
				row[c] = nil
				continue
			}
			raw := strings.TrimSpace(rec[c])
			row[c] = convertByType(raw, colTypes[c])
		}
		rows = append(rows, row)
	}

	return &LoadedTable{
		TableName: tableName,
		Columns:   cols,
		Rows:      rows,
	}, nil
}

func inferCSVColumnType(records [][]string, col int) string {
	seenNonEmpty := false
	allInt := true
	allFloat := true

	for _, rec := range records {
		if col >= len(rec) {
			continue
		}
		v := strings.TrimSpace(rec[col])
		if v == "" {
			continue
		}
		seenNonEmpty = true
		if allInt {
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				allInt = false
			}
		}
		if allFloat {
			if _, err := strconv.ParseFloat(v, 64); err != nil {
				allFloat = false
			}
		}
		if !allInt && !allFloat {
			return "TEXT"
		}
	}
	if !seenNonEmpty {
		return "TEXT"
	}
	if allInt {
		return "INTEGER"
	}
	if allFloat {
		return "REAL"
	}
	return "TEXT"
}

func convertByType(raw, sqlType string) any {
	switch sqlType {
	case "INTEGER":
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case "REAL":
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
	}
	return raw
}

// LoadJSON loads a .json file (array of objects or single object) into a LoadedTable.
func LoadJSON(filePath, tableName string) (*LoadedTable, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("import json %q: %w", filePath, err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, fmt.Errorf("json file %q is empty", filePath)
	}

	var objs []map[string]any
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &objs); err != nil {
			return nil, fmt.Errorf("parse json array %q: %w", filePath, err)
		}
	} else if strings.HasPrefix(trimmed, "{") {
		var single map[string]any
		if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
			return nil, fmt.Errorf("parse json object %q: %w", filePath, err)
		}
		objs = []map[string]any{single}
	} else {
		return nil, fmt.Errorf("json file %q must contain an object or array of objects", filePath)
	}

	return objectsToLoadedTable(objs, tableName)
}

// LoadJSONL loads a newline-delimited JSON (.jsonl / .ndjson) file into a LoadedTable.
func LoadJSONL(filePath, tableName string) (*LoadedTable, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("import jsonl %q: %w", filePath, err)
	}
	defer f.Close()

	var objs []map[string]any
	reader := bufio.NewReader(f)
	lineNo := 0
	for {
		line, err := reader.ReadString('\n')
		lineNo++
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			var obj map[string]any
			if jErr := json.Unmarshal([]byte(trimmed), &obj); jErr != nil {
				return nil, fmt.Errorf("parse jsonl %q line %d: %w", filePath, lineNo, jErr)
			}
			objs = append(objs, obj)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read jsonl %q: %w", filePath, err)
		}
	}

	return objectsToLoadedTable(objs, tableName)
}

func objectsToLoadedTable(objs []map[string]any, tableName string) (*LoadedTable, error) {
	if len(objs) == 0 {
		return &LoadedTable{
			TableName: tableName,
			Columns:   []sqlgen.ColumnDef{{GoField: "data", Name: "data", Type: "TEXT"}},
		}, nil
	}

	keySet := map[string]bool{}
	for _, o := range objs {
		for k := range o {
			keySet[k] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	cols := make([]sqlgen.ColumnDef, len(keys))
	for i, k := range keys {
		cols[i] = sqlgen.ColumnDef{
			GoField: k,
			Name:    k,
			Type:    inferJSONColumnType(objs, k),
		}
	}

	rows := make([][]any, 0, len(objs))
	for _, o := range objs {
		row := make([]any, len(keys))
		for i, k := range keys {
			val, ok := o[k]
			if !ok || val == nil {
				row[i] = nil
				continue
			}
			row[i] = normalizeJSONValue(val, cols[i].Type)
		}
		rows = append(rows, row)
	}

	return &LoadedTable{
		TableName: tableName,
		Columns:   cols,
		Rows:      rows,
	}, nil
}

func inferJSONColumnType(objs []map[string]any, key string) string {
	seen := false
	allInt := true
	allFloat := true

	for _, o := range objs {
		v, ok := o[key]
		if !ok || v == nil {
			continue
		}
		seen = true
		switch x := v.(type) {
		case bool:
			// store bool as INTEGER 0/1
		case float64:
			if x != float64(int64(x)) {
				allInt = false
			}
		default:
			return "TEXT"
		}
	}
	if !seen {
		return "TEXT"
	}
	if allInt {
		return "INTEGER"
	}
	if allFloat {
		return "REAL"
	}
	return "TEXT"
}

func normalizeJSONValue(v any, colType string) any {
	switch x := v.(type) {
	case nil:
		return nil
	case bool:
		if x {
			return int64(1)
		}
		return int64(0)
	case float64:
		if colType == "INTEGER" && x == float64(int64(x)) {
			return int64(x)
		}
		return x
	case string:
		return x
	default:
		// Nested objects/arrays are stored as canonical JSON text for SQLite JSON functions (->, ->>, json_extract, json_each).
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

// LoadSQLScript loads a .sql file and splits it into individual SQLite statements,
// respecting string literals, comments, and trigger BEGIN ... END blocks.
func LoadSQLScript(filePath string) ([]sqlgen.Statement, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("import sql %q: %w", filePath, err)
	}
	parts := SplitSQLStatements(string(data))
	stmts := make([]sqlgen.Statement, 0, len(parts))
	for _, p := range parts {
		stmts = append(stmts, &sqlgen.RawStmt{SQL: p})
	}
	return stmts, nil
}

// SplitSQLStatements splits raw SQL text into statements while respecting quotes,
// comments, and SQLite CREATE TRIGGER ... BEGIN ... END blocks.
func SplitSQLStatements(sqlText string) []string {
	var stmts []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	inLineComment := false
	inBlockComment := false
	beginDepth := 0

	n := len(sqlText)
	for i := 0; i < n; i++ {
		ch := sqlText[i]
		next := byte(0)
		if i+1 < n {
			next = sqlText[i+1]
		}

		if inLineComment {
			cur.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			cur.WriteByte(ch)
			if ch == '*' && next == '/' {
				cur.WriteByte(next)
				i++
				inBlockComment = false
			}
			continue
		}
		if inSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				if next == '\'' {
					cur.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			cur.WriteByte(ch)
			if ch == '"' {
				if next == '"' {
					cur.WriteByte(next)
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}

		if ch == '-' && next == '-' {
			inLineComment = true
			cur.WriteByte(ch)
			cur.WriteByte(next)
			i++
			continue
		}
		if ch == '/' && next == '*' {
			inBlockComment = true
			cur.WriteByte(ch)
			cur.WriteByte(next)
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			cur.WriteByte(ch)
			continue
		}

		// Track trigger BEGIN ... END blocks
		if isWordAt(sqlText, i, "BEGIN") {
			// Only count BEGIN inside CREATE TRIGGER, not standalone BEGIN TRANSACTION
			if strings.Contains(strings.ToUpper(cur.String()), "TRIGGER") {
				beginDepth++
			}
		} else if isWordAt(sqlText, i, "END") && beginDepth > 0 {
			beginDepth--
		}

		if ch == ';' && beginDepth == 0 {
			s := strings.TrimSpace(cur.String())
			if s != "" {
				stmts = append(stmts, s)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}

	if tail := strings.TrimSpace(cur.String()); tail != "" {
		stmts = append(stmts, tail)
	}
	return stmts
}

func isWordAt(s string, idx int, word string) bool {
	if idx+len(word) > len(s) {
		return false
	}
	if !strings.EqualFold(s[idx:idx+len(word)], word) {
		return false
	}
	if idx > 0 && isIdentByte(s[idx-1]) {
		return false
	}
	if idx+len(word) < len(s) && isIdentByte(s[idx+len(word)]) {
		return false
	}
	return true
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}
