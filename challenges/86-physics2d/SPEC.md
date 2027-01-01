# Challenge #86: Deterministic 2D Rigid-Body Physics & Impulse Solver (`physics2d`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#86` / `physics2d` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1+L2` (File I/O + `libm` `sqrt`/`sin`/`cos`/`atan2`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Broad-phase **Spatial Hash Grid** ($O(N)$ vs $O(N^2)$ pair generation), narrow-phase **Separating Axis Theorem (SAT)** & clipped 2-point contact manifolds, iterative **Sequential Impulses (Projected Gauss-Seidel)** solver with restitution, Coulomb friction, distance/revolute joints & Baumgarte penetration slop, and canonical contact-pair sorting (`#06 sortx`) for bit-exact same-binary determinism |
| **Design Pressures** | `DP-01` (1,500 rigid bodies kill $O(N^2)$ all-pairs collision detection), `DP-12` (Flat contact/body arrays over 600 steps), `DP-14` (10-layer box stack stability over 600 steps without jitter/sinking/explosion, elastic momentum/KE conservation, Coulomb ramp angle, and bit-exact determinism via canonical `(body_a_id, body_b_id)` sorting) |
| **Contributes Stdlib** | `phys2dx` — 2D rigid-body world, Spatial Hash broad-phase, SAT manifold generator, Sequential Impulses PGS solver, and SVG debug exporter |
| **Reuses Stdlib** | `#06` (`sortx`), `#11` (`jsonx`), `#82` (`svgx`) |

---

## 1. Objective & Real-World Utility

Build `physics2d`, a deterministic headless 2D rigid-body dynamics and constraint solver (`phys2dx`). Physics engines fail in three distinct ways: $O(N^2)$ pair explosion at 1,500 bodies, unstable inequality solvers that let a 10-high stack of boxes sink or explode over 600 steps, and non-deterministic hash-map iteration order that makes replays diverge. `phys2dx` eliminates all three using spatial hashing, SAT contact manifolds with warm-start/Baumgarte PGS impulses, and canonical `#06 sortx` pair ordering.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
  - `L2`: `libm` elementary math (`sqrt`, `sin`, `cos`, `atan2`, `fabs`).
- **Honor-System Guideline**: Implement the Spatial Hash Grid (or Sweep-and-Prune), circle/convex-polygon SAT + Sutherland-Hodgman contact clipping, Sequential Impulses solver (normal + tangent Coulomb friction + distance/hinge joints), and canonical sorting (`#06 sortx`) yourself in `phys2dx` (optionally exporting debug SVG via `#82 svgx`). Do **not** call Box2D, Chipmunk2D, or external physics libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
physics2d <subcommand> [FLAGS] [FILE]
```
Unknown subcommand or invalid `--steps < 1` / `--dt <= 0` / `--iters < 1` → diagnostic to `stderr`, exit `2`.

### Scene JSON Schema
Parsed via `#11 jsonx`:
```json
{
  "gravity": [0.0, -9.81],
  "dt": 0.0166666667,
  "steps": 600,
  "velocity_iters": 10,
  "position_iters": 4,
  "bodies": [
    {"id": 0, "type": "static", "shape": "box", "w": 20.0, "h": 1.0, "pos": [0, -0.5], "angle": 0.0, "friction": 0.5, "restitution": 0.2},
    {"id": 1, "type": "dynamic", "shape": "circle", "r": 0.5, "mass": 1.0, "pos": [0, 2.0], "vel": [1.0, 0.0], "friction": 0.4, "restitution": 1.0},
    {"id": 2, "type": "dynamic", "shape": "polygon", "vertices": [[-0.5,-0.5],[0.5,-0.5],[0.5,0.5],[-0.5,0.5]], "mass": 1.0, "pos": [0, 0.5]}
  ],
  "joints": [
    {"type": "distance", "body_a": 1, "body_b": 2, "anchor_a": [0,0], "anchor_b": [0,0], "length": 1.5}
  ]
}
```
- Supports shapes: `circle` (`r`), `box` (`w`, `h`), `polygon` (`vertices` CCW convex).
- Static bodies have `inv_mass = 0`, `inv_inertia = 0`. Dynamic bodies compute exact rotational inertia `I` (`0.5*m*r^2` for circle, `m*(w^2+h^2)/12` for box, polygon shoelace moment for arbitrary convex polygon).

### Subcommands
1. **`physics2d sim --scene <SCENE.json> [--out <TRAJ.json>] [--steps <N>] [--dt <DT>] [--snapshot-every <K>]`**
   - Runs `N` fixed-dt substeps and writes canonical trajectory JSON to `<TRAJ.json>` (or `stdout` if `--out` omitted/`-`), exit `0`:
     ```json
     {
       "steps": 600,
       "total_ke": 0.00012,
       "total_momentum": [0.0, 0.0],
       "bodies": [
         {"id": 1, "pos": [0.0, 0.5], "angle": 0.0, "vel": [0.0, 0.0], "ang_vel": 0.0}
       ]
     }
     ```
     (Sorted by `id` ascending; optional `frames` array when `--snapshot-every > 0`.)
