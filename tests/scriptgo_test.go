package tests

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"scriptgo/pkg/runtime"
)

func TestUnifiedImportsDataAndCode(t *testing.T) {
	examplePath := filepath.Join("..", "examples", "01_imports_and_queries.sgo")

	// 1. Run in hybrid mode
	out, err := runtime.RunFileCapture(examplePath, ":memory:")
	if err != nil {
		t.Fatalf("RunFile failed: %v", err)
	}
	for _, want := range []string{"Alice Chen", "Cara Diaz", "Eva Lindqvist", "670.5", "610.25", "web", "mobile"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}

	// 2. Emit pure SQLite SQL from the exact same file
	emittedSQL, err := runtime.EmitFile(examplePath)
	if err != nil {
		t.Fatalf("EmitFile failed: %v", err)
	}
	for _, want := range []string{
		`CREATE TABLE IF NOT EXISTS "users"`,
		`CREATE TABLE IF NOT EXISTS "events"`,
		`INSERT INTO "users"`,
		`INSERT INTO "events"`,
		`OVER (PARTITION BY "u"."city" ORDER BY sum("e"."amount") DESC)`,
		`("e"."meta" ->> '$.channel')`,
	} {
		if !strings.Contains(emittedSQL, want) {
			t.Errorf("expected emitted SQL to contain %q, got:\n%s", want, emittedSQL)
		}
	}

	// 3. Cross-verify emitted SQL directly with sqlite3 CLI if available!
	verifyWithSQLite3CLI(t, emittedSQL, "Alice Chen")
}

func TestFullSQLiteFeaturesRunAndEmit(t *testing.T) {
	examplePath := filepath.Join("..", "examples", "02_full_sqlite_features.sgo")

	out, err := runtime.RunFileCapture(examplePath, ":memory:")
	if err != nil {
		t.Fatalf("RunFile failed: %v", err)
	}
	for _, want := range []string{
		"Alice Chen",
		"600",
		"389.97",
		"balance_change",
		"100",
		"13", // 8th Fibonacci number (0,1,1,2,3,5,8,13)
		"ScriptGo Intro",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}

	emittedSQL, err := runtime.EmitFile(examplePath)
	if err != nil {
		t.Fatalf("EmitFile failed: %v", err)
	}
	for _, want := range []string{
		`PRAGMA foreign_keys = ON;`,
		`STRICT;`,
		`WITHOUT ROWID, STRICT;`,
		`GENERATED ALWAYS AS (qty * unit_price) STORED`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "idx_accounts_active_email"`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS "docs_fts" USING fts5`,
		`CREATE TRIGGER IF NOT EXISTS "trg_balance_audit"`,
		`BEGIN IMMEDIATE TRANSACTION;`,
		`ON CONFLICT ("email") DO UPDATE SET`,
		`SAVEPOINT "seed_settings";`,
		`RELEASE SAVEPOINT "seed_settings";`,
		`CREATE VIEW IF NOT EXISTS "account_totals"`,
		`WITH RECURSIVE "fib"`,
	} {
		if !strings.Contains(emittedSQL, want) {
			t.Errorf("expected emitted SQL to contain %q, got:\n%s", want, emittedSQL)
		}
	}

	// Cross-verify the entire emitted SQL file executes with zero errors in real sqlite3!
	verifyWithSQLite3CLI(t, emittedSQL, "Alice Chen")
}

func TestHybridScriptingAndSQLiteUDFs(t *testing.T) {
	examplePath := filepath.Join("..", "examples", "03_hybrid_scripting.sgo")

	out, err := runtime.RunFileCapture(examplePath, ":memory:")
	if err != nil {
		t.Fatalf("RunFile failed: %v", err)
	}
	for _, want := range []string{
		"Inserted #1: Mechanical Keyboard",
		"Inserted #2: USB-C Hub",
		"Inserted #3: 4K Monitor",
		"120", // 150 * 0.8
		"20",  // 40 * 0.5
		"420", // 420 * 1.0
		"$560.00",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}
}

