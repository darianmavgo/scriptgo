package runtime

import (
	"fmt"
	"go/ast"
	"strconv"
	"strings"
	"unicode"

	"scriptgo/pkg/sqlgen"
)

// BuildTableFromTypeSpec converts a Go `type Name struct { ... }` declaration into a ScriptGo TableVal
// with complete SQLite column definitions, constraints, and table options.
func BuildTableFromTypeSpec(ts *ast.TypeSpec) (*TableVal, error) {
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return nil, nil // non-struct type alias; ignore gracefully
	}

	tbl := &TableVal{
		Name:       ToSnakeCase(ts.Name.Name),
		FieldToCol: make(map[string]string),
	}

	for _, field := range st.Fields.List {
		tagStr := ""
		if field.Tag != nil {
			unq, err := strconv.Unquote(field.Tag.Value)
			if err == nil {
				tagStr = unq
			} else {
				tagStr = strings.Trim(field.Tag.Value, "`\"")
			}
		}
		tags := parseStructTags(tagStr)

		// Blank metadata field: `_ struct{} `table:"users" strict:"true" pk:"a,b"``
		if len(field.Names) == 1 && field.Names[0].Name == "_" {
			applyTableMetaTags(tbl, tags)
			continue
		}

		sqlType := goTypeToSQLite(field.Type)
		if t, ok := tags["type"]; ok && t != "" {
			sqlType = strings.ToUpper(t)
		} else if t, ok := tags["sql"]; ok && t != "" {
			sqlType = strings.ToUpper(t)
		}

		for _, ident := range field.Names {
			colName := ToSnakeCase(ident.Name)
			if c, ok := tags["col"]; ok && c != "" {
				colName = c
			}

			col := sqlgen.ColumnDef{
				GoField: ident.Name,
				Name:    colName,
				Type:    sqlType,
			}

			if pkVal, hasPK := tags["pk"]; hasPK {
				col.PrimaryKey = true
				for _, tok := range strings.Fields(strings.ToLower(pkVal)) {
					switch tok {
					case "auto", "autoincrement":
						col.AutoIncrement = true
						// SQLite requires INTEGER PRIMARY KEY AUTOINCREMENT
						col.Type = "INTEGER"
					case "asc":
						col.PKOrder = "ASC"
					case "desc":
						col.PKOrder = "DESC"
					}
				}
			}

			if nnVal, hasNN := tags["notnull"]; hasNN {
				col.NotNull = true
				if nnVal != "" && nnVal != "true" {
					col.NotNullConf = nnVal
				}
			}

			if uVal, hasU := tags["unique"]; hasU {
				col.Unique = true
				if uVal != "" && uVal != "true" {
					col.UniqueConf = uVal
				}
			}

			if defVal, hasDef := tags["default"]; hasDef {
				col.Default = defVal
			}

			if chkVal, hasChk := tags["check"]; hasChk {
				col.Check = chkVal
			}

			if collVal, hasColl := tags["collate"]; hasColl {
				col.Collate = collVal
			}

			if fkVal, hasFK := tags["fk"]; hasFK {
				col.ForeignKey = fkVal
			}

			if genVal, hasGen := tags["generated"]; hasGen {
				genExpr, genMode := splitGeneratedTag(genVal)
				col.GeneratedExpr = genExpr
				col.GeneratedMode = genMode
			}

			tbl.Columns = append(tbl.Columns, col)
			tbl.FieldToCol[ident.Name] = colName
			tbl.FieldToCol[colName] = colName
		}
	}

	return tbl, nil
}

