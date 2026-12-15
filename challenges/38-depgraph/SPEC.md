# Challenge #38: Directed Graph Engine, Iterative Tarjan SCC & Critical Path (`depgraph`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#38` / `depgraph` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Dense integer-interned adjacency-list directed graph engine with **strictly iterative explicit-stack Tarjan Strongly Connected Components** (survives 20,000-node chains with zero recursion stack overflow), deterministic lexicographical Kahn topological sort via `#26` `MinHeap`, deterministic BFS shortest-cycle witness, reachability impact analysis, and weighted DAG longest (critical) path DP |
| **Design Pressures** | `DP-03` (20,000-node deep linear chain kills recursive Tarjan DFS!), `DP-01` (Linear $O(V + E)$ SCC / impact / critical-path & $O((V + E) \log V)$ Kahn sort; kills $O(V^2)$ transitive closure & adjacency matrix!), `DP-04` (Deterministic tie-breaking & cycle witness diagnostics) |
| **Contributes Stdlib** | `graphx` — Interned directed graph, iterative Tarjan SCC, lexicographical Kahn topo sort, shortest-cycle witness, reachability & DAG critical path (reused by `#39`, `#43`, `#47`, `#87`, `#90`, `#92`, `#93`!) |
| **Reuses Stdlib** | `#05` (`mapx`), `#06` (`sortx`), `#11` (`jsonx`), `#12` (`clispec`), `#26` (`bitpackx` `MinHeap`) |

---

## 1. Objective & Real-World Utility