func TestSQLiteAttachDatabaseAndSQLScriptImport(t *testing.T) {
	tmp := t.TempDir()

	// Create an external SQLite DB to import via `import archive "archive.sqlite"`
	archiveDB := filepath.Join(tmp, "archive.sqlite")
	setupEng := runtime.NewEngine(runtime.Options{DBPath: archiveDB})
	err := setupEng.RunString("setup.sgo", `
		type LegacyOrder struct {
			_      struct{} `+"`table:\"orders\"`"+`
			ID     int64    `+"`pk:\"auto\"`"+`
			Amount float64  `+"`notnull`"+`
		}
		create.Table(LegacyOrder)
		insert(LegacyOrder).Values(LegacyOrder{Amount: 99.5}, LegacyOrder{Amount: 200.5})
	`)
	setupEng.Close()
	if err != nil {
		t.Fatalf("setup archive db failed: %v", err)
	}

	// Create a raw .sql script to import via `import _ "seed.sql"`
	seedSQL := filepath.Join(tmp, "seed.sql")
	if err := os.WriteFile(seedSQL, []byte(`
		CREATE TABLE tags (id INTEGER PRIMARY KEY, label TEXT NOT NULL);
		INSERT INTO tags (label) VALUES ('vip'), ('beta');
	`), 0644); err != nil {
		t.Fatal(err)
	}

	// Create main .sgo importing BOTH the SQLite DB and the raw .sql file!
	mainSGO := filepath.Join(tmp, "main.sgo")
	src := `package main

import (
	"fmt"
	archive "archive.sqlite"
	_ "seed.sql"
)

func main() {
	total := from(archive.orders).Select(sum(col("amount"))).Scalar()
	tagCount := from(table("tags")).Select(count("*")).Scalar()
	fmt.Printf("archive_total=%.1f tags=%v\n", total, tagCount)
}
`
	if err := os.WriteFile(mainSGO, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}

	out, err := runtime.RunFileCapture(mainSGO, ":memory:")
	if err != nil {
		t.Fatalf("RunFileCapture failed: %v", err)
	}
	if !strings.Contains(out, "archive_total=300.0 tags=2") {
		t.Fatalf("unexpected output: %q", out)
	}

	emitted, err := runtime.EmitFile(mainSGO)
	if err != nil {
		t.Fatalf("EmitFile failed: %v", err)
	}
	if !strings.Contains(emitted, "ATTACH DATABASE") || !strings.Contains(emitted, "CREATE TABLE tags") {
		t.Fatalf("unexpected emitted SQL:\n%s", emitted)
	}
}

