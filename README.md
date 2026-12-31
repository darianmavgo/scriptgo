# ScriptGo

**ScriptGo** is a Go-syntax scripting language that exposes the full power of **SQLite SQL** through idiomatic Go syntax, with **unified `import (...)` blocks that load both code and data**.

Every `.sgo` file can run in **two modes**:

1. **Hybrid Runtime (`scriptgo run`)** — Executes imperative Go-like scripts (variables, structs, functions, closures, loops, conditionals, `defer`, standard library) backed by an in-process SQLite engine (`modernc.org/sqlite`), with automatic registration of top-level ScriptGo functions as callable SQLite scalar UDFs.
2. **Pure SQLite SQL Transpiler (`scriptgo emit`)** — Compiles ScriptGo files directly into clean, standalone, standard SQLite SQL (`.sql`) executable by `sqlite3` or any SQLite client—complete with resolved imports for CSV, TSV, JSON, JSONL, SQLite databases, and SQL scripts.

---

## Table of Contents

- [Why ScriptGo?](#why-scriptgo)
- [Quick Start](#quick-start)
- [SQL to ScriptGo Translation Table](#sql-to-scriptgo-translation-table)
- [CLI Reference](#cli-reference)
- [Unified `import (...)` Blocks (Data & Code)](#unified-import--blocks-data--code)
- [Go Syntax & Execution Model](#go-syntax--execution-model)
- [Schemas & DDL (`type`, `create`, `alter`, `drop`)](#schemas--ddl-type-create-alter-drop)
- [Queries & Expressions (DQL)](#queries--expressions-dql)
- [Data Manipulation (DML)](#data-manipulation-dml)
- [Transactions, Savepoints & SQLite Administration](#transactions-savepoints--sqlite-administration)
- [Hybrid Scripting & Custom SQLite UDFs](#hybrid-scripting--custom-sqlite-udfs)
- [Standard Library & Built-in Functions](#standard-library--built-in-functions)
- [Embedding ScriptGo in Go](#embedding-scriptgo-in-go)
- [Project Structure & Testing](#project-structure--testing)

---

## Why ScriptGo?

- **100% SQLite SQL Coverage**: `STRICT` and `WITHOUT ROWID` tables, generated columns (`STORED` / `VIRTUAL`), partial and expression indexes, FTS5 / virtual tables, views, triggers (`BEFORE` / `AFTER` / `INSTEAD OF`, `UPDATE OF`, `WHEN`, `NEW` / `OLD`, `RAISE`), `ON CONFLICT` UPSERTs, `UPDATE ... FROM`, `RETURNING`, `WITH RECURSIVE` CTEs, `MATERIALIZED` hints, `WINDOW` functions, named `WINDOW` clauses, aggregate `FILTER`, `CASE`, compound queries (`UNION`, `INTERSECT`, `EXCEPT`), JSON operators (`->`, `->>`, `json_each`), `PRAGMA`, `ATTACH`/`DETACH`, `VACUUM [INTO]`, `ANALYZE`, `REINDEX`, `EXPLAIN [QUERY PLAN]`, and savepoints.
- **Genuine Go Syntax**: Parsed with Go's own `go/scanner` and `go/parser`. Structs, struct tags, `:=`, `import (...)`, closures, `for`/`range`, `switch`, and `defer` all follow Go rules—even Go editor syntax highlighting works out of the box.
- **Data + Code in One `import (...)` Block**: Import `.sgo` helper libraries alongside `.csv`, `.tsv`, `.json`, `.jsonl`, `.sqlite`/`.db`, and `.sql` files in the same Go `import (...)` block.
- **Write Once, Run or Transpile**: Prototype interactively in `run` or `repl` mode, or emit portable `.sql` migrations and analytics pipelines with `emit`.

---

## Quick Start

### Prerequisites

- **Go 1.22+** (built and tested on Go 1.27; zero CGO required—uses pure-Go `modernc.org/sqlite`)
- Optional: `sqlite3` CLI if you want to pipe emitted SQL directly into SQLite

### Build & Run

```powershell
# Build the CLI binary
go build -o scriptgo.exe ./cmd/scriptgo

# Run examples in hybrid Go + SQLite mode
.\scriptgo.exe run examples/01_imports_and_queries.sgo
.\scriptgo.exe run examples/02_full_sqlite_features.sgo
.\scriptgo.exe run examples/03_hybrid_scripting.sgo

# Transpile a ScriptGo file directly to standard SQLite SQL
.\scriptgo.exe emit examples/01_imports_and_queries.sgo
.\scriptgo.exe emit -o schema.sql examples/02_full_sqlite_features.sgo

# Pipe emitted SQL straight into sqlite3
.\scriptgo.exe emit examples/02_full_sqlite_features.sgo | sqlite3 :memory:
```

### A Taste of ScriptGo

```go
package main

import (
    "fmt"
    "lib/helpers.sgo"       // Code module (.sgo)
    users "data/users.csv"  // Data file -> queryable SQLite table "users"
    events "data/events.json" // Data file -> queryable SQLite table "events"
)

func main() {
    q := from(users.As("u")).
        Join(events.As("e"), e.user_id == u.id).
        Where(u.age >= 21 && e.amount > 100).
        GroupBy(u.id, u.name, u.city).
        OrderBy(sum(e.amount).Desc()).
        Select(
            u.name,
            u.city,
            count(e.id).As("orders"),
            round(sum(e.amount), 2).As("spent"),
            rank().Over(partitionBy(u.city).OrderBy(sum(e.amount).Desc())).As("city_rank"),
        )

    fmt.PrintTable(q)
}
```

---

## SQL to ScriptGo Translation Table

| Operation | Traditional SQLite SQL | ScriptGo (Go-Style Block / Builder) |
| :--- | :--- | :--- |
| **Select + Join + Where + Group + Order + Alias** | `SELECT j.job_description, count(p.id) AS headcount FROM person p INNER JOIN job j ON p.job_id = j.id WHERE salary > 30000 GROUP BY j.job_description ORDER BY j.job_description ASC;` | `from Person p, Job j; p.JobID == j.ID; Salary > 30000 {`<br>`    group j.JobDescription`<br>`    order j.JobDescription; asc`<br>`    j.JobDescription, headcount count(p.ID)`<br>`}` |
| **Select without `FROM`** | `SELECT 1 + 1, sqlite_version();` | `selectExpr(1+1, sqlite_version())` |
| **Create Table** | `CREATE TABLE IF NOT EXISTS staff (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL UNIQUE, salary INTEGER NOT NULL);` | `create table Staff {`<br>`    ID int64 \`pk:"auto"\``<br>`    Email string \`notnull unique\``<br>`    Salary int64 \`notnull\``<br>`}` |
| **Insert (Positional — all columns)** | `INSERT INTO staff VALUES (3, 'cara@example.com', 'Cara', 70000);` | `insert Staff { 3, "cara@example.com", "Cara", 70000 }` |
| **Insert (Named columns)** | `INSERT INTO staff (email, name, salary) VALUES ('dan@example.com', 'Dan', 60000);` | `insert Staff { Email = "dan@example.com"; Name = "Dan"; Salary = 60000 }` |
| **Insert (Explicit builder)** | `INSERT INTO staff (email, name, salary) VALUES ('eve@example.com', 'Eve', 65000);` | `insert(Staff).Columns("email", "name", "salary").Values("eve@example.com", "Eve", 65000)` |
| **Upsert (`ON CONFLICT`)** | `INSERT INTO staff (email, name, salary) VALUES ('ada@example.com', 'Ada', 95000) ON CONFLICT (email) DO UPDATE SET name = excluded.name, salary = excluded.salary;` | `upsert Staff; Email { Email = "ada@example.com"; Name = "Ada"; Salary = 95000 }` |
| **Replace (`INSERT OR REPLACE`)** | `INSERT OR REPLACE INTO staff (id, email, name, salary) VALUES (1, 'ada@example.com', 'Ada', 80000);` | `set Staff { ID = 1; Email = "ada@example.com"; Name = "Ada"; Salary = 80000 }` |
| **Update** | `UPDATE staff SET salary = salary + 5000 WHERE salary > 50000;` | `update Staff; Salary > 50000 { Salary = Salary + 5000 }` |
| **Update with `FROM` Join** | `UPDATE emp SET salary = round(emp.salary * r.pct, 2) FROM raises r WHERE emp.dept = r.dept;` | `update(Emp).Set(set(Emp.Salary, round(Emp.Salary*col("r.pct"), 2))).From(Raise.As("r")).Where(Emp.Dept == col("r.dept"))` |
| **Delete** | `DELETE FROM staff WHERE salary < 30000;` | `delete Staff; Salary < 30000 {}` |
| **Delete with `ORDER BY` + `LIMIT`** | `DELETE FROM logs ORDER BY created_at ASC LIMIT 100;` | `deleteFrom(Log).OrderBy(Log.CreatedAt.Asc()).Limit(100)` |

---

## CLI Reference

```text
scriptgo <command> [flags] [args]
```

| Command | Usage | Description |
| :--- | :--- | :--- |
| **`run`** | `scriptgo run [--db path.sqlite] <file.sgo>` | Executes a ScriptGo file in the hybrid Go + SQLite runtime. Defaults to `:memory:` if `--db` is omitted. Passing a `.sgo` path directly (`scriptgo file.sgo`) is shorthand for `run`. |
| **`emit`** (alias: **`sql`**) | `scriptgo emit [-o out.sql] <file.sgo>` | Compiles a ScriptGo file (including all imported data/code/SQL) to pure SQLite SQL on stdout or to `-o out.sql`. |
| **`check`** | `scriptgo check <file.sgo>` | Parses and validates Go/ScriptGo syntax and reports imports, types, functions, and top-level statements. |
| **`repl`** | `scriptgo repl [--db path.sqlite]` | Starts an interactive ScriptGo REPL backed by a live SQLite session. |

### REPL Meta-Commands

Inside `scriptgo repl`:
- Bare `SELECT` queries (`from(users).Limit(5)`) automatically execute and render as formatted ASCII tables.
- `:sql <expr>` — Displays the compiled SQLite SQL for any ScriptGo expression or query without executing it.
- `:quit` or `:exit` — Exits the REPL.
- Multi-line blocks (`type ... struct { ... }`, `func ... { ... }`, `tx(func() { ... })`) are buffered automatically until braces/parentheses are balanced.

---

## Unified `import (...)` Blocks (Data & Code)

ScriptGo extends Go's `import (...)` block so a single declaration can bring in **code modules**, **structured datasets**, **SQLite databases**, **raw SQL scripts**, and **standard library packages**. All relative paths resolve relative to the importing `.sgo` file.

```go
import (
    // Standard library packages
    "fmt"
    "sql"
    "strings"
    "math"
    "json"
    "os"

    // Code modules (.sgo)
    "lib/helpers.sgo"         // bound to package name (or filename stem)
    h "lib/helpers.sgo"       // explicit alias `h`
    . "lib/helpers.sgo"       // dot-import: merges exports into current scope
    _ "lib/setup.sgo"         // blank import: executes side effects only

    // Structured data files -> auto-inferred SQLite tables
    users "data/users.csv"
    metrics "data/metrics.tsv"
    events "data/events.json"
    logs "data/logs.jsonl"    // also supports .ndjson

    // SQLite databases -> ATTACH DATABASE
    archive "data/archive.sqlite" // also supports .sqlite3, .db

    // Raw SQL scripts
    _ "schema/seed.sql"
)
```

### How Each Import Kind Behaves

| File Extension / Path | Default Binding Name | Behavior in `run` Mode | Behavior in `emit` Mode |
| :--- | :--- | :--- | :--- |
| `"fmt"`, `"sql"`, `"strings"`, `"math"`, `"json"`, `"os"` | Package name | Loads built-in standard library module | Loads standard library (for compile-time helpers) |
| `.sgo` (or extensionless) | `package` name (if not `main`) or filename stem | Parses, caches, detects cycles, runs top-level init, exposes exported `type`, `func`, `var`, `const` | Same; any SQL emitted by module init is included in output |
| `.csv`, `.tsv` | Filename stem (sanitized) | Infers `INTEGER`/`REAL`/`TEXT` columns, creates table, bulk-inserts rows (empty cells → `NULL`), binds `*TableVal` | Emits `CREATE TABLE IF NOT EXISTS` + batched `INSERT INTO ... VALUES ...` |
| `.json`, `.jsonl`, `.ndjson` | Filename stem (sanitized) | Loads JSON object, JSON array of objects, or newline-delimited JSON; infers scalar types and preserves nested objects/arrays as canonical JSON `TEXT` (queryable with `->`, `->>`, `json_extract`, `json_each`); binds `*TableVal` | Emits `CREATE TABLE IF NOT EXISTS` + batched `INSERT INTO ... VALUES ...` |
| `.sqlite`, `.sqlite3`, `.db` | Filename stem (sanitized) | Runs `ATTACH DATABASE '<path>' AS "<alias>"` and binds a schema namespace (`archive.orders` → `"archive"."orders"`, `archive.Table("orders")`, `archive.Detach()`) | Emits `ATTACH DATABASE '<path>' AS "<alias>";` and binds the schema namespace |
| `.sql` | (side-effect) | Splits statements safely (respecting quotes, comments, and trigger `BEGIN ... END` blocks) and executes them | Inlines all statements into the emitted `.sql` output |

---

## Go Syntax & Execution Model

### Full Go Files and Boilerplate-Free Scripts

You can write either a traditional Go program with `package main` and `func main()`, **or** a concise top-level script without `func main()` (even `package main` is optional in standalone scripts):

```go
// Top-level script style — no func main() boilerplate needed
import (
    "fmt"
    users "data/users.csv"
)

minAge := 25
fmt.PrintTable(from(users).Where(users.age >= minAge).OrderBy(users.age.Desc()))
```

When a file contains both top-level statements and `func main()`, ScriptGo executes:
1. All `type` schema registrations
2. All `func` registrations (including automatic SQLite UDF registration in `run` mode)
3. All `import (...)` entries in order
4. All top-level statements in source order
5. `main()` (if defined and this is the entry file)

### Supported Go Language Constructs

- **Declarations**: `package`, `import`, `type ... struct`, `var`, `const`, `func`, closures (`func(...) { ... }`)
- **Assignments**: `:=`, `=`, `+=`, `-=`, `*=`, `/=`, `%=`, `++`, `--`, multi-value assignment and multi-return unpacking
- **Control Flow**: `if` (with optional init statement) / `else if` / `else`, C-style `for init; cond; post`, `for cond`, infinite `for`, `for k, v := range ...` (supports slices, maps, strings, `int` counts, `*RowVal`, and **directly ranging over a `Query`!**), `switch` / `case` / `default`, `break`, `continue`, `return`, `defer`
- **Data Structures**: `int64`, `float64`, `string`, `bool`, `nil`, slices (`[]T{...}`), maps (`map[string]any{...}`), struct literals (`User{Name: "Alice"}` or positional `User{1, "Alice"}`), indexing (`x[i]`), slicing (`x[lo:hi]`), and row field access (`row.user_id`, `row.UserID`, `row["user_id"]`).

### Statement Auto-Execution vs. Composable Values

- **Assigned or passed builders** (`q := from(User).Where(...)`) are pure immutable AST values—you can refine, clone, pass them to functions, or nest them as subqueries/CTEs/views without triggering execution.
- **Standalone expression statements** (`create.Table(User)`, `insert(User).Values(...)`, `pragma("foreign_keys", true)`) automatically execute in `run` mode and automatically emit SQL in `emit` mode.
- **Explicit execution methods**:
  - Queries: `.All()`, `.One()`, `.Scalar()`, `.SQL()`, `fmt.PrintTable(q)`, or `for _, row := range q { ... }`
  - DML/DDL/Admin: `.Exec()` (returns `Result` with `.LastInsertID` and `.RowsAffected`), `.All()` / `.One()` / `.Scalar()` (for `RETURNING` or row-returning `PRAGMA`/`EXPLAIN`), and `.SQL()`.

---

## Schemas & DDL (`type`, `create`, `alter`, `drop`)

### Defining Tables with Go Structs

`type Name struct { ... }` registers a table schema bound to `Name`. By default, Go `CamelCase` type and field names map cleanly to `snake_case` SQL identifiers (`OrderItem` → `"order_item"`, `UserID` → `"user_id"`). Both `OrderItem.UserID` and `OrderItem.user_id` resolve to `"order_item"."user_id"`.

#### Go Type → SQLite Column Type Mapping

| Go Type | SQLite Type |
| :--- | :--- |
| `int`, `int8`, `int16`, `int32`, `int64`, `uint*`, `bool` | `INTEGER` |
| `float32`, `float64` | `REAL` |
| `string` | `TEXT` |
| `[]byte` | `BLOB` |
| `any`, `interface{}` | `ANY` (valid in SQLite `STRICT` tables) |
| `*T` (nullable pointer) | Same SQLite type as `T` |

#### Field Struct Tags

| Tag | Example | Emitted SQLite SQL |
| :--- | :--- | :--- |
| `col` | `` `col:"full_name"` `` | Explicit column name `"full_name"` |
| `type` / `sql` | `` `sql:"NUMERIC"` `` | Explicit column type `NUMERIC` |
| `pk` | `` `pk` ``, `` `pk:"auto"` ``, `` `pk:"desc"` `` | `PRIMARY KEY [ASC\|DESC] [AUTOINCREMENT]` |
| `notnull` | `` `notnull` ``, `` `notnull:"replace"` `` | `NOT NULL [ON CONFLICT REPLACE]` |
| `unique` | `` `unique` ``, `` `unique:"ignore"` `` | `UNIQUE [ON CONFLICT IGNORE]` |
| `default` | `` `default:"0"` ``, `` `default:"'active'"` ``, `` `default:"(datetime('now'))"` `` | `DEFAULT ...` |
| `check` | `` `check:"age >= 0"` `` | `CHECK (age >= 0)` |
| `collate` | `` `collate:"nocase"` `` | `COLLATE nocase` |
| `fk` | `` `fk:"users(id) on delete cascade"` `` | `REFERENCES users(id) on delete cascade` |
| `generated` | `` `generated:"qty * unit_price stored"` `` (or `virtual`) | `GENERATED ALWAYS AS (qty * unit_price) STORED\|VIRTUAL` |

#### Table-Level Metadata & Constraints (`_ struct{}`)

Add one or more blank `_ struct{}` fields to configure table name, schema, table options, and multi-column constraints:

| Tag on `_ struct{}` | Example | Emitted SQLite SQL |
| :--- | :--- | :--- |
| `table` | `` `table:"accounts"` `` | Overrides table name to `"accounts"` |
| `schema` | `` `schema:"temp"` `` | Qualifies table with schema |
| `strict` | `` `strict:"true"` `` | Appends `STRICT` |
| `without_rowid` | `` `without_rowid:"true"` `` | Appends `WITHOUT ROWID` |
| `temp` | `` `temp:"true"` `` | Emits `CREATE TEMP TABLE` |
| `pk` | `` `pk:"scope, key"` `` | `PRIMARY KEY ("scope", "key")` |
| `unique` | `` `unique:"org_id, slug"` `` | `UNIQUE ("org_id", "slug")` |
| `check` | `` `check:"start_date <= end_date"` `` | `CHECK (start_date <= end_date)` |
| `fk` | `` `fk:"(org_id, user_id) REFERENCES members(org_id, user_id) ON DELETE CASCADE"` `` | `FOREIGN KEY (...) REFERENCES ...` |

### DDL Builders

```go
// Tables
create.Table(Account).IfNotExists().Strict().WithoutRowID().Temp().Named("custom").Constraint("CHECK (balance >= 0)")
create.TableAs("active_accounts", from(Account).Where(Account.Status == "active")).IfNotExists().Temp()

// Virtual Tables (FTS5, R-Tree, etc.)
create.VirtualTable("docs_fts", "fts5", "title", "body", "tokenize='porter'").IfNotExists()

// Alter Table
alter.Table(Account).RenameTo("user_accounts")
alter.Table(Account).AddColumn("tier", "TEXT", "NOT NULL", "DEFAULT 'free'")
alter.Table(Account).RenameColumn("tier", "plan_tier")
alter.Table(Account).DropColumn("plan_tier")

// Indexes (including unique, partial, and expression indexes)
// Note: SQLite forbids table qualifiers in index expressions; ScriptGo automatically unqualifies Account.Email -> "email"!
create.Index("idx_active_email", Account, lower(Account.Email)).
    Unique().
    IfNotExists().
    Where(Account.Status == "active")

// Views
create.View("account_summary", query).IfNotExists().Temp()
create.View("account_summary", []string{"id", "total"}, query).IfNotExists()

// Triggers
create.Trigger("trg_balance_audit").
    IfNotExists().
    After().UpdateOf(Account.Balance).On(Account). // Before() / After() / InsteadOf(); Insert() / Delete() / Update() / UpdateOf(...)
    ForEachRow().
    When(NEW.balance != OLD.balance).
    Do(
        insert(AuditLog).Values(AuditLog{
            Event:     "balance_change",
            AccountID: NEW.id,
            Delta:     NEW.balance - OLD.balance,
        }),
    )

// Trigger validation with RAISE(ABORT, ...)
create.Trigger("trg_no_negative").
    Before().Insert().On(Account).
    When(NEW.balance < 0).
    Do(selectExpr(raise("ABORT", "balance cannot be negative")))

// Drop Statements
drop.Table(Account).IfExists()
drop.Index("idx_active_email").IfExists()
drop.View("account_summary").IfExists()
drop.Trigger("trg_balance_audit").IfExists()
```

---

## Queries & Expressions (DQL)

### Query Entry Points

- `from(source)` — Starts a `SELECT` from a `*TableVal`, table name string, subquery (`*QueryVal`), attached table (`archive.orders`), or table-valued function (`tvf(...)`).
- `selectExpr(exprs...)` — Starts a `SELECT` without a `FROM` clause (e.g., `selectExpr(1, 0, 1)` for recursive CTE base cases or `selectExpr(sqlite_version())`).
- `values(row1, row2, ...)` — Generates a SQLite `VALUES (...), (...)` query.
- `with(ctes...).Query(q)` / `withRecursive(ctes...).Query(q)` — Attaches Common Table Expressions (also supports `.Insert(...)`, `.Update(...)`, `.Delete(...)`).
- `cte(name, query)` / `cte(name, cols, query)` — Defines a CTE, with optional `.Materialized()` / `.NotMaterialized()`.
- `table("name")` / `table("schema", "name")` — Constructs an ad-hoc table reference with `.As("alias")`, `.IndexedBy("idx")`, `.NotIndexed()`, `.Star()`, `.Col("c")`.
- `tvf("json_each", u.data).As("je")` — Calls any SQLite table-valued function in `FROM` or `JOIN`.

### Query Methods

| Method | SQLite Equivalent |
| :--- | :--- |
| `.Select(exprs...)` / `.AddSelect(exprs...)` | `SELECT ...` (supports `"*"` and `alias.Star()`) |
| `.Distinct()` | `SELECT DISTINCT ...` |
| `.As("alias")` | Wraps query as subquery `(...) AS "alias"` |
| `.Join(src, on)` / `.InnerJoin(src, on)` | `INNER JOIN ... ON ...` |
| `.LeftJoin(src, on)` / `.RightJoin(src, on)` / `.FullJoin(src, on)` | `LEFT` / `RIGHT` / `FULL JOIN ... ON ...` |
| `.CrossJoin(src)` / `.NaturalJoin(src)` / `.NaturalLeftJoin(src)` | `CROSS` / `NATURAL INNER` / `NATURAL LEFT JOIN ...` |
| `.JoinUsing(src, cols...)` / `.LeftJoinUsing(src, cols...)` | `INNER` / `LEFT JOIN ... USING (...)` |
| `.Where(conds...)` | `WHERE ...` (multiple calls AND together) |
| `.GroupBy(exprs...)` | `GROUP BY ...` |
| `.Having(conds...)` | `HAVING ...` |
| `.Window(name, windowSpec)` | `WINDOW "name" AS (...)` |
| `.OrderBy(exprs...)` | `ORDER BY ...` |
| `.Limit(n)` / `.Offset(n)` | `LIMIT ... OFFSET ...` |
| `.Union(q2)` / `.UnionAll(q2)` / `.Intersect(q2)` / `.Except(q2)` | Compound `SELECT` operators |
| `.All(params...)` / `.One(params...)` / `.Scalar(params...)` | Execute and return `[]Row`, `*Row`, or first scalar cell |
| `.SQL()` | Return compiled SQLite SQL string |

### Go-to-SQL Expression Compiler

Inside `Where`, `On`, `Having`, `Select`, `OrderBy`, `When`, `set`, and `expr(...)`, Go expressions compile natively to SQLite SQL:

| Go Syntax | Compiled SQLite SQL |
| :--- | :--- |
| `a && b`, `a \|\| b`, `!a` | `(a AND b)`, `(a OR b)`, `(NOT a)` |
| `a == b`, `a != b`, `<`, `<=`, `>`, `>=` | `(a = b)`, `(a != b)`, `<`, `<=`, `>`, `>=` |
| `a == nil`, `a != nil` | `(a IS NULL)`, `(a IS NOT NULL)` |
| `+`, `-`, `*`, `/`, `%`, `&`, `\|`, `<<`, `>>`, `^x` | `+`, `-`, `*`, `/`, `%`, `&`, `\|`, `<<`, `>>`, `~x` |
| `concat(a, " ", b)` | `(a \|\| ' ' \|\| b)` |
| `minTotal` (local Go variable) | Safely lifted SQL literal (e.g., `100`) |
| `User.Email` / `u.email` | `"user"."email"` / `"u"."email"` |
| `anySQLiteFunc(args...)` | `anySQLiteFunc(...)` (works with all 150+ built-in SQLite functions & UDFs!) |

#### Fluent Expression Methods & Helpers

- **Aliasing & Ordering**: `.As("alias")`, `.Asc()`, `.Desc()`, `.NullsFirst()`, `.NullsLast()`
- **Null & Identity**: `.IsNull()`, `.IsNotNull()`, `.Is(other)`, `.IsNot(other)`
- **Pattern & Range Matching**: `.Like(pat)`, `.NotLike(pat)`, `.LikeEscape(pat, esc)`, `.Glob(pat)`, `.NotGlob(pat)`, `.Regexp(pat)`, `.NotRegexp(pat)`, `.Match(pat)`, `.NotMatch(pat)`, `.Between(lo, hi)`, `.NotBetween(lo, hi)`
- **Membership**: `.In(v1, v2, ...)` / `.NotIn(...)` (accepts variadic literals, a Go slice variable, or a subquery!)
- **Types & Collations**: `.Collate("nocase")`, `.Cast("REAL")`, `cast(x, "INTEGER")`
- **JSON**: `.JsonGet("$.path")` (`->`), `.JsonText("$.path")` (`->>`)
- **Aggregates & Windows**: `.Filter(cond)` (`FILTER (WHERE ...)`), `.Over(windowSpec)`, `.Over("named_win")`, `distinct(expr)`
- **Conditionals & Subqueries**: `caseWhen(cond, then).When(c2, t2).Else(e)`, `caseOf(target).When(v1, r1).Else(e)`, `exists(q)`, `notExists(q)`, `subquery(q)`, `tuple(a, b)`
- **Window Specs**: `window()` / `partitionBy(cols...)` with `.Base("w")`, `.PartitionBy(...)`, `.OrderBy(...)`, `.Rows(start, end)`, `.Range(start, end)`, `.Groups(start, end)`, `.Exclude("NO OTHERS"|"CURRENT ROW"|"GROUP"|"TIES")`
- **Escape Hatches & Parameters**: `col("a")` / `col("t", "a")`, `star()` / `star("t")`, `param()` (`?`), `param("id")` (`:id`), `raw("SQL...")`, `val(goExpr)` (forces eager Go evaluation inside a SQL context), `raise("ABORT", "msg")`, `raiseIgnore()`.

---

## Data Manipulation (DML)

### INSERT, REPLACE & UPSERT (`ON CONFLICT`)

```go
// Struct literals (single, multiple, or slice)
insert(Account).Values(
    Account{Email: "alice@example.com", Name: "Alice", Balance: 500},
    Account{Email: "bob@example.com", Name: "Bob", Balance: 250},
)

// Conflict resolution modifiers
insert(Account).OrIgnore().Values(...)   // also OrReplace(), OrAbort(), OrFail(), OrRollback(), Or("IGNORE")
replaceInto(Account).Values(...)

// Positional values, maps, DEFAULT VALUES, and INSERT ... SELECT
insert(table("docs_fts")).Columns("title", "body").Values("Intro", "Hello SQLite")
insert(Account).DefaultValues()
insert(Archive).From(from(Account).Where(Account.Status == "closed"))

// Full SQLite UPSERT + RETURNING
row := insert(Account).
    Values(Account{Email: "alice@example.com", Name: "Alice Chen", Balance: 100}).
    OnConflict(Account.Email).
    DoUpdate(
        set(Account.Name, excluded.name),
        set(Account.Balance, Account.Balance+excluded.balance),
    ).
    Returning(Account.ID, Account.Balance).
    One()

// Conditional UPSERT or DO NOTHING
insert(Account).Values(...).OnConflict(Account.Email).DoNothing()
insert(Account).Values(...).OnConflict(Account.Email).Where(Account.Status == "active").
    DoUpdateWhere(excluded.balance > Account.Balance, set(Account.Balance, excluded.balance))
```

### UPDATE (`SET`, `FROM`, `RETURNING`)

```go
// Update using set(col, expr), maps, or struct literals
res := update(Account).
    Set(set(Account.Balance, Account.Balance+50), set(Account.Status, "verified")).
    Where(Account.ID == 1).
    Exec()
fmt.Println(res.RowsAffected)

// UPDATE ... FROM ... RETURNING
rows := update(Emp).
    Set(set(Emp.Salary, round(Emp.Salary*col("r.pct"), 2))).
    From(Raise.As("r")).
    Where(Emp.Dept == col("r.dept")).
    Returning(Emp.Name, Emp.Salary).
    All()
```

### DELETE (`WHERE`, `RETURNING`)

```go
deleted := deleteFrom(Account).
    Where(Account.Status == "closed").
    Returning(Account.ID, Account.Email).
    All()
```

CTEs can also precede DML statements via `with(cte(...)).Insert(...)`, `with(...).Update(...)`, and `with(...).Delete(...)`.

---

## Transactions, Savepoints & SQLite Administration

### Scoped Go-Idiomatic Transactions & Savepoints

Scoped `tx` blocks automatically `BEGIN`, run the closure, and `COMMIT`—or `ROLLBACK` automatically if any SQL error or `panic(...)` occurs inside the closure. In `emit` mode, they emit clean `BEGIN ...; ... COMMIT;` blocks.

```go
tx(func() { ... })           // BEGIN TRANSACTION ... COMMIT
txDeferred(func() { ... })   // BEGIN DEFERRED TRANSACTION ... COMMIT
txImmediate(func() { ... })  // BEGIN IMMEDIATE TRANSACTION ... COMMIT
txExclusive(func() { ... })  // BEGIN EXCLUSIVE TRANSACTION ... COMMIT

savepoint("sp1", func() {    // SAVEPOINT "sp1" ... RELEASE SAVEPOINT "sp1"
    // Automatically rolls back to "sp1" on error
})
```

### Explicit Transaction & Admin Statements

```go
begin()                      // or begin("IMMEDIATE")
savepoint("sp1")
rollback("sp1")              // ROLLBACK TO SAVEPOINT "sp1"
release("sp1")               // RELEASE SAVEPOINT "sp1"
commit()                     // or rollback()

pragma("foreign_keys", true)               // PRAGMA foreign_keys = ON
pragma("journal_mode", "WAL")              // PRAGMA journal_mode = WAL
mode := pragma("journal_mode").Scalar()    // read PRAGMA value
cols := pragmaCall("table_info", "accounts").All()

attach("archive.sqlite", "archive")        // ATTACH DATABASE 'archive.sqlite' AS "archive"
detach("archive")                          // DETACH DATABASE "archive"

analyze()                                  // or analyze(Account)
reindex()                                  // or reindex(Account)
vacuum()                                   // or vacuum("main")
vacuumInto("backup.sqlite")                // VACUUM INTO 'backup.sqlite'

explain(q).All()                           // EXPLAIN ...
explainQueryPlan(q).All()                  // EXPLAIN QUERY PLAN ...
rawStmt("PRAGMA optimize")                 // Raw SQL statement escape hatch
```

---

## Hybrid Scripting & Custom SQLite UDFs

In `run` mode, every top-level ScriptGo function (other than `main` and built-in SQLite function names) is **automatically registered as a SQLite scalar UDF**, so you can write business logic in Go syntax and invoke it directly inside SQL queries:

```go
package main

import (
    "fmt"
    "strings"
)

type Product struct {
    _     struct{} `table:"products" strict:"true"`
    ID    int64    `pk:"auto"`
    Name  string   `notnull`
    Price float64  `notnull`
    Tier  string   `notnull`
}

func discountedPrice(price float64, tier string) float64 {
    switch strings.ToLower(tier) {
    case "clearance":
        return price * 0.5
    case "sale":
        return price * 0.8
    default:
        return price
    }
}

func main() {
    create.Table(Product).IfNotExists()
    insert(Product).Values(
        Product{Name: "Keyboard", Price: 150.0, Tier: "sale"},
        Product{Name: "USB-C Hub", Price: 40.0, Tier: "clearance"},
    )

    q := from(Product.As("p")).Select(
        p.name,
        p.price,
        round(discountedPrice(p.price, p.tier), 2).As("final_price"),
    )

    // Iterate directly over query results with Go range
    for _, row := range q {
        fmt.Printf("%s: $%.2f\n", row.name, row.final_price)
    }
}
```

You can also explicitly register closures or aliases with `sql.RegisterFunc("custom_name", fn)`.

---

## Standard Library & Built-in Functions

### Standard Library Packages

| Package | Exports |
| :--- | :--- |
| **`"fmt"`** | `Println`, `Print`, `Printf`, `Sprintf`, `PrintTable(queryOrRows)` |
| **`"sql"`** | `Exec(stmtOrSQL, args...)`, `Query(queryOrSQL, args...)`, `RegisterFunc(name, fn)`, `Emit(stmt)` |
| **`"strings"`** | `ToUpper`, `ToLower`, `TrimSpace`, `Contains`, `HasPrefix`, `HasSuffix`, `Split`, `Join`, `ReplaceAll` |
| **`"math"`** | `Pi`, `E`, `Abs`, `Round`, `Floor`, `Ceil`, `Sqrt`, `Pow` |
| **`"json"`** | `Marshal`, `MarshalIndent`, `Unmarshal` |
| **`"os"`** | `Getenv`, `ReadFile`, `WriteFile` |

### Built-in Go Functions

`len`, `append`, `make`, `delete`, `int`, `int64`, `float64`, `string`, `bool`, `panic`, `println`

---

## Embedding ScriptGo in Go

You can embed the ScriptGo runtime or transpiler directly inside any Go application:

```go
package main

import (
    "fmt"
    "log"

    "scriptgo/pkg/runtime"
)

func main() {
    // Run in hybrid mode
    out, err := runtime.RunFileCapture("examples/01_imports_and_queries.sgo", ":memory:")
    if err != nil {
        log.Fatal(err)
    }
    fmt.Print(out)

    // Or transpile directly to SQLite SQL
    sqlText, err := runtime.EmitFile("examples/02_full_sqlite_features.sgo")
    if err != nil {
        log.Fatal(err)
    }
    fmt.Print(sqlText)
}
```

---

## Project Structure & Testing

```text
ScriptGo/
├── cmd/scriptgo/main.go               # CLI: run, emit/sql, check, repl
├── pkg/
│   ├── parser/parser.go               # Go-syntax parser (go/scanner + go/parser + script mode)
│   ├── sqlgen/
│   │   ├── expr.go                    # SQL expressions, CASE, WindowSpec, quoting/literals
│   │   ├── query.go                   # SELECT, JOIN, CTE, WINDOW, compounds, VALUES
│   │   ├── dml.go                     # INSERT/UPSERT/REPLACE, UPDATE FROM, DELETE, RETURNING
│   │   ├── ddl.go                     # CREATE/ALTER/DROP TABLE, INDEX, VIEW, TRIGGER, VIRTUAL TABLE
│   │   └── admin.go                   # PRAGMA, ATTACH/DETACH, VACUUM, ANALYZE, REINDEX, EXPLAIN, TX
│   ├── importer/importer.go           # Unified data & code importer (.sgo, .csv, .tsv, .json, .jsonl, .sqlite, .sql)
│   └── runtime/
│       ├── engine.go                  # Hybrid engine, SQLite connection, UDF registration, Emit mode
│       ├── eval.go                    # Go AST statement & expression evaluator
│       ├── sql_expr.go                # Go AST expression -> SQLite SQL expression compiler
│       ├── builtins.go                # SQLite & Go built-in functions
│       ├── methods.go                 # Fluent method dispatch for all SQLite builders
│       ├── schema.go                  # Go struct + struct tags -> SQLite table schema compiler
│       ├── stdlib.go                  # fmt, sql, strings, math, json, os packages
│       └── value.go                   # Runtime value types and lexical environments
├── examples/
│   ├── data/                          # Sample CSV and JSON data imports
│   ├── lib/helpers.sgo                # Reusable ScriptGo code module
│   ├── 01_imports_and_queries.sgo     # Unified CSV + JSON + .sgo imports, joins, window rank, JSON ->>
│   ├── 02_full_sqlite_features.sgo    # STRICT, WITHOUT ROWID, generated cols, FTS5, triggers, UPSERT, views, recursive CTEs
│   └── 03_hybrid_scripting.sgo        # Imperative Go loops, RETURNING, custom ScriptGo SQLite UDFs
└── tests/scriptgo_test.go             # End-to-end test suite (cross-verifies emitted SQL with sqlite3 CLI)
```

### Running Tests

```powershell
go test -v ./...
```

The test suite exercises both `run` and `emit` modes across all examples, attached SQLite databases, raw `.sql` imports, transactions/rollbacks, `ALTER TABLE`, `UPDATE ... FROM`, `DELETE ... RETURNING`, named `WINDOW` clauses, aggregate `FILTER`, compound queries, and cross-verifies emitted SQL directly against the `sqlite3` CLI when installed.