Build `depgraph`, a dependency-graph analysis engine (`graphx`) and CLI tool answering every core dependency question in compilers, package managers, build systems, and task DAGs: strongly connected components (`scc`), deterministic topological build ordering (`topo`), minimal cycle explanation (`cycle`), transitive blast-radius impact (`impact`), critical-path scheduling (`critical-path`), and Graphviz export (`dot`). `graphx` is immediately reused by `#39` (static PEG left-recursion detection), `#43` (`minibuild` DAG scheduler), `#47` (package resolver), `#87` (distributed DAG workflow engine), and `#92`/`#93` (compiler CFG & register-allocation graphs).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement integer node interning, adjacency lists, explicit-stack iterative Tarjan SCC, MinHeap-driven Kahn topological sort, BFS shortest-cycle search, reachability traversal, and weighted DAG critical-path DP yourself in `graphx`; do not call external graph libraries (Graphviz, NetworkX, `gonum/graph`, `petgraph`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
depgraph <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read UTF-8 JSON graph input from `stdin`. Unknown subcommand or invalid flags → diagnostic to `stderr`, exit `2`.

### Input JSON Graph Schema
```json
{
  "nodes": [
    "core",
    {"id": "parser", "weight": 5},
    {"id": "cli", "weight": 2}
  ],
  "edges": [
    {"from": "core", "to": "parser"},
    {"from": "parser", "to": "cli"}
  ]
}
```
- **Edge Direction Semantics**: `{"from": "u", "to": "v"}` means **`u` precedes `v`** (`v` depends on `u`, so `u` comes BEFORE `v` in topological order, and changing `u` impacts downstream `v`!).
- `nodes`: Required JSON array (may be empty `[]`). Each entry is EITHER a non-empty string `"id"` (default integer `weight = 1`) OR an object `{"id": "<non-empty string>", "weight": <non-negative integer>}` (if `"weight"` is omitted, default `1`).
- `edges`: Required JSON array (may be empty `[]`). Each entry is `{"from": "<id>", "to": "<id>"}`.
- **Strict Validation (MUST emit diagnostic to `stderr` and exit `1`)**:
  - Invalid JSON, missing `nodes` or `edges`, empty node `id`, duplicate node `id`, negative or non-integer `weight`, or edge referencing an undeclared `from` or `to` node.
- **Deduplication & Deterministic Order**: Duplicate parallel edges `(u, v)` are deduplicated silently; outgoing adjacency lists are sorted by destination node ID lexicographically (UTF-8 byte order). Self-loops `(u, u)` ARE allowed in input and form a cycle of length 1 (`["u", "u"]`)!

### Subcommands

#### 1. `depgraph scc [FILE]`
- Computes all Strongly Connected Components via **strictly iterative Tarjan's algorithm**.
- **Canonical Ordering**: Sort node IDs inside each SCC lexicographically ASC (UTF-8 byte order); then sort the list of SCCs by their first element (`scc[0]`) lexicographically ASC.
- An SCC is **cyclic** iff `len(scc) > 1` OR (`len(scc) == 1` and its sole node has a self-loop `(u, u)`).
- Emits Canonical JSON (`\n`-terminated) to `stdout`, exit `0`:
  ```json
  {"sccs": [["a", "b"], ["c"]], "cyclic_count": 1, "is_dag": false}
  ```

#### 2. `depgraph topo [FILE]`
- Runs deterministic **lexicographical Kahn's algorithm** using `#26 bitpackx.MinHeap` keyed by node ID (UTF-8 byte order): whenever multiple nodes have in-degree `0`, always pop the lexicographically smallest ID.
- **If DAG** (all `V` nodes emitted): emits Canonical JSON to `stdout`, exit **`0`**:
  ```json
  {"is_dag": true, "order": ["a", "b", "c"]}
  ```
- **If Cyclic**: emits Canonical JSON with the deterministic shortest cycle witness (identical to `cycle` subcommand below!) to `stdout`, diagnostic summary to `stderr`, and exits **`1`**:
  ```json
  {"is_dag": false, "cycle": ["a", "b", "a"]}
  ```

#### 3. `depgraph cycle [FILE]`
- **If DAG**: emits `{"has_cycle": false, "cycle": []}` to `stdout`, exit **`0`**.
- **If Cyclic**: finds the **deterministic canonical shortest cycle witness**:
  1. Take the lexicographically first cyclic SCC `C` (by smallest member ID `u0 = min(C)`).
  2. If `(u0, u0)` is a self-loop, witness is `[u0, u0]`.
  3. Otherwise run BFS from `u0` restricted to edges inside `C` (iterating neighbors in lexicographical ASC order!) to find the shortest directed path returning to `u0`: `[u0, v1, ..., vk, u0]`.
  4. Emits Canonical JSON to `stdout`, exit **`0`**:
     ```json
     {"has_cycle": true, "cycle": ["a", "b", "a"]}
     ```

#### 4. `depgraph impact --node <ID> [FILE]`
- `--node <ID>`: Required node ID (missing flag → exit `2`; unknown `<ID>` not in `nodes` → diagnostic to `stderr`, exit `1`).
- Computes all distinct downstream nodes reachable from `<ID>` via a directed path of length `>= 1`, EXCLUDING `<ID>` itself (even if `<ID>` lies on a cycle, `<ID>` is NOT listed in `impacted`).
- Emits Canonical JSON to `stdout`, exit `0`, with `impacted` sorted lexicographically ASC:
  ```json
  {"node": "core", "impacted": ["cli", "parser"]}
  ```

#### 5. `depgraph critical-path [FILE]`
- Computes the maximum-weight directed path in a DAG (sum of node weights along the path, where every node has `weight >= 0`):
  - If the graph contains a cycle → diagnostic to `stderr`, exit **`1`**.
  - If the graph is empty (`0` nodes) → `{"total_weight": 0, "path": []}`, exit `0`.
  - **Deterministic Tie-Breaking**: Process every node `v` in topological order. Define the candidate paths ending at `v` as the singleton path `[v]` (total weight `weight[v]`) union `{ best_path[u] + [v] | (u -> v) in E }` (total weight `dp[u] + weight[v]`). Choose the candidate with **maximum total weight**, breaking ties by **lexicographically smallest sequence of node IDs** (element-by-element UTF-8 byte order; shorter prefix wins if one is a prefix of another). Across all `v in V`, choose the global maximum `dp[v]`, breaking ties by lexicographically smallest `best_path[v]`.
- Emits Canonical JSON to `stdout`, exit `0`:
  ```json
  {"total_weight": 8, "path": ["core", "parser", "cli"]}
  ```

#### 6. `depgraph dot [FILE]`
- Emits deterministic Graphviz DOT to `stdout`, exit `0`:
  - Header line: `digraph G {\n`
  - All nodes sorted lexicographically ASC by ID: `  "<escaped_id>" [weight=<W>];\n`
  - All edges sorted lexicographically ASC by `(from, to)`: `  "<escaped_from>" -> "<escaped_to>";\n`
  - Footer line: `}\n`
  - String escaping inside `"..."`: escape `\` as `\\` and `"` as `\"`.

### Exit Codes
- `0`: Success (`scc`, `topo` on DAG, `cycle`, `impact`, `critical-path` on DAG, `dot`).
- `1`: Cyclic graph on `topo` or `critical-path`, invalid graph JSON/schema, unknown `--node`, or file I/O error.
- `2`: Invalid CLI subcommand or flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Strictly Iterative Explicit-Stack Tarjan SCC (`graphx` — Survives 20,000+ Deep Chains!)
```text
// Intern every node ID into 0..V-1 in sorted lexicographical order.
// adj[u] holds sorted unique neighbor indices for u.
STRUCT Frame { u: int, edge_idx: int }

FUNCTION tarjan_scc_iterative(V: int, adj: Array<Array<int>>) -> Array<Array<int>>:
    index    = fill(V, -1)
    lowlink  = fill(V, 0)
    on_stack = fill(V, false)
    tarjan_s = []                                          // Tarjan component stack
    call_s   = []                                          // explicit DFS call stack!
    next_idx = 0
    sccs     = []

    FOR start = 0 TO V - 1:
        IF index[start] != -1: CONTINUE
        index[start] = next_idx; lowlink[start] = next_idx; next_idx += 1
        push_back(tarjan_s, start); on_stack[start] = true
        push_back(call_s, Frame{u: start, edge_idx: 0})

        WHILE len(call_s) > 0:
            f = back_mut(call_s)
            u = f.u
            IF f.edge_idx < len(adj[u]):
                w = adj[u][f.edge_idx]
                f.edge_idx += 1
                IF index[w] == -1:
                    // Simulate recursive call strongconnect(w)
                    index[w] = next_idx; lowlink[w] = next_idx; next_idx += 1
                    push_back(tarjan_s, w); on_stack[w] = true
                    push_back(call_s, Frame{u: w, edge_idx: 0})
                ELSE IF on_stack[w]:
                    lowlink[u] = min(lowlink[u], index[w])
            ELSE:
                // Finish u: pop call frame and propagate lowlink to parent
                pop_back(call_s)
                IF len(call_s) > 0:
                    parent = back(call_s).u
                    lowlink[parent] = min(lowlink[parent], lowlink[u])
                IF lowlink[u] == index[u]:
                    comp = []
                    LOOP:
                        w = pop_back(tarjan_s)
                        on_stack[w] = false
                        push_back(comp, w)
                        IF w == u: BREAK
                    sort(comp)                             // ascending integer ID == lex order!
                    push_back(sccs, comp)

    sort_by(sccs, comp => comp[0])
    RETURN sccs
```

### Deterministic Lexicographical Kahn & BFS Shortest-Cycle Witness
```text
FUNCTION kahn_topo_lex(V: int, adj: Array<Array<int>>) -> (is_dag: bool, order: Array<int>):
    indeg = fill(V, 0)
    FOR u = 0 TO V - 1:
        FOR v IN adj[u]: indeg[v] += 1
    heap = bitpackx.MinHeap()                              // compares interned IDs (lex order!)
    FOR u = 0 TO V - 1:
        IF indeg[u] == 0: heap.push(u)
    order = []
    WHILE NOT heap.empty():
        u = heap.pop()
        push_back(order, u)
        FOR v IN adj[u]:
            indeg[v] -= 1
            IF indeg[v] == 0: heap.push(v)
    RETURN (len(order) == V, order)

FUNCTION shortest_cycle_in_scc(scc_nodes: Array<int>, adj: Array<Array<int>>) -> Array<int>:
    u0 = scc_nodes[0]                                      // lex smallest node in lex first cyclic SCC
    in_scc = set(scc_nodes)
    IF u0 IN adj[u0]: RETURN [u0, u0]                      // self-loop
    parent = map(); queue = deque()
    FOR v IN adj[u0]:                                      // adj is sorted lex ASC!
        IF v IN in_scc AND v NOT IN parent:
            parent[v] = u0; queue.push_back(v)
    WHILE NOT queue.empty():
        curr = queue.pop_front()
        FOR nxt IN adj[curr]:
            IF nxt NOT IN in_scc: CONTINUE
            IF nxt == u0:
                // Reconstruct [u0, ..., curr, u0]
                path = [u0]; x = curr
                WHILE x != u0: push_back(path, x); x = parent[x]
                push_back(path, u0); reverse(path)
                RETURN path
            IF nxt NOT IN parent:
                parent[nxt] = curr; queue.push_back(nxt)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `dag_all_subcommands` | Diamond + weighted DAG tested across `scc`, `topo`, `cycle`, `impact`, `critical-path` (verifying tie-breaking & weights), and `dot` | `CanonicalJSON` / `ExactBytes` |
| `conformance` | `multi_scc_and_self_loop` | Graph with multiple disjoint cyclic SCCs, a self-loop `{"from":"z","to":"z"}`, duplicate parallel edges (deduplicated), and disconnected isolated nodes: exact `scc`, `cycle` (shortest witness from lex-first cyclic SCC), `topo` (exit `1` + cycle JSON), `impact` (excludes self even in cycle!) | `CanonicalJSON` / `AllOf` |
| `conformance` | `critical_path_zero_weight_and_ties` | Equal-weight diamond paths testing deterministic lexicographical tie-breaking, zero-weight nodes, empty graph (`0` nodes → `total_weight: 0, path: []`), and cyclic rejection (exit `1`) | `CanonicalJSON` / `ExitAndNonEmptyStderr` |
| `conformance` | `dot_escaping_and_ordering` | Node IDs with quotes/backslashes (`a"b`, `c\d`) emitted in strict sorted order with valid DOT escaping | `ExactBytes` |
| `adversarial` | `schema_and_cli_errors` | Duplicate node ID, negative weight, undeclared edge endpoint, unknown `--node`, malformed JSON → exit `1`; invalid subcommand/flags → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_chain_20k_no_overflow` | `scc`, `topo`, `impact --node n00000`, and `critical-path` on a **20,000-node linear chain** `n00000 -> n00001 -> ... -> n19999` (kills recursive DFS / Tarjan stack overflow!) | Exact verified JSON output SHA-256 (`is_dag: true`, `total_weight: 20000`, `len(impacted) == 19999`), `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-03`, `DP-01` |
| `stress_sparse_graph_scaling` | `scc` + `topo` + `critical-path` on deterministic sparse DAGs with `N=2,000` nodes (`6,000` edges) vs `10N=20,000` nodes (`60,000` edges) | Exact verified output SHA-256, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`graphx`)

Export from `graphx` for `#39–#100`:
- `Graph` (interned node/edge representation)
- `TarjanSCC` (strictly iterative — directly reused by `#39 peg-parse` to reject direct & indirect PEG left recursion!)
- `KahnTopoSort` / `FindShortestCycle` / `ImpactReachable` / `CriticalPath` / `ExportDOT` (reused by `#43`, `#47`, `#87`, `#90`, `#92`, `#93`!)
