# Challenge #75: Relational SQL Engine: Parser, Optimizer, Joins & 3-Valued Logic (`minisql`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#75` / `minisql` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L3` (inherits `#71 bptreex` paged file I/O, `fsync`/`flock`) |
| **Harness Mode** | `fs-sandbox` (`cli-stdio`) |
| **Primary Breakthrough** | Full declarative **Relational SQL Compilation Pipeline** over `#71` B+Tree tables & secondary indexes — recursive/Pratt SQL parser, catalog binder, rule-based logical optimizer (**predicate pushdown, projection pruning, index selection**), Volcano physical iterator engine (**`HashJoin`**, `IndexScan`, `HashAggregate`, `Sort`), and strict **SQL 3-Valued Logic (`TRUE`/`FALSE`/`UNKNOWN`)** |
| **Design Pressures** | `DP-01` (`20,000 x 20,000` equi-join MUST execute via `HashJoin` or `IndexJoin` in $O(N+M)$ rather than 400M-pair nested loops!), `DP-03` (Deeply nested AST expressions, subqueries, and Volcano iterator pipelines without stack overflow), `DP-04` (Rich SQL parse/bind/type diagnostics via `#19 diagx`), `DP-12` (Compact tuple representation across 20k-row joins & aggregates), `DP-15` (Multi-module compiler+storage architecture) |
| **Contributes Stdlib** | `sqlx` — SQL lexer/parser, catalog/binder, logical optimizer (`EXPLAIN`), Volcano physical execution engine, and 3-valued `NULL` evaluator |
| **Reuses Stdlib** | `#05` (`mapx`), `#06` (`sortx`), `#08` (`csvx`), `#11` (`jsonx`), `#19` (`diagx`), `#34` (`jpathx`), `#71` (`bptreex`) |

---

## 1. Objective & Real-World Utility

Build `minisql`, a persistent embedded relational SQL database engine (`sqlx`) backed by `#71 bptreex`. It parses DDL/DML/queries into a typed logical plan, applies relational algebra optimizations (predicate pushdown, index selection, `HashJoin`), and executes queries using pull-based Volcano physical operators while strictly honoring SQL's tricky **3-valued `NULL` truth table** and `LEFT JOIN ... ON` vs `WHERE` semantics.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3`)**: File I/O and durable `fsync`/`flock` inherited through `#71 bptreex`.
- **Honor-System Guideline**: Implement the SQL lexer/parser, semantic binder, logical optimizer, Volcano operators (`HashJoin`, `IndexScan`, `SeqScan`, `HashAggregate`, `Sort`), and 3-valued logic evaluator yourself in `sqlx`; do not link or shell out to SQLite, DuckDB, PostgreSQL, or external SQL engines.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
minisql <subcommand> --db <DB_DIR> [FLAGS]
```
Unknown subcommand or invalid flags -> `stderr`, exit `2`.

### Subcommands
1. **`minisql exec --db <DB_DIR> [--file <SQL_FILE>] [--format json|table|slt]`**:
   - Reads semicolon-separated SQL statements from `--file` or `stdin`.
   - Formats:
     - `json`: JSON array of statement results `[{"columns": [...], "rows": [[...], ...]}, ...]` (empty result for DDL/DML or `{"affected": <int>}`).
     - `slt`: `sqllogictest`-compatible deterministic value lines (`NULL` rendered as `NULL`, strings raw, integers base-10, floats formatted).
     - `table`: human-readable `#08 csvx`/TSV table.
   - Syntax/type/constraint error -> structured `#19 diagx` diagnostic to `stderr`, exit `1` (without corrupting persisted catalog/tables).
2. **`minisql explain --db <DB_DIR> --sql <QUERY>`**:
   - Prints deterministic physical plan tree (including explicit `HashJoin`, `IndexScan`, `SeqScan`, `Filter`, `Project`, `HashAggregate`, `Sort` nodes) to `stdout`, exit `0`.

### Supported SQL Grammar & Semantics
- **Types**: `INTEGER` (`i64`), `REAL` (`f64`), `TEXT` (`utf8`), `BOOLEAN`.
- **DDL**: `CREATE TABLE t (col type [PRIMARY KEY] [NOT NULL], ...)`, `CREATE INDEX idx ON t (col)`, `DROP TABLE [IF EXISTS] t`.
- **DML**: `INSERT INTO t [(cols)] VALUES (...), ...`, `UPDATE t SET col = expr [WHERE ...]`, `DELETE FROM t [WHERE ...]`.
- **Queries**:
  - `SELECT [DISTINCT] select_list FROM table_ref [INNER|LEFT [OUTER] JOIN table_ref ON cond]* [WHERE cond] [GROUP BY cols] [HAVING cond] [ORDER BY expr [ASC|DESC], ...] [LIMIT n [OFFSET m]]`
  - Aggregates: `COUNT(*)`, `COUNT(expr)`, `SUM`, `AVG`, `MIN`, `MAX`.
  - Expressions: arithmetic `+ - * / %`, comparisons `= != <> < <= > >=`, `AND`, `OR`, `NOT`, `IS [NOT] NULL`, `IN (...)`, `BETWEEN`, `LIKE`, `CASE WHEN ... THEN ... ELSE ... END`, `COALESCE(...)`, scalar/`IN`/`EXISTS` subqueries.