func applyTableMetaTags(tbl *TableVal, tags map[string]string) {
	if v, ok := tags["table"]; ok && v != "" {
		tbl.Name = v
	}
	if v, ok := tags["schema"]; ok && v != "" {
		tbl.Schema = v
	}
	if v, ok := tags["strict"]; ok && v != "false" {
		tbl.Strict = true
	}
	if v, ok := tags["without_rowid"]; ok && v != "false" {
		tbl.WithoutRowID = true
	}
	if v, ok := tags["temp"]; ok && v != "false" {
		tbl.Temp = true
	}
	if v, ok := tags["pk"]; ok && v != "" {
		tbl.Constraints = append(tbl.Constraints, fmt.Sprintf("PRIMARY KEY (%s)", quoteColList(v)))
	}
	if v, ok := tags["unique"]; ok && v != "" {
		tbl.Constraints = append(tbl.Constraints, fmt.Sprintf("UNIQUE (%s)", quoteColList(v)))
	}
	if v, ok := tags["check"]; ok && v != "" {
		tbl.Constraints = append(tbl.Constraints, fmt.Sprintf("CHECK (%s)", v))
	}
	if v, ok := tags["fk"]; ok && v != "" {
		up := strings.ToUpper(strings.TrimSpace(v))
		if strings.HasPrefix(up, "FOREIGN KEY") {
			tbl.Constraints = append(tbl.Constraints, v)
		} else {
			tbl.Constraints = append(tbl.Constraints, "FOREIGN KEY "+v)
		}
	}
}

func quoteColList(csvCols string) string {
	parts := strings.Split(csvCols, ",")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		// Preserve ASC/DESC if present
		fields := strings.Fields(p)
		if len(fields) == 1 {
			parts[i] = sqlgen.QuoteIdent(fields[0])
		} else if len(fields) > 1 {
			parts[i] = sqlgen.QuoteIdent(fields[0]) + " " + strings.Join(fields[1:], " ")
		}
	}
	return strings.Join(parts, ", ")
}

func splitGeneratedTag(val string) (string, string) {
	trimmed := strings.TrimSpace(val)
	upper := strings.ToUpper(trimmed)
	if strings.HasSuffix(upper, " STORED") {
		return strings.TrimSpace(trimmed[:len(trimmed)-len(" STORED")]), "STORED"
	}
	if strings.HasSuffix(upper, " VIRTUAL") {
		return strings.TrimSpace(trimmed[:len(trimmed)-len(" VIRTUAL")]), "VIRTUAL"
	}
	return trimmed, "VIRTUAL"
}

func goTypeToSQLite(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		switch t.Name {
		case "int", "int8", "int16", "int32", "int64",
			"uint", "uint8", "uint16", "uint32", "uint64", "bool":
			return "INTEGER"
		case "float32", "float64":
			return "REAL"
		case "string":
			return "TEXT"
		case "any":
			return "ANY"
		default:
			return "TEXT"
		}
	case *ast.ArrayType:
		if id, ok := t.Elt.(*ast.Ident); ok && id.Name == "byte" {
			return "BLOB"
		}
		return "TEXT"
	case *ast.StarExpr:
		// Nullable pointer types like *int, *string
		return goTypeToSQLite(t.X)
	case *ast.InterfaceType:
		return "ANY"
	default:
		return "TEXT"
	}
}

// parseStructTags parses both standard Go tags (`key:"value"`) and bare boolean flags (`notnull unique pk`).
func parseStructTags(tag string) map[string]string {
	res := make(map[string]string)
	i := 0
	n := len(tag)
	for i < n {
		for i < n && (tag[i] == ' ' || tag[i] == '\t' || tag[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && tag[i] != ':' && tag[i] != ' ' && tag[i] != '\t' && tag[i] != ',' {
			i++
		}
		key := strings.ToLower(tag[start:i])
		if key == "" {
			continue
		}
		if i < n && tag[i] == ':' {
			i++ // skip ':'
			if i < n && tag[i] == '"' {
				i++ // skip opening '"'
				var val strings.Builder
				for i < n {
					if tag[i] == '\\' && i+1 < n {
						val.WriteByte(tag[i+1])
						i += 2
						continue
					}
					if tag[i] == '"' {
						i++
						break
					}
					val.WriteByte(tag[i])
					i++
				}
				res[key] = val.String()
			} else {
				vStart := i
				for i < n && tag[i] != ' ' && tag[i] != '\t' {
					i++
				}
				res[key] = tag[vStart:i]
			}
		} else {
			res[key] = "true"
		}
	}
	return res
}

// ToSnakeCase converts Go identifiers like UserID, OrderItem, CreatedAt -> user_id, order_item, created_at.
func ToSnakeCase(s string) string {
	if s == "" {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
