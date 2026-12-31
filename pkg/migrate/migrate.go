package migrate

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"scriptgo/pkg/importer"
	"scriptgo/pkg/runtime"
)

// MigratePath concurrently converts .sql -> .sgo (or .sgo -> .sql when toSQL is true)
// landing each output file in the same folder as its input, using at most `workers` goroutines.
func MigratePath(root string, toSQL bool, workers int) (int, error) {
	if workers <= 0 {
		workers = 10
	}
	srcExt := ".sql"
	dstExt := ".sgo"
	if toSQL {
		srcExt = ".sgo"
		dstExt = ".sql"
	}

	var files []string
	info, err := os.Stat(root)
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		files = append(files, root)
	} else {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), srcExt) {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}

	if len(files) == 0 {
		return 0, nil
	}

	jobs := make(chan string, len(files))
	for _, f := range files {
		jobs <- f
	}
	close(jobs)

	var count int64
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup

	numWorkers := workers
	if len(files) < numWorkers {
		numWorkers = len(files)
	}

	for w := 0; w < numWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				outPath := strings.TrimSuffix(path, filepath.Ext(path)) + dstExt
				var outContent string
				var convErr error
				if toSQL {
					outContent, convErr = runtime.EmitFile(path)
				} else {
					raw, rErr := os.ReadFile(path)
					if rErr != nil {
						convErr = rErr
					} else {
						outContent = SQLToSGO(string(raw))
					}
				}
				if convErr == nil {
					convErr = os.WriteFile(outPath, []byte(outContent), 0644)
				}
				if convErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("%s: %w", path, convErr)
					}
					errMu.Unlock()
					continue
				}
				atomic.AddInt64(&count, 1)
			}
		}()
	}

	wg.Wait()
	return int(count), firstErr
}

var (
	reDrop        = regexp.MustCompile(`(?is)^DROP\s+(TABLE|VIEW|INDEX|TRIGGER)\s+(IF\s+EXISTS\s+)?("[^"]+"|\w+)$`)
	reCreateView  = regexp.MustCompile(`(?is)^CREATE\s+(?:TEMP(?:ORARY)?\s+)?VIEW\s+(IF\s+NOT\s+EXISTS\s+)?("[^"]+"|\w+)\s+AS\s+(.+)$`)
	reCreateIndex = regexp.MustCompile(`(?is)^CREATE\s+(UNIQUE\s+)?INDEX\s+(IF\s+NOT\s+EXISTS\s+)?("[^"]+"|\w+)\s+ON\s+("[^"]+"|\w+)\s*\((.+)\)(?:\s+WHERE\s+(.+))?$`)
	reCreateTable = regexp.MustCompile(`(?is)^CREATE\s+(?:TEMP(?:ORARY)?\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?("[^"]+"|\w+)\s*\((.+)\)$`)
	reSelect      = regexp.MustCompile(`(?is)^SELECT\s+(DISTINCT\s+)?(.+?)\s+FROM\s+("[^"]+"|\w+)(?:\s+(?:AS\s+)?(\w+))?(?:\s+WHERE\s+(.+?))?(?:\s+GROUP\s+BY\s+(.+?))?(?:\s+ORDER\s+BY\s+(.+?))?(?:\s+LIMIT\s+(\d+))?$`)
)

// SQLToSGO translates SQLite SQL text into ScriptGo (.sgo) source code.
func SQLToSGO(sqlText string) string {
	stmts := importer.SplitSQLStatements(sqlText)
	if len(stmts) == 0 {
		return ""
	}
	var b strings.Builder
	for i, st := range stmts {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(translateStmt(st))
		b.WriteByte('\n')
	}
	return b.String()
}