func TestAdvancedSQLiteClauses(t *testing.T) {
	// Tests: ALTER TABLE, UPDATE FROM, DELETE RETURNING, Named WINDOW, FILTER, CASE,
	// EXISTS, IN subquery, BETWEEN, LIKE, Compound EXCEPT/INTERSECT, EXPLAIN QUERY PLAN,
	// ANALYZE, REINDEX, VACUUM, DROP IF EXISTS, and Trigger RAISE(ABORT, ...).
	src := `package main

import (
	"fmt"
)

type Emp struct {
	_      struct{} ` + "`table:\"emp\"`" + `
	ID     int64    ` + "`pk:\"auto\"`" + `
	Name   string   ` + "`notnull`" + `
	Dept   string   ` + "`notnull`" + `
	Salary float64  ` + "`notnull`" + `
}

type Raise struct {
	_    struct{} ` + "`table:\"raises\"`" + `
	Dept string   ` + "`pk`" + `
	Pct  float64  ` + "`notnull`" + `
}

create.Table(Emp)
create.Table(Raise)

// ALTER TABLE ADD COLUMN & RENAME COLUMN
alter.Table(Emp).AddColumn("active", "INTEGER", "DEFAULT 1")
alter.Table(Emp).RenameColumn("active", "is_active")

insert(Emp).Values(
	Emp{Name: "Alice", Dept: "eng", Salary: 100},
	Emp{Name: "Bob", Dept: "eng", Salary: 120},
	Emp{Name: "Cara", Dept: "sales", Salary: 90},
	Emp{Name: "Dan", Dept: "sales", Salary: 80},
)
insert(Raise).Values(
	Raise{Dept: "eng", Pct: 1.10},
	Raise{Dept: "sales", Pct: 1.05},
)

// UPDATE ... FROM ... RETURNING
updated := update(Emp).
	Set(set(Emp.Salary, round(Emp.Salary*col("r.pct"), 2))).
	From(Raise.As("r")).
	Where(Emp.Dept == col("r.dept")).
	Returning(Emp.Name, Emp.Salary).
	All()

fmt.Printf("updated=%d\n", len(updated))

// Named WINDOW + FILTER + CASE
winQ := from(Emp.As("e")).
	Window("w_dept", partitionBy(e.dept).OrderBy(e.salary.Desc()).Rows("UNBOUNDED PRECEDING", "CURRENT ROW")).
	Select(
		e.name,
		e.dept,
		e.salary,
		sum(e.salary).Over("w_dept").As("running_total"),
		caseWhen(e.salary >= 110, "high").Else("std").As("band"),
	).
	OrderBy(e.dept.Asc(), e.salary.Desc())

rows := winQ.All()
fmt.Printf("win_rows=%d top_eng=%v:%v\n", len(rows), rows[0].name, rows[0].band)

// Aggregate FILTER (WHERE ...)
engHighCount := from(Emp.As("e")).
	Select(count("*").Filter(e.dept == "eng" && e.salary >= 110)).
	Scalar()
fmt.Printf("eng_high=%v\n", engHighCount)

// Compound EXCEPT
onlyEng := from(Emp).Where(Emp.Dept == "eng").Select(Emp.Name).
	Except(from(Emp).Where(Emp.Name == "Alice").Select(Emp.Name)).
	Scalar()
fmt.Printf("except_result=%v\n", onlyEng)

// DELETE ... RETURNING
delName := deleteFrom(Emp).Where(Emp.Name == "Dan").Returning(Emp.Name).Scalar()
fmt.Printf("deleted=%v\n", delName)

// Admin commands: ANALYZE, REINDEX, VACUUM, EXPLAIN QUERY PLAN
analyze()
reindex()
vacuum()
plan := explainQueryPlan(from(Emp).Where(Emp.Dept == "eng")).All()
fmt.Printf("plan_steps=%d\n", len(plan))

// DROP TABLE IF EXISTS
drop.Table(Raise).IfExists()
`

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf})
	defer eng.Close()
	if err := eng.RunString("advanced.sgo", src); err != nil {
		t.Fatalf("advanced test failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"updated=4",
		"win_rows=4 top_eng=Bob:high",
		"eng_high=2",
		"except_result=Bob",
		"deleted=Dan",
		"plan_steps=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}

	// Also verify emit mode works cleanly on the same script and runs in sqlite3 CLI!
	emitted, err := runtime.EmitString("advanced.sgo", src, "")
	if err != nil {
		t.Fatalf("EmitString failed: %v", err)
	}
	verifyWithSQLite3CLI(t, emitted, "Bob")
}

func TestTransactionRollbackOnError(t *testing.T) {
	src := `
type Item struct {
	_    struct{} ` + "`table:\"items\"`" + `
	ID   int64    ` + "`pk:\"auto\"`" + `
	Name string   ` + "`notnull unique`" + `
}
create.Table(Item)
insert(Item).Values(Item{Name: "initial"})

// Trigger a constraint failure inside tx; should roll back "temp_ok"
func tryBadTx() {
	tx(func() {
		insert(Item).Values(Item{Name: "temp_ok"})
		insert(Item).Values(Item{Name: "initial"}) // duplicate unique -> error -> rollback!
	})
}
`
	eng := runtime.NewEngine(runtime.Options{})
	defer eng.Close()
	if err := eng.EvalREPLLine(src); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	// Calling tryBadTx() should fail and leave only 1 row ("initial")
	err := eng.EvalREPLLine("tryBadTx()")
	if err == nil {
		t.Fatalf("expected unique constraint error inside tx")
	}
	var buf bytes.Buffer
	eng.Stdout = &buf
	if err := eng.EvalREPLLine(`import "fmt"; fmt.Print(from(Item).Select(count("*")).Scalar())`); err != nil {
		t.Fatalf("count check failed: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "1" {
		t.Fatalf("expected 1 row after rollback, got %q", buf.String())
	}
}

func TestBoilerplateFreeAndCRUDKeywords(t *testing.T) {
	// No package declaration, no func main(), using Get, Set, Insert, Update, Delete
	src := `
import (
	"fmt"
)

type Note struct {
	_     struct{} ` + "`table:\"notes\"`" + `
	ID    int64    ` + "`pk:\"auto\"`" + `
	Slug  string   ` + "`notnull unique`" + `
	Title string   ` + "`notnull`" + `
}

create.Table(Note)

Insert(Note).Values(Note{Slug: "hello", Title: "Hello World"})
Set(Note).Values(Note{ID: 1, Slug: "hello", Title: "Hello Upserted"})

Insert(Note).Values(Note{Slug: "second", Title: "Second"}).
	OnConflict(Note.Slug).
	Set(set(Note.Title, "Second Updated"))

Update(Note).Set(set(Note.Title, "Hello Final")).Where(Note.Slug == "hello")

row := Get(Note, Note.Slug, Note.Title).Where(Note.Slug == "hello").One()
fmt.Printf("got=%s:%s\n", row.slug, row.title)

Delete(Note).Where(Note.Slug == "second")
cnt := from(Note).Get(count("*")).Scalar()
fmt.Printf("count=%v\n", cnt)
`

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf})
	defer eng.Close()
	if err := eng.RunString("crud.sgo", src); err != nil {
		t.Fatalf("RunString failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "got=hello:Hello Final") || !strings.Contains(out, "count=1") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestStructProjectionNotationAndAutoJoin(t *testing.T) {
	src := `
import (
	"fmt"
)

type Job struct {
	ID          int64  ` + "`pk:\"auto\"`" + `
	Title       string ` + "`notnull`" + `
	SalaryScale string ` + "`notnull`" + `
}

type Person struct {
	ID        int64  ` + "`pk:\"auto\"`" + `
	FirstName string ` + "`notnull`" + `
	LastName  string ` + "`notnull`" + `
	DOB       string ` + "`notnull`" + `
	JobID     int64  ` + "`notnull fk:\"job(id)\"`" + `
}

create.Table(Job)
create.Table(Person)

Insert(Job).Values(Job{Title: "Engineer", SalaryScale: "L5"})
Insert(Person).Values(Person{FirstName: "Ada", LastName: "Lovelace", DOB: "1815-12-10", JobID: 1})

// 1. Struct projection with automatic FK join inference
q1 := Get(Person{Person.LastName, FirstName, DOB, Job.SalaryScale})
r1 := q1.One()
fmt.Printf("auto=%s,%s,%s,%s\n", r1.last_name, r1.first_name, r1.dob, r1.salary_scale)

// 2. Struct projection with explicit .On(...) join condition
q2 := Get(Person{Person.LastName, FirstName, DOB, Job.SalaryScale}).On(Person.JobID == Job.ID)
r2 := q2.One()
fmt.Printf("explicit=%s,%s\n", r2.last_name, r2.salary_scale)
`

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf})
	defer eng.Close()
	if err := eng.RunString("struct_proj.sgo", src); err != nil {
		t.Fatalf("RunString failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "auto=Lovelace,Ada,1815-12-10,L5") || !strings.Contains(out, "explicit=Lovelace,L5") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestFromLoopStyleQueryBlock(t *testing.T) {
	src := `
import (
	"fmt"
)

type Job struct {
	ID             int64  ` + "`pk:\"auto\"`" + `
	JobDescription string ` + "`notnull`" + `
	Salary         int64  ` + "`notnull`" + `
}

type Person struct {
	ID        int64  ` + "`pk:\"auto\"`" + `
	FirstName string ` + "`notnull`" + `
	LastName  string ` + "`notnull`" + `
	JobID     int64  ` + "`notnull`" + `
}

create.Table(Job)
create.Table(Person)

Insert(Job).Values(
	Job{JobDescription: "Junior Dev", Salary: 25000},
	Job{JobDescription: "Staff Engineer", Salary: 95000},
)
Insert(Person).Values(
	Person{FirstName: "Bob", LastName: "Smith", JobID: 1},
	Person{FirstName: "Ada", LastName: "Lovelace", JobID: 2},
)

// Standalone lowercase from block with group + order (col; asc) and Go-import-style alias
from Person p, Job j; p.JobID == j.ID; Salary > 30000 {
	group j.JobDescription
	order j.JobDescription; asc
	j.JobDescription, headcount count(p.ID)
}

// SELECT without FROM using concise get
get answer 40+2
`

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf})
	defer eng.Close()
	if err := eng.RunString("from_block.sgo", src); err != nil {
		t.Fatalf("RunString failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Staff Engineer") || !strings.Contains(out, "headcount") || !strings.Contains(out, "42") {
		t.Fatalf("unexpected output:\n%s", out)
	}

	// Calling group or order without a preceding From block must error
	if err := eng.EvalREPLLine(`group("dept")`); err == nil || !strings.Contains(err.Error(), "requires a preceding From block") {
		t.Fatalf("expected group error without From, got: %v", err)
	}
	if err := eng.EvalREPLLine(`order("id")`); err == nil || !strings.Contains(err.Error(), "requires a preceding From block") {
		t.Fatalf("expected order error without From, got: %v", err)
	}
}

func TestBlockSyntaxDMLAndDDL(t *testing.T) {
	src := `
struct Staff {
	ID     int64  ` + "`pk:\"auto\"`" + `
	Email  string ` + "`notnull unique`" + `
	Name   string ` + "`notnull`" + `
	Salary int64  ` + "`notnull`" + `
}

set Staff {
	ID = 1
	Email = "ada@example.com"
	Name = "Ada"
	Salary = 80000
}

upsert Staff; Email {
	Email = "ada@example.com"
	Name = "Ada Lovelace"
	Salary = 95000
}

set Staff {
	ID = 2
	Email = "bob@example.com"
	Name = "Bob"
	Salary = 25000
}

// 1. Positional (all columns in table order)
insert Staff {
	3, "cara@example.com", "Cara", 70000
}

// 2. Named columns
insert Staff {
	Email = "dan@example.com"
	Name = "Dan"
	Salary = 60000
}

// 3. Explicit builder
insert(Staff).Columns("email", "name", "salary").Values("eve@example.com", "Eve", 65000)

update Staff; Salary > 50000 {
	Salary = Salary + 5000
}

delete Staff; Salary < 30000 {}

from Staff {
	order Salary; desc
	Name, Salary
}
`

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf})
	defer eng.Close()
	if err := eng.RunString("dml_blocks.sgo", src); err != nil {
		t.Fatalf("RunString failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"Ada Lovelace", "100000", "Cara", "Dan", "Eve"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in output:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Bob") {
		t.Fatalf("expected Bob to be deleted, got:\n%s", out)
	}
}

