# Challenge #80: Property Graph Store & Recursive Pattern Query Engine (`prop-graph`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#80` / `prop-graph` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`, Stage 8 Capstone → **`Progress = 80`**) |
| **Host Primitive Tier** | `L1+L3` (inherits `#71 bptreex` paged persistence, `fsync`/`flock`) |
| **Harness Mode** | `fs-sandbox` (`cli-stdio`) |
| **Primary Breakthrough** | Persistent directed **Property Graph Database** (`pgraphx`) combining disk-backed adjacency lists & label/property indexes (`#71 bptreex`) with **cycle-pruned variable-length Cypher-subset pattern matching** (`-[:EDGE*1..k]->` avoiding exponential cyclic blowup), **weighted Dijkstra shortest path** (`#26` MinHeap), and **50,000-hop iterative Tarjan SCC** (`#38 graphx`) |
| **Design Pressures** | `DP-01` (Dense cyclic subgraphs under `*1..8` variable-length queries explode exponentially without `(node_id, depth)` / visited-state pruning; label/property index avoids full 100k-node scan), `DP-03` (50,000-hop linear chain across persistent adjacency lists MUST run iteratively with zero recursion stack overflow), `DP-12` (100,000 nodes / 400,000 edges stored compactly with dense integer IDs within bounded RSS), `DP-13` (Persistent cyclic graph CRUD, property mutation, and path/SCC consistency across close/reopen) |
| **Contributes Stdlib** | `pgraphx` — Persistent property graph store, label/property index, Cypher-subset pattern matcher, and weighted shortest-path engine |
| **Reuses Stdlib** | `#08` (`csvx`), `#11` (`jsonx`), `#26` (`bitpackx`), `#34` (`jpathx`), `#38` (`graphx`), `#71` (`bptreex`) |

---

## 1. Objective & Real-World Utility

Build `prop-graph`, the **Stage 8 Capstone (`Progress = 80`)**: a disk-persisted directed property graph engine (`pgraphx`) over `#71 bptreex` and `#38 graphx`. Nodes carry multiple labels and typed JSON properties; directed edges carry a relationship type and properties (such as numeric weights). Users bulk-import large graphs, mutate nodes/edges incrementally, run Cypher-subset variable-length pattern queries (`MATCH (a:User {role:"eng"})-[:FOLLOWS*1..5]->(b:User)`), compute weighted shortest paths (`Dijkstra`), and run iterative Strongly Connected Component (`SCC`) analysis.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3`)**: Regular file I/O and `fsync`/`flock` inherited via `#71 bptreex`.
- **Honor-System Guideline**: Implement the persistent node/edge/property storage, label/property indexes, cycle-pruned variable-length pattern matcher, and weighted Dijkstra shortest path yourself in `pgraphx` (reusing `#38 graphx` for SCC); do not call Neo4j, SQLite, or external graph databases.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
prop-graph <subcommand> --db <DB_DIR> [FLAGS]
```
Unknown subcommand or invalid flags -> `stderr`, exit `2`.

### Subcommands
1. **`prop-graph import --db <DB_DIR> --nodes <NODES_FILE> --edges <EDGES_FILE> [--format json|csv]`**:
   - JSON format:
     - Nodes: `[{"id": "u1", "labels": ["User"], "props": {"role": "eng", "age": 30}}, ...]`
     - Edges: `[{"from": "u1", "to": "u2", "type": "FOLLOWS", "props": {"weight": 2.5}}, ...]`
   - CSV format (`#08 csvx`): header `id,labels,props_json` and `from,to,type,props_json`.
   - Builds persistent `#71 bptreex` tables (`nodes`, `out_adj`, `in_adj`, `label_idx`, `prop_idx`), prints JSON `{"nodes": <N>, "edges": <E>}`, exit `0`.
2. **`prop-graph crud --db <DB_DIR>`**:
   - Reads JSONL mutations from `stdin` (`add_node`, `update_node`, `delete_node`, `add_edge`, `delete_edge`, `get_node`) and persists updates to disk (`delete_node` cleanly removes incident edges and index entries!), emits JSON results per line.
3. **`prop-graph query --db <DB_DIR> --q <CYPHER_QUERY>`**:
   - Supports canonical Cypher subset:
     ```text
     MATCH (a[:Label] [{k: v, ...}])-[:TYPE[*min..max]]->(b[:Label] [{k: v, ...}]) [WHERE <expr>] RETURN a.id, b.id [ORDER BY ...] [LIMIT k]
     ```
     - Fixed single hop `-[:TYPE]->` (`min=1, max=1`), variable length `-[:TYPE*min..max]->` (or `*..max` -> `1..max`, `*min` -> `min..min`), untyped `-[*1..3]->` matches all edge types.
     - Optional `WHERE` filter expressions parsed via `#34 jpathx` style predicates (`a.age >= 25 AND b.active == true`).
     - **Output Canonical JSON (`stdout`, exit `0`)**:
       `{"matches": [{"a": "<id>", "b": "<id>"}, ...], "count": <int>}` sorted deterministically by `(a ASC, b ASC)` (deduplicated `(a, b)` reachability pairs unless `RETURN` specifies otherwise).
