# Challenge #74: Columnar Analytics & Time-Series Engine (`columnar-ts`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#74` / `columnar-ts` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file random seek/read/write) |
| **Harness Mode** | `fs-sandbox` (`cli-stdio`) |
| **Primary Breakthrough** | Column-oriented storage engine combining type-specialized bit-level encodings — **Delta-of-Delta timestamps**, lossless **Facebook Gorilla XOR IEEE-754 float64**, **RLE**, **Dictionary encoding**, and **NULL bitmaps** — with **Row-Group Min/Max Zone-Map pruning** and vectorized `FILTER + GROUP BY + TIME_BUCKET` aggregations |
| **Design Pressures** | `DP-05` (Non-aligned bit-level packing via `#26 bitpackx` and raw IEEE-754 `float64 <-> uint64` reinterpretation preserving `-0.0`, subnormals, `±Inf`, and canonical `NaN` via `#24 cborx`), `DP-06` (500,000 rows processed row-group by row-group without object/map boxing per row; compressed file `<= 25%` of raw CSV), `DP-12` (Compact column slices), `DP-14` (Zone-Map pruning skipping >95% of non-matching row groups + `1e-6` aggregation precision via `#09 numx`) |
| **Contributes Stdlib** | `colx` — Gorilla XOR float64 codec, Delta-of-Delta timestamp codec, RLE/Dictionary encoders, Row-Group Zone-Map file format, and vectorized aggregate engine |
| **Reuses Stdlib** | `#08` (`csvx`), `#09` (`numx`), `#11` (`jsonx`), `#22` (`crcx`), `#24` (`cborx`), `#26` (`bitpackx`) |

---

## 1. Objective & Real-World Utility

Build `columnar-ts`, a Parquet + Gorilla inspired columnar analytics and time-series storage engine (`colx`). Row-oriented JSON/CSV blobs waste both disk space and CPU cache on analytical queries. `columnar-ts` ingests typed telemetry datasets (`timestamp`, `int64`, `float64`, `string`), compresses each column chunk in Row Groups with specialized bit-packed codecs and Zone-Map min/max statistics, and executes analytical `FILTER + GROUP BY + TIME_BUCKET` queries while skipping irrelevant row groups completely.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file random seek/read/write (`L1`).
- **Honor-System Guideline**: Implement the Delta-of-Delta timestamp coder, Facebook Gorilla XOR `float64` bit encoder/decoder, RLE/Dictionary coders, NULL bitmap, Zone-Map row-group file format, and vectorized aggregation pipeline yourself in `colx`; do not call Parquet, DuckDB, ClickHouse, or Arrow libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
columnar-ts <subcommand> [FLAGS]
```
Unknown subcommand or invalid flags -> `stderr`, exit `2`.

### Subcommands
1. **`columnar-ts ingest --input <FILE> --format csv|jsonl --schema <SCHEMA_JSON> --out <COL_FILE> [--row-group-rows 8192]`**:
   - Schema JSON defines ordered columns: `[{"name":"ts","type":"timestamp"},{"name":"host","type":"string"},{"name":"cpu","type":"float64"},{"name":"code","type":"int64"}]`.
   - Encodes missing / `"null"` / empty values using per-column-chunk **NULL bitmap** (and only encodes non-null values in the payload stream!).
   - Per-type encoding inside each Row Group:
     - `timestamp` (`int64` ms): **Delta-of-Delta** (`d_i = (t_i - t_{i-1}) - (t_{i-1} - t_{i-2})`) with Gorilla-style variable bit-prefix buckets (`0` -> 1 bit; `[-63,64]` -> `10` + 7b; `[-255,256]` -> `110` + 9b; `[-2047,2048]` -> `1110` + 12b; else `1111` + 64b).
     - `float64`: **Gorilla XOR** over raw `uint64` IEEE-754 bits (`#24 cborx.Float64bits`): first non-null value raw 64 bits; subsequent `xor = prev ^ curr`: if `xor == 0` emit `0` (1 bit); else emit `1`, and either reuse previous `(leading_zeros, meaningful_bits)` window (`10` + bits) or emit new window (`11` + 5b leading + 6b length + meaningful bits). Guarantees **100% bit-for-bit lossless** round-trip for `-0.0`, subnormals, `±Inf`, and `NaN`!
     - `string`: **Dictionary + RLE/Bitpack** (local per-row-group dictionary + bit-packed or RLE-compressed IDs).
     - `int64`: **RLE** when run-compressible, else **Delta + ZigZag Varint**.
   - Records **Zone-Map** `(min_val, max_val, null_count, row_count)` + `#22 crcx` CRC-32 per column chunk and writes file footer with all Row-Group offsets.
2. **`columnar-ts export --file <COL_FILE> --format jsonl|csv`**:
   - Decodes every Row Group and prints rows in exact insertion order (`stdout`, exit `0`).