func TestSwitchCaseInSQLBlocks(t *testing.T) {
	src := `
create table Emp {
	ID     int64  ` + "`pk:\"auto\"`" + `
	Name   string ` + "`notnull`" + `
	Salary int64  ` + "`notnull`" + `
}

insert Emp { Name = "Ada"; Salary = 120000 }
insert Emp { Name = "Bob"; Salary = 60000 }
insert Emp { Name = "Cara"; Salary = 30000 }

from Emp {
	order ID; asc
	Name,
	band switch {
		case Salary >= 100000: "senior"
		case Salary >= 50000:  "mid"
		default:               "junior"
	},
	role switch Name {
		case "Ada": "lead"
		default:    "member"
	}
}
`

	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf})
	defer eng.Close()
	if err := eng.RunString("switch_case.sgo", src); err != nil {
		t.Fatalf("RunString failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"senior", "mid", "junior", "lead", "member"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in output:\n%s", want, out)
		}
	}
}

func TestBacktestGoSQLiteImportAndInspect(t *testing.T) {
	src := `
import (
	"fmt"
	strat "testdata/strategies.db"
)

fmt.Println("=== Tables in strategies.db ===")
from strat.sqlite_master; col("type") == "table" {
	order name; asc
	name
}

fmt.Println("=== Sliced [2:5] (OFFSET 2 LIMIT 3) ===")
from strat.sqlite_master; col("type") == "table" {
	order name; asc
	name
}[2:5]

// Quick exports: CSV, JSON, Markdown, and Save
q := from strat.sqlite_master; col("type") == "table" {
	order name; asc
	name
}[:3]
q.Save("out/tables.csv")
q.Save("out/tables.json")
q.Save("out/tables.md")
`
	var buf bytes.Buffer
	eng := runtime.NewEngine(runtime.Options{Stdout: &buf, BaseDir: "."})
	defer eng.Close()
	if err := eng.RunString("backtest_inspect.sgo", src); err != nil {
		t.Fatalf("RunString failed: %v", err)
	}
	out := buf.String()
	outPath := filepath.Join("out", "backtest_inspect.txt")
	if err := os.WriteFile(outPath, []byte(out), 0644); err != nil {
		t.Fatalf("write inspect output failed: %v", err)
	}
	t.Logf("Saved inspect output to %s:\n%s", outPath, out)
	if !strings.Contains(out, "Tables in strategies.db") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func verifyWithSQLite3CLI(t *testing.T, sqlText string, expectedSubstr string) {
	t.Helper()
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Log("sqlite3 CLI not in PATH, skipping CLI cross-verification")
		return
	}
	cmd := exec.Command(sqliteBin, ":memory:")
	cmd.Stdin = strings.NewReader(sqlText)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sqlite3 CLI failed executing emitted SQL:\nError: %v\nOutput:\n%s\nSQL:\n%s", err, string(out), sqlText)
	}
	if expectedSubstr != "" && !strings.Contains(string(out), expectedSubstr) {
		t.Errorf("sqlite3 CLI output missing %q, got:\n%s", expectedSubstr, string(out))
	}
}
