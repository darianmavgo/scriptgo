package sqlgen

import (
	"fmt"
	"strings"
)

// RawStmt wraps any verbatim SQLite SQL statement.
type RawStmt struct {
	SQL string
}

func (s *RawStmt) ToSQL() string {
	return strings.TrimRight(strings.TrimSpace(s.SQL), ";")
}

// PragmaStmt represents PRAGMA [schema.]name [= value | (arg)].
type PragmaStmt struct {
	Schema  string
	Name    string
	HasVal  bool
	Value   string
	IsCall  bool // PRAGMA table_info('users') vs PRAGMA journal_mode = WAL
}

func (s *PragmaStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("PRAGMA ")
	if s.Schema != "" {
		b.WriteString(QuoteIdent(s.Schema))
		b.WriteByte('.')
	}
	b.WriteString(s.Name)
	if s.HasVal {
		if s.IsCall {
			b.WriteByte('(')
			b.WriteString(s.Value)
			b.WriteByte(')')
		} else {
			b.WriteString(" = ")
			b.WriteString(s.Value)
		}
	}
	return b.String()
}

// AttachStmt represents ATTACH DATABASE 'file' AS "schema".
type AttachStmt struct {
	FilePath string
	Schema   string
}

func (s *AttachStmt) ToSQL() string {
	return fmt.Sprintf("ATTACH DATABASE %s AS %s", FormatLiteral(s.FilePath), QuoteIdent(s.Schema))
}

// DetachStmt represents DETACH DATABASE "schema".
type DetachStmt struct {
	Schema string
}

func (s *DetachStmt) ToSQL() string {
	return fmt.Sprintf("DETACH DATABASE %s", QuoteIdent(s.Schema))
}

// VacuumStmt represents VACUUM [schema] [INTO 'file'].
type VacuumStmt struct {
	Schema   string
	IntoFile string
}

func (s *VacuumStmt) ToSQL() string {
	var b strings.Builder
	b.WriteString("VACUUM")
	if s.Schema != "" {
		b.WriteByte(' ')
		b.WriteString(QuoteIdent(s.Schema))
	}
	if s.IntoFile != "" {
		b.WriteString(" INTO ")
		b.WriteString(FormatLiteral(s.IntoFile))
	}
	return b.String()
}

// AnalyzeStmt represents ANALYZE [target].
type AnalyzeStmt struct {
	Target string
}

func (s *AnalyzeStmt) ToSQL() string {
	if s.Target == "" {
		return "ANALYZE"
	}
	return "ANALYZE " + QuoteQualified(s.Target)
}

// ReindexStmt represents REINDEX [target].
type ReindexStmt struct {
	Target string
}

func (s *ReindexStmt) ToSQL() string {
	if s.Target == "" {
		return "REINDEX"
	}
	return "REINDEX " + QuoteQualified(s.Target)
}

// ExplainStmt represents EXPLAIN [QUERY PLAN] <stmt>.
type ExplainStmt struct {
	QueryPlan bool
	Inner     Statement
}

func (s *ExplainStmt) ToSQL() string {
	if s.QueryPlan {
		return "EXPLAIN QUERY PLAN " + s.Inner.ToSQL()
	}
	return "EXPLAIN " + s.Inner.ToSQL()
}

// TxStmt represents BEGIN / COMMIT / ROLLBACK / SAVEPOINT / RELEASE.
type TxStmt struct {
	Kind string // BEGIN, COMMIT, ROLLBACK, SAVEPOINT, RELEASE
	Mode string // DEFERRED, IMMEDIATE, EXCLUSIVE (for BEGIN)
	Name string // savepoint name
}

func (s *TxStmt) ToSQL() string {
	switch strings.ToUpper(s.Kind) {
	case "BEGIN":
		if s.Mode != "" {
			return "BEGIN " + strings.ToUpper(s.Mode) + " TRANSACTION"
		}
		return "BEGIN TRANSACTION"
	case "COMMIT":
		return "COMMIT"
	case "ROLLBACK":
		if s.Name != "" {
			return "ROLLBACK TO SAVEPOINT " + QuoteIdent(s.Name)
		}
		return "ROLLBACK"
	case "SAVEPOINT":
		return "SAVEPOINT " + QuoteIdent(s.Name)
	case "RELEASE":
		return "RELEASE SAVEPOINT " + QuoteIdent(s.Name)
	default:
		return s.Kind
	}
}
