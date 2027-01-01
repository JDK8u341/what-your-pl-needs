# Challenge #83: Deterministic 3D Raytracer with SAH-BVH (`bvh-ray`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#83` / `bvh-ray` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1+L2(+L5)` (File I/O + `libm` math + optional native concurrency `L5` for tile rendering) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | **Surface Area Heuristic Bounding Volume Hierarchy (SAH-BVH)** for $O(\log M)$ ray-triangle traversal over 30,000-triangle meshes, slab AABB & Möller–Trumbore ray-triangle intersection, physically based reflection & Fresnel/Snell dielectric refraction, and allocation-free `Vec3` ray inner loops |
| **Design Pressures** | `DP-01` (30,000-triangle mesh kills $O(M)$ brute-force linear triangle intersection), `DP-12` (Flat value-type `Vec3`/BVH node layout preventing heap-boxing GC thrash across millions of ray tests), `DP-14` (IEEE-754 ray epsilon bias against shadow acne, Schlick Fresnel, Snell total internal reflection) |
| **Contributes Stdlib** | `rayx` — 3D `Vec3`/`Ray`/`AABB` math, binned SAH-BVH builder & iterative stack traversal, PBR/Whitted material integrator |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#20` (`logx` deterministic PRNG), `#28` (`pngx`) |

---

## 1. Objective & Real-World Utility

Build `bvh-ray`, a deterministic offline 3D path/ray tracer (`rayx`) that renders JSON scene descriptions and Wavefront `.obj` triangle meshes into RGBA8 PNG images via `#28 pngx`. Ray tracing tests a language's floating-point throughput and memory representation simultaneously: tracing a 30,000-triangle mesh at `320×240` executes millions of ray-AABB and ray-triangle tests, immediately punishing boxed small vectors (`Vec3`) and brute-force $O(M)$ intersection.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2(+L5)`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
  - `L2`: `libm` (`sqrt`, `sin`, `cos`, `tan`, `pow`, `fabs`).
  - `L5` *(optional)*: Native language concurrency (goroutines/threads/actors) for deterministic scanline/tile parallel rendering (provided output pixels remain deterministic per fixed PRNG seed!).
- **Honor-System Guideline**: Implement `Vec3`, AABB slab intersection, Möller–Trumbore ray-triangle intersection, binned SAH-BVH construction & iterative traversal, Fresnel/Snell dielectric optics, and deterministic seeded sampling (`#20 logx`) yourself in `rayx`; encode PNG via `#28 pngx`. Do **not** call Embree, OptiX, PBRT, or external raytracing/math libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
bvh-ray <subcommand> [FLAGS] [FILE]
```
Unknown subcommand or invalid numeric flags (`--width <= 0`, `--height <= 0`, `--samples <= 0`, `--max-depth < 1`) → diagnostic to `stderr`, exit `2`.

### Scene JSON & OBJ Contract
Parsed via `#11 jsonx`:
```json
{
  "camera": {"look_from": [0,1,4], "look_at": [0,1,0], "up": [0,1,0], "vfov_deg": 45},
  "background": [0.1, 0.15, 0.2],
  "lights": [{"type": "point", "pos": [0, 1.9, 0], "color": [12, 12, 12], "radius": 0.2}],
  "materials": {
    "white": {"type": "lambertian", "albedo": [0.73, 0.73, 0.73]},
    "mirror": {"type": "metal", "albedo": [0.95, 0.95, 0.95], "fuzz": 0.0},
    "glass": {"type": "dielectric", "ior": 1.5}
  },
  "objects": [
    {"type": "sphere", "center": [-0.5, 0.4, 0.2], "radius": 0.4, "material": "glass"},
    {"type": "plane", "point": [0, 0, 0], "normal": [0, 1, 0], "material": "white"},
    {"type": "obj", "path": "mesh.obj", "material": "white", "scale": 1.0, "translate": [0, 0, 0]}
  ]
}
```
- Wavefront `.obj` supports `v x y z` and `f i j k` (1-based vertex indices, optional `v/vt/vn`, fan-triangulated quads/ngons). Out-of-bounds vertex index or missing file → exit `1`.
- **Per-Pixel Seeded Determinism**: Pixel `(x, y)` sample `s` derives its PRNG state deterministically from `(seed, x, y, s)` via `#20 logx` (`SplitMix64`), making rendered pixels 100% invariant to worker thread count (`--workers`).

### Subcommands
1. **`bvh-ray render --scene <SCENE.json> --out <OUT.png> [--width <W>] [--height <H>] [--samples <S>] [--max-depth <D>] [--seed <N>] [--workers <K>]`**
   - Defaults: `W=320`, `H=240`, `S=4`, `D=8`, `seed=42`, `workers=1`.
   - Applies gamma-2.0 (`sqrt(channel)`) tone-clamping `[0, 1] -> [0, 255]` and writes RGBA8 PNG via `#28 pngx` to `<OUT.png>` (`-` → `stdout`), exit `0`.
2. **`bvh-ray bench-bvh --scene <SCENE.json>`**
   - Loads scene, builds SAH-BVH, and prints canonical JSON stats to `stdout`:
     ```json
     {"primitives":30002,"bvh_nodes":41205,"max_depth":18}
     ```