- **Strict 3-Valued Logic (`TRUE`, `FALSE`, `UNKNOWN`)**:
  - Any comparison with `NULL` (`NULL = NULL`, `NULL != 5`, `NULL < 10`) evaluates to `UNKNOWN`!
  - `NOT UNKNOWN == UNKNOWN`; `TRUE OR UNKNOWN == TRUE`; `FALSE OR UNKNOWN == UNKNOWN`; `FALSE AND UNKNOWN == FALSE`; `TRUE AND UNKNOWN == UNKNOWN`.
  - `WHERE` and `HAVING` keep a row **if and only if** predicate evaluates to `TRUE` (`UNKNOWN` is filtered out!).
  - `LEFT JOIN A, B ON cond`: evaluates `cond` before emitting unmatched `A` rows padded with `NULL` for `B`; a subsequent `WHERE B.x = 1` filters out those `NULL`-padded rows unless `WHERE B.x IS NULL`!

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Volcano Physical Operators + HashJoin + 3-Valued Logic
ENUM TriBool { TRI_TRUE, TRI_FALSE, TRI_UNKNOWN }

FUNCTION tri_and(a, b):
    IF a == TRI_FALSE OR b == TRI_FALSE: RETURN TRI_FALSE
    IF a == TRI_UNKNOWN OR b == TRI_UNKNOWN: RETURN TRI_UNKNOWN
    RETURN TRI_TRUE

FUNCTION tri_or(a, b):
    IF a == TRI_TRUE OR b == TRI_TRUE: RETURN TRI_TRUE
    IF a == TRI_UNKNOWN OR b == TRI_UNKNOWN: RETURN TRI_UNKNOWN
    RETURN TRI_FALSE

// Equi-Join Physical Execution (O(N + M), never nested loop O(N * M)!):
STRUCT HashJoinOp:
    left, right:  Operator
    left_key_fn:  Row -> Value
    right_key_fn: Row -> Value
    is_left_join: bool
    probe_table:  Map<EncodedNonNullKey, Array<Row>>        // #05 mapx!

FUNCTION hash_join_open(op):
    // Build hash table on inner (right) side; NULL join keys NEVER match in SQL equi-join!
    op.right.open()
    WHILE (r = op.right.next()) != EOF:
        k = op.right_key_fn(r)
        IF k != SQL_NULL:
            append(op.probe_table[encode_key(k)], r)
    op.left.open()

FUNCTION hash_join_next(op) -> Row | EOF:
    // Stream left rows; for each left row emit all probe matches;
    // if is_left_join and 0 matches (including NULL left key!), emit (left_row || NULLs_for_right)!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `ddl_crud_persistence_and_reopen` | `CREATE TABLE`, `CREATE INDEX`, `INSERT`, `UPDATE`, `DELETE`, `SELECT ... ORDER BY`; close process, reopen `--db`, verify all rows & index intact | `CanonicalJSON` |
| `conformance` | `three_valued_null_and_left_join` | Full truth-table verification: `NULL = NULL` (`UNKNOWN`), `WHERE x != 5` excludes `NULL`, `NOT (NULL = 1)` excludes row, `COALESCE`, `COUNT(*)` vs `COUNT(col)` skipping `NULL`, and `LEFT JOIN ... ON` vs `WHERE` semantic divergence | `CanonicalJSON` |
| `conformance` | `sqllogictest_core_300_queries` | Curated 300+ statement `.slt` conformance suite covering multi-table joins, `GROUP BY`/`HAVING`, `DISTINCT`, `IN`/`EXISTS` subqueries, `CASE`, and indexed vs full-scan result equivalence | `ExactTextLines` |
| `adversarial` | `syntax_bind_and_pk_errors` | Unknown column/table, duplicate primary key, `NOT NULL` violation, type mismatch, syntax error -> `#19 diagx` diagnostic to `stderr`, exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_20k_x_20k_hash_join` | `CREATE TABLE` + populate `N = 2,000` vs `10N = 20,000` rows in `A` and `B`, run `explain` + `exec` for `SELECT A.id, SUM(B.val) FROM A INNER JOIN B ON A.k = B.k GROUP BY A.id` | `explain` confirms `HashJoin`/`IndexScan`, exact aggregate output, `PeakRSS <= M_base + 64 MiB`, **`ScalingRatio <= 25.0`** (rejects $O(N^2)$ nested loop!), timeout `45s` | `DP-01`, `DP-03`, `DP-12`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`sqlx`)

Export from `sqlx` for `#76–#100`:
- `Catalog`, `Parser`, `Binder`, `Planner`, `Executor`, `Value`, `Row`
- Directly extended by `#76 mvccx` for ACID MVCC transactions and reused by `#100 plforge`.