4. **`prop-graph shortest-path --db <DB_DIR> --from <ID> --to <ID> [--weight-prop weight] [--edge-type <TYPE>]`**:
   - Runs `#26 bitpackx` MinHeap Dijkstra over persistent outgoing adjacency lists (`edge.props[weight_prop]`, default `1.0`; negative weight -> diagnostic to `stderr`, exit `1`).
   - Output Canonical JSON (`stdout`, exit `0`):
     `{"found": true, "distance": <f64>, "path": ["u1", "u5", "u9"]}` (tie-broken lexicographically on node ID if equal total weight; `{"found": false, "distance": null, "path": []}` if unreachable; unknown `--from`/`--to` -> exit `1`).
5. **`prop-graph scc --db <DB_DIR> [--edge-type <TYPE>]`**:
   - Loads edges iteratively into `#38 graphx` and emits canonical sorted SCC JSON:
     `{"scc_count": <int>, "largest_scc": <int>, "cyclic_count": <int>}` (or full `"sccs"` when `--verbose`).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Cycle-Pruned Iterative Variable-Length Pattern Reachability:
//   Avoids exponential O(d^k) path blowup on dense cyclic graphs while preserving exact hop bounds!
FUNCTION match_var_hop_pairs(db, start_candidates, edge_type, min_hop, max_hop, end_filter) -> Set<(NodeID, NodeID)>:
    results = []
    FOR s IN start_candidates:
        // BFS / layered frontier over `(node_id, depth)`:
        // Note: A node may be reachable at multiple depths in [min_hop..max_hop] ONLY if we track
        // `best_or_seen_depths`, or even simpler: for each start `s`, each `(node, depth)` state
        // needs to be visited AT MOST ONCE! At most V * max_hop states total!
        visited_at_depth = BitSet_or_Map<(NodeID, int)>()
        frontier = [(s, 0)]
        matched_ends = Set<NodeID>()

        WHILE len(frontier) > 0:
            next_frontier = []
            FOR (u, d) IN frontier:
                IF d == max_hop: CONTINUE
                FOR edge IN db.out_edges(u, edge_type):
                    v = edge.to; nd = d + 1
                    IF (v, nd) NOT IN visited_at_depth:
                        visited_at_depth.add((v, nd))
                        IF nd >= min_hop AND end_filter(v):
                            matched_ends.add(v)
                        IF nd < max_hop:
                            push_back(next_frontier, (v, nd))
            frontier = next_frontier

        FOR e IN sort_asc(matched_ends):
            push_back(results, (s, e))
    RETURN results
// Complexity per candidate start: O((V_sub + E_sub) * max_hop) -- immune to cyclic exponential blowup!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `import_crud_and_cypher_match` | Import 30-node social/org graph, run fixed-hop and `*1..3` Cypher queries, mutate via `crud`, close and reopen `--db`, verify persistence | `CanonicalJSON` |
| `conformance` | `dense_cycle_var_hop_pruning` | Construct dense 30-node strongly connected clique/cycle graph and execute `MATCH (a:Hub)-[:LINK*1..8]->(b:Target) RETURN a.id, b.id` -> completes instantaneously with exact `(a, b)` pair set (zero exponential blowup!) | `CanonicalJSON` |
| `conformance` | `weighted_dijkstra_and_50k_chain_scc` | Weighted multi-path graph verifies exact shortest path & distance (`1e-6` tol) + unreachable node handling; **50,000-node deep linear chain** verifies iterative `#38` SCC + 50,000-hop reachability with zero stack overflow | `CustomFunc` |
| `adversarial` | `negative_weight_bad_cypher_and_missing_node` | Negative edge weight in Dijkstra -> exit `1`; malformed Cypher syntax -> exit `1`; unknown subcommand / missing `--db` -> exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_100k_nodes_400k_edges_persist` | Import `N = 10,000` nodes / `40,000` edges vs `10N = 100,000` nodes / `400,000` edges (with 50,000-hop chain, dense cyclic clusters, positive weights, multi-label properties), reopen `--db`, run 20 Cypher `*1..5` queries + 20 Dijkstra shortest paths + iterative SCC | **100% exact** query/path/SCC results, 0 stack overflow, `PeakRSS <= M_base + 96 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-01`, `DP-03`, `DP-12`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`pgraphx`)

Export from `pgraphx` for `#81–#100`:
- `GraphDB`, `Node`, `Edge`, `Query`, `ShortestPath`, `SCC`
- Persistent indexed graph engine — reusable in `#100 plforge` dependency/lineage & knowledge-graph workloads.