func translateStmt(st string) string {
	trimmed := strings.TrimSpace(st)
	if m := reDrop.FindStringSubmatch(trimmed); m != nil {
		kind := strings.ToLower(m[1])
		kindMethod := strings.ToUpper(kind[:1]) + kind[1:]
		ifExists := strings.TrimSpace(m[2]) != ""
		name := strings.Trim(m[3], `"`)
		if ifExists {
			return fmt.Sprintf("drop.%s(%q).IfExists()", kindMethod, name)
		}
		return fmt.Sprintf("drop.%s(%q)", kindMethod, name)
	}

	if m := reCreateView.FindStringSubmatch(trimmed); m != nil {
		ifNotExists := strings.TrimSpace(m[1]) != ""
		name := strings.Trim(m[2], `"`)
		inner := translateStmt(m[3])
		hdr := fmt.Sprintf("view %s", name)
		if ifNotExists {
			hdr += "; not exists"
		}
		return fmt.Sprintf("%s {\n\t%s\n}", hdr, strings.ReplaceAll(inner, "\n", "\n\t"))
	}

	if m := reCreateIndex.FindStringSubmatch(trimmed); m != nil {
		unique := strings.TrimSpace(m[1]) != ""
		ifNotExists := strings.TrimSpace(m[2]) != ""
		idxName := strings.Trim(m[3], `"`)
		tblName := strings.Trim(m[4], `"`)
		cols := strings.TrimSpace(m[5])
		out := fmt.Sprintf("create.Index(%q, %q, %q)", idxName, tblName, cols)
		if unique {
			out += ".Unique()"
		}
		if ifNotExists {
			out += ".IfNotExists()"
		}
		return out
	}

	if m := reCreateTable.FindStringSubmatch(trimmed); m != nil {
		name := strings.Trim(m[1], `"`)
		cols := splitTopLevelCSV(m[2])
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("table %s {\n", name))
		for _, c := range cols {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			fields := strings.Fields(c)
			if len(fields) >= 2 {
				colName := strings.Trim(fields[0], `"`)
				sqlType := strings.ToUpper(fields[1])
				goType := "string"
				switch {
				case strings.Contains(sqlType, "INT"):
					goType = "int64"
				case strings.Contains(sqlType, "REAL"), strings.Contains(sqlType, "FLOAT"), strings.Contains(sqlType, "DOUBLE"):
					goType = "float64"
				case strings.Contains(sqlType, "BLOB"):
					goType = "[]byte"
				}
				sb.WriteString(fmt.Sprintf("\t%s %s\n", colName, goType))
			}
		}
		sb.WriteString("}")
		return sb.String()
	}

	if m := reSelect.FindStringSubmatch(trimmed); m != nil {
		distinct := strings.TrimSpace(m[1]) != ""
		cols := strings.TrimSpace(m[2])
		tbl := strings.Trim(m[3], `"`)
		alias := strings.TrimSpace(m[4])
		where := strings.TrimSpace(m[5])
		groupBy := strings.TrimSpace(m[6])
		orderBy := strings.TrimSpace(m[7])

		var hdr strings.Builder
		hdr.WriteString("from ")
		hdr.WriteString(tbl)
		if alias != "" && !strings.EqualFold(alias, "WHERE") && !strings.EqualFold(alias, "GROUP") && !strings.EqualFold(alias, "ORDER") {
			hdr.WriteByte(' ')
			hdr.WriteString(alias)
		}
		if where != "" {
			hdr.WriteString("; ")
			hdr.WriteString(sqlCondToGo(where))
		}
		var sb strings.Builder
		sb.WriteString(hdr.String())
		sb.WriteString(" {\n")
		if groupBy != "" {
			sb.WriteString(fmt.Sprintf("\tgroup %s\n", groupBy))
		}
		if orderBy != "" {
			sb.WriteString(fmt.Sprintf("\torder %s\n", strings.ReplaceAll(orderBy, " DESC", "; desc")))
		}
		if distinct {
			sb.WriteString(fmt.Sprintf("\tdistinct(%s)\n", cols))
		} else {
			sb.WriteString(fmt.Sprintf("\t%s\n", cols))
		}
		sb.WriteString("}")
		return sb.String()
	}

	// Preserve any other SQLite statement losslessly using rawStmt(`...`)
	escaped := strings.ReplaceAll(trimmed, "`", "` + \"`\" + `")
	return fmt.Sprintf("rawStmt(`%s`)", escaped)
}

func sqlCondToGo(s string) string {
	s = regexp.MustCompile(`(?i)\bAND\b`).ReplaceAllString(s, "&&")
	s = regexp.MustCompile(`(?i)\bOR\b`).ReplaceAllString(s, "||")
	s = regexp.MustCompile(`(?i)\s=\s`).ReplaceAllString(s, " == ")
	return s
}

func splitTopLevelCSV(s string) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}