2. **`physics2d svg-frame --scene <SCENE.json> --step <K> --out <FRAME.svg>`**
   - Simulates to step `K` and emits an SVG snapshot (compatible with `#82 svgx`) to `<FRAME.svg>`, exit `0`.

### Exit Codes
- `0`: Success.
- `1`: Invalid JSON scene, degenerate/non-convex polygon, negative mass/radius, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Broad-Phase Spatial Hash + Canonical Pair Sorting + Sequential Impulses (`phys2dx`)
```text
FUNCTION broadphase_spatial_hash(bodies: Array<Body>, cell_size: f64) -> Array<(int, int)>:
    // Insert each body's AABB into grid cells; emit candidate pairs (i, j) with body[i].id < body[j].id
    // (skip static-static pairs). Deduplicate & sort strictly by (body_a_id ASC, body_b_id ASC)
    // using #06 sortx -> 100% deterministic regardless of hash-table order!

FUNCTION step_world(world: World, dt: f64):
    // 1. Broad-phase + Narrow-phase (Circle-Circle, Circle-Poly, SAT Poly-Poly with face clipping)
    pairs = broadphase_spatial_hash(world.bodies, world.cell_size)
    manifolds = []
    FOR (a, b) IN pairs:
        m = collide_sat_or_circle(world.bodies[a], world.bodies[b])
        IF m.point_count > 0: push_back(manifolds, m)

    // 2. Integrate forces -> tentative velocities
    FOR b IN world.bodies WHERE b.inv_mass > 0:
        b.vel += world.gravity * dt

    // 3. Iterative Velocity Constraints (Projected Gauss-Seidel / Sequential Impulses)
    FOR iter = 0 TO world.velocity_iters - 1:
        solve_joints_velocity(world.joints, world.bodies, dt)
        FOR m IN manifolds:
            a = world.bodies[m.a]; b = world.bodies[m.b]
            FOR cp IN m.points:
                ra = cp.pos - a.pos; rb = cp.pos - b.pos
                rv = (b.vel + cross_z(b.ang_vel, rb)) - (a.vel + cross_z(a.ang_vel, ra))
                // Normal impulse jn >= 0 (clamped accumulated impulse!)
                vn = dot(rv, m.normal)
                e = (abs(vn) > 1.0) ? min(a.restitution, b.restitution) : 0.0   // resting slop!
                jn_delta = -(1.0 + e) * vn / effective_mass_n(a, b, ra, rb, m.normal)
                old_jn = cp.jn_acc; cp.jn_acc = max(0.0, old_jn + jn_delta); jn = cp.jn_acc - old_jn
                apply_impulse(a, b, ra, rb, m.normal * jn)

                // Coulomb Tangent friction: |jt_acc| <= mu * jn_acc
                tangent = perp(m.normal)
                rv2 = (b.vel + cross_z(b.ang_vel, rb)) - (a.vel + cross_z(a.ang_vel, ra))
                jt_delta = -dot(rv2, tangent) / effective_mass_n(a, b, ra, rb, tangent)
                mu = sqrt(a.friction * b.friction)
                old_jt = cp.jt_acc
                cp.jt_acc = clamp(old_jt + jt_delta, -mu * cp.jn_acc, mu * cp.jn_acc)
                apply_impulse(a, b, ra, rb, tangent * (cp.jt_acc - old_jt))

    // 4. Integrate positions
    FOR b IN world.bodies WHERE b.inv_mass > 0:
        b.pos += b.vel * dt; b.angle += b.ang_vel * dt

    // 5. Non-linear Position Correction (slop = 0.005, baumgarte = 0.2..0.4) to prevent stack sinking
    FOR iter = 0 TO world.position_iters - 1:
        correct_positions(manifolds, world.bodies, slop=0.005, percent=0.35)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `phys_elastic_collision_conservation` | Head-on elastic circle collision (`restitution=1.0`): verify total momentum & kinetic energy conserved within `< 1e-3` | `CustomFunc` (invariant check) |
| `conformance` | `phys_10_box_stack_and_ramp_friction` | (a) 10-layer vertical box stack simulated 600 steps: bottom box `y >= floor - 0.02`, top box lateral drift `< 0.1`, final KE near zero; (b) block on inclined ramp verifying static vs kinetic Coulomb friction angle/acceleration error `< 2%` | `CustomFunc` (physical invariant bounds) |
| `conformance` | `phys_same_binary_determinism` | Run the same multi-body + joint scene twice with the same binary and verify byte-for-byte identical trajectory JSON | `CustomFunc` (`ExactBytes` comparison across two runs) |
| `adversarial` | `phys_invalid_scene_and_flags` | Non-convex polygon, negative mass, malformed JSON → exit `1`; `--steps 0` / `--dt -1` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_1500_bodies_broadphase` | Simulate `N=150` vs `10N=1,500` dynamic circle/polygon bodies in bounding arena for 60 steps | Valid physical state (zero `NaN`, all bodies inside arena), `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-01`, `DP-12`, `DP-14` (kills $O(N^2)$ pair loops!) |

---

## 6. Stdlib Reuse Contract (`phys2dx`)

Export from `phys2dx` for `#87–#100`:
- `World`, `Body`, `Joint`
- `Step(world, dt)`
- `CollideSAT`