### Exit Codes
- `0`: Success.
- `1`: Invalid scene JSON, invalid `.obj` mesh, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Binned SAH-BVH Construction & Iterative Traversal (`rayx`)
```text
STRUCT BVHNode {
    bbox_min: Vec3, bbox_max: Vec3
    left_or_first: int       // if count > 0: first tri index; else: left child (right = left + 1 or explicit)
    right: int
    tri_count: int           // > 0 => leaf
}

FUNCTION build_bvh(prims: Array<Prim>, indices: Array<int>, start: int, end: int) -> int:
    node_bbox = union_bounds(prims, indices, start, end)
    n = end - start
    IF n <= 4:
        RETURN alloc_leaf(node_bbox, start, n)

    // Evaluate 12-bin SAH across X, Y, Z axes:
    // Cost(split) = C_trav + (SA(left)*N_left + SA(right)*N_right) / SA(node_bbox)
    best_cost = INF; best_axis = -1; best_split = -1
    centroid_bbox = union_centroids(prims, indices, start, end)
    FOR axis IN [0, 1, 2]:
        IF centroid_bbox.extent(axis) < 1e-9: CONTINUE
        bins = [Bin{empty} FOR 0..11]
        FOR k = start TO end - 1:
            b = clamp(int(12 * (centroid(prims[indices[k]], axis) - centroid_bbox.min[axis]) / centroid_bbox.extent(axis)), 0, 11)
            bins[b].count += 1; bins[b].bbox = union(bins[b].bbox, prims[indices[k]].bbox)
        // Prefix & suffix sweeps in O(12) compute exact SAH cost for all 11 split planes
        update_best_sah(bins, node_bbox.area(), &best_cost, &best_axis, &best_split)

    IF best_cost >= f64(n):                   // leaf is cheaper than splitting
        RETURN alloc_leaf(node_bbox, start, n)
    mid = partition_by_bin(prims, indices, start, end, best_axis, best_split)
    left_id  = build_bvh(prims, indices, start, mid)
    right_id = build_bvh(prims, indices, mid, end)
    RETURN alloc_internal(node_bbox, left_id, right_id)

// Iterative stack traversal + Möller-Trumbore ray-triangle + Slab AABB
FUNCTION intersect_bvh(bvh, ray, t_min, t_max) -> Option<Hit>:
    stack = [0]; sp = 1; best_t = t_max; best_hit = NONE
    WHILE sp > 0:
        sp -= 1; nid = stack[sp]; node = bvh.nodes[nid]
        IF NOT slab_hit(node.bbox, ray, t_min, best_t): CONTINUE
        IF node.tri_count > 0:
            FOR k = node.left_or_first TO node.left_or_first + node.tri_count - 1:
                hit = moller_trumbore(bvh.prims[bvh.indices[k]], ray, t_min, best_t)
                IF hit.some AND hit.t < best_t: best_t = hit.t; best_hit = hit
        ELSE:
            push(stack, node.right); push(stack, node.left_or_first)
    RETURN best_hit
```

### Dielectric Fresnel (Schlick) & Snell Refraction
```text
FUNCTION dielectric_scatter(ray_dir: Vec3, normal: Vec3, front_face: bool, ior: f64, rng) -> Vec3:
    eta = front_face ? (1.0 / ior) : ior
    cos_theta = min(dot(-ray_dir, normal), 1.0)
    sin_theta = sqrt(max(0.0, 1.0 - cos_theta * cos_theta))
    r0 = ((1.0 - eta) / (1.0 + eta)) ^ 2
    schlick = r0 + (1.0 - r0) * ((1.0 - cos_theta) ^ 5)
    IF eta * sin_theta > 1.0 OR schlick > rng.next_f64():
        RETURN reflect(ray_dir, normal)
    RETURN refract(ray_dir, normal, eta)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `ray_cornell_box_and_optics` | Render `320x240` Cornell box with diffuse walls, mirror sphere, and glass (`ior=1.5`) sphere; verify valid PNG and `SSIM >= 0.98`, `RMSE < 3.5 / 255` vs reference double-precision image | `CustomFunc` (SSIM/RMSE) |
| `conformance` | `ray_geometric_shadows_and_determinism` | Pure geometric shadow occlusion (with `1e-4` ray bias, zero shadow acne!) and repeated run with identical `--seed` producing byte-identical PNG SHA-256 | `CustomFunc` (Exact SHA-256 + shadow check) |
| `adversarial` | `ray_bad_scene_obj_and_flags` | Out-of-bounds `.obj` vertex index, malformed scene JSON, missing file → exit `1`; `--width 0` / `--samples 0` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_30k_triangle_mesh_bvh` | Render deterministic `N=3,000` vs `10N=30,000`-triangle `.obj` mesh at `320x240` (`--samples 1`) | Valid deterministic PNG matching reference (`SSIM >= 0.98`, `RMSE < 3.5 / 255`), `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-01`, `DP-12`, `DP-14` (kills $O(M)$ non-BVH scan!) |

---

## 6. Stdlib Reuse Contract (`rayx`)

Export from `rayx` for `#84–#100`:
- `Vec3`, `Ray`, `AABB`
- `BVH` (`BuildSAH`, `Intersect`)
- `RenderScene(scene, opts) -> RGBAImage`