3. **`columnar-ts query --file <COL_FILE> --spec <QUERY_JSON>`**:
   - Query JSON:
     ```json
     {
       "where": [{"col": "ts", "op": ">=", "val": 1700010000}, {"col": "ts", "op": "<", "val": 1700011000}],
       "time_bucket": {"col": "ts", "interval": 60000, "alias": "bucket"},
       "group_by": ["host"],
       "aggs": [{"fn": "count", "col": "*", "alias": "cnt"}, {"fn": "sum", "col": "cpu", "alias": "s"}, {"fn": "avg", "col": "cpu", "alias": "a"}, {"fn": "min", "col": "cpu", "alias": "mn"}, {"fn": "max", "col": "cpu", "alias": "mx"}, {"fn": "p95", "col": "cpu", "alias": "p95"}]
     }
     ```
   - Uses **Zone-Map pruning**: if any `where` predicate `[lo, hi]` is disjoint from a Row Group's `[zone.min, zone.max]`, skips reading/decoding ALL column chunks of that Row Group!
   - Emits Canonical JSON (`stdout`, exit `0`):
     `{"row_groups_total": <int>, "row_groups_scanned": <int>, "rows": [...]}` sorted deterministically by `(bucket ASC, group_by... ASC)`.
4. **`columnar-ts stats --file <COL_FILE>`**:
   - Emits JSON with `row_groups`, `total_rows`, `file_bytes`, and per-column byte totals.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Bit-Exact Gorilla XOR IEEE-754 Float64 Encoder (#24 Float64bits + #26 BitWriter)
FUNCTION gorilla_encode_floats(vals: Array<f64>, bw: BitWriter):
    IF len(vals) == 0: RETURN
    prev_bits = float64_to_u64_bits(vals[0])
    bw.write_bits(prev_bits, 64)
    prev_lead = 0xFF; prev_trail = 0

    FOR i = 1 TO len(vals) - 1:
        cur_bits = float64_to_u64_bits(vals[i])
        xor = prev_bits ^ cur_bits
        IF xor == 0:
            bw.write_bit(0)                                // identical 64-bit pattern!
        ELSE:
            bw.write_bit(1)
            lead  = min(31, clz64(xor))                    // 5-bit field holds 0..31!
            trail = ctz64(xor)
            meaningful = 64 - lead - trail
            IF prev_lead != 0xFF AND lead >= prev_lead AND trail >= prev_trail:
                bw.write_bit(0)                            // reuse previous meaningful window!
                win_len = 64 - prev_lead - prev_trail
                bw.write_bits((xor >> prev_trail), win_len)
            ELSE:
                bw.write_bit(1)
                bw.write_bits(lead, 5)
                bw.write_bits(meaningful - 1, 6)           // 1..64 stored as 0..63!
                bw.write_bits((xor >> trail), meaningful)
                prev_lead = lead; prev_trail = trail
        prev_bits = cur_bits

// Zone-Map Row-Group Pruning:
//   For each RowGroup rg:
//     If ANY predicate (col op val) is provably false for ALL x in [rg.zone[col].min, rg.zone[col].max]:
//       skip entire RowGroup (do NOT seek/decompress any column chunk in rg)!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `ingest_export_and_agg` | Ingest 100 telemetry rows (`CSV`), export back to `jsonl` verifying exact equality, run `FILTER + GROUP BY + TIME_BUCKET + SUM/AVG/MIN/MAX/P95` | `CustomFunc` (numeric tol `1e-6`) |
| `conformance` | `gorilla_edge_floats_bit_exact` | Round-trip special IEEE-754 floats (`0.0`, **`-0.0`** sign bit preserved!, subnormals `5e-324`, `1e308`, `±Inf`, identical repeated floats) + 10% `NULL` bitmap across row groups -> bit-for-bit `float64_to_u64` equality | `CustomFunc` |
| `conformance` | `zonemap_pruning_skip_95pct` | Ingest 20 Row Groups (`20 * 1,024` rows) with monotonic `ts`; query a narrow 100-row window inside RG #12 -> `row_groups_scanned == 1` (`19/20` pruned!) and exact aggregate match | `CustomFunc` |
| `adversarial` | `corrupt_chunk_crc_and_bad_schema` | Corrupt 1 byte inside a column chunk -> `query`/`export` fails with CRC error (`exit 1`); invalid schema / missing `--file` -> `exit 2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_500k_telemetry_compression_and_olap` | Ingest `N = 50,000` vs `10N = 500,000` deterministic CSV telemetry rows (smooth + step floats, low-cardinality tags, 10% NULLs) + run narrow Zone-Map & full-scan `GROUP BY + TIME_BUCKET` aggregations | **`file_bytes <= 0.25 * csv_bytes`**, bit-exact float round-trip, aggregations within `1e-6`, narrow query scans `< 5%` row groups, `PeakRSS <= M_base + 64 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-05`, `DP-06`, `DP-12`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`colx`)

Export from `colx` for `#75–#100`:
- `Writer`, `Reader`, `Schema`, `RowGroup`, `ZoneMap`
- `GorillaEncode`/`GorillaDecode`, `DeltaOfDeltaEncode`/`Decode` — directly reused by `#99 obs-telemetry` metrics time-series storage.
