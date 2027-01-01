# Challenge #82: Deterministic 2D SVG-Subset Anti-Aliased Rasterizer (`svg-raster`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#82` / `svg-raster` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1+L2` (File I/O + `libm` `sqrt`/`sin`/`cos`/`atan2`/`pow`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | 2D computational geometry pipeline: adaptive De Casteljau Bézier flattening, hierarchical affine transform stack, exact **Even-Odd** and **Non-Zero** scanline winding coverage (supersampled / analytic anti-aliasing with half-open edge rule preventing cracks), linear gradients, and **Porter-Duff `source-over`** premultiplied alpha compositing |
| **Design Pressures** | `DP-12` (Dense pixel/edge buffers keeping 512×512 complex scenes within `M_base + 48 MiB` RSS), `DP-14` (Floating-point precision across Bézier subdivision, winding rules, seamless adjacent polygon edges, and premultiplied alpha halo avoidance) |
| **Contributes Stdlib** | `svgx` — SVG-subset DOM/path parser, affine matrix stack, scanline AA rasterizer, and RGBA8 framebuffer (reused by `#86` physics2d debug frame export!) |
| **Reuses Stdlib** | `#12` (`clispec`), `#17` (`xmlx`), `#28` (`pngx`) |

---

## 1. Objective & Real-World Utility

Build `svg-raster`, a deterministic headless 2D vector graphics rasterizer and CLI (`svgx`) converting a clean geometric subset of W3C SVG 1.1 Basic/Tiny into anti-aliased RGBA8 PNG images via `#28 pngx`. Vector rasterizers expose numerical edge-case bugs immediately: self-intersecting stars test non-zero vs even-odd winding, adjacent tiles test half-open scanline rules against 1-pixel cracks, and semi-transparent shapes over colored backgrounds test premultiplied Porter-Duff compositing against dark fringes.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
  - `L2`: `libm` elementary math (`sqrt`, `sin`, `cos`, `tan`, `atan2`, `floor`, `ceil`, `pow`).
- **Honor-System Guideline**: Implement SVG XML DOM extraction (`#17 xmlx`), path command parser (`M/L/H/V/C/Q/S/T/A/Z`), adaptive Bézier flattening, affine transform stack, scanline anti-aliased rasterization, linear gradient sampling, and premultiplied Porter-Duff `source-over` compositing yourself in `svgx` (encoding PNG via `#28 pngx`). Do **not** call `Cairo`, `Skia`, `resvg`, `librsvg`, `ImageMagick`, or external PNG encoders. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
svg-raster <subcommand> [FLAGS] [FILE]
```
Unknown subcommand, missing required flags, or invalid `--width`/`--height`/`--scale` (`<= 0`) → diagnostic to `stderr`, exit `2`.

### Supported SVG Geometric Subset
Parsed via `#17 xmlx` (malformed XML or missing `<svg>` root → exit `1`):
1. **Viewport & Attributes**: `<svg width="..." height="..." viewBox="minx miny vw vh">`; default canvas size if omitted derives from `width`/`height` or `viewBox` (`--width`/`--height` CLI flags override).
2. **Hierarchy & Transforms**: `<g>`, `<defs>`, `transform="..."` supporting `matrix(a,b,c,d,e,f)`, `translate(tx[,ty])`, `scale(sx[,sy])`, `rotate(deg[,cx,cy])` (applied left-to-right down the tree).
3. **Shapes**:
   - `<path d="...">`: absolute & relative `M/m`, `L/l`, `H/h`, `V/v`, `C/c` (cubic Bézier), `S/s`, `Q/q` (quadratic Bézier), `T/t`, `A/a` (elliptical arc), `Z/z` (closepath), plus implicit repeated `L/l` after `M/m`.
   - `<rect x y width height rx ry>`, `<circle cx cy r>`, `<ellipse cx cy rx ry>`, `<line x1 y1 x2 y2>`, `<polyline points="...">`, `<polygon points="...">`.
4. **Paint, Winding & Strokes**:
   - Colors: `#RGB`, `#RRGGBB`, `#RRGGBBAA`, `rgb(r,g,b)`, `rgba(r,g,b,a)`, standard named colors (`black`, `white`, `red`, `green`, `blue`, `yellow`, `cyan`, `magenta`, `transparent`, `none`), and `url(#gradId)` referencing `<linearGradient id x1 y1 x2 y2 gradientUnits>` with `<stop offset stop-color stop-opacity>`.
   - `fill` (default `black`), `fill-rule` (`nonzero` default | `evenodd`), `fill-opacity`, `opacity`.
   - `stroke` (default `none`), `stroke-width` (default `1`), `stroke-linecap` (`butt` | `round` | `square`), `stroke-linejoin` (`miter` | `round` | `bevel`), `stroke-miterlimit` (default `4`), `stroke-opacity`.

### Subcommands
1. **`svg-raster render --out <OUT.png> [--width <W>] [--height <H>] [--bg <COLOR>] [FILE]`**
   - Rasterizes `[FILE]` (or `stdin` if `-`/omitted) into `W × H` RGBA8 PNG (`--bg` defaults to transparent `#00000000`).
   - Uses 4×4 (16-subpixel) or 8×8 rotated-grid supersampling / analytic scanline coverage + premultiplied Porter-Duff `source-over` compositing; unpremultiplies cleanly to straight RGBA8 before calling `#28 pngx.Encode`.
   - Writes PNG to `<OUT.png>` (or `stdout` if `<OUT.png>` is `-`), exit `0`.
2. **`svg-raster inspect [FILE]`**
   - Parses SVG without rasterizing and prints canonical JSON (`#11`/`manual`) to `stdout`:
     ```json
     {"width":512,"height":512,"shapes":42,"paths":18,"gradients":2}
     ```

### Exit Codes
- `0`: Success.
- `1`: Malformed XML/SVG, invalid path/color/transform syntax, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Adaptive Cubic Bézier Flattening & Half-Open Scanline Winding (`svgx`)
```text
FUNCTION flatten_cubic(p0, p1, p2, p3: Vec2, tol: f64, out: Array<Vec2>):
    // Flatness metric: max perpendicular distance of control points p1, p2 from chord p0->p3
    d1 = point_line_dist(p1, p0, p3)
    d2 = point_line_dist(p2, p0, p3)
    IF max(d1, d2) <= tol:
        push_back(out, p3)
        RETURN
    // De Casteljau midpoint split at t = 0.5
    p01 = mid(p0, p1); p12 = mid(p1, p2); p23 = mid(p2, p3)
    p012 = mid(p01, p12); p123 = mid(p12, p23); p0123 = mid(p012, p123)
    flatten_cubic(p0, p01, p012, p0123, tol, out)
    flatten_cubic(p0123, p123, p23, p3, tol, out)

// Subpixel scanline rasterizer (4x4 supersampled at subrow y_sub = y + (s + 0.5)/4):
FUNCTION rasterize_scanline(edges: Array<Edge>, y_sub: f64, width: int, fill_rule: FillRule, hits: Array<u8>):
    // Half-open y-interval rule: edge covers y_sub iff min(y0, y1) <= y_sub < max(y0, y1)!
    // Eliminates horizontal-vertex double-counting and adjacent polygon cracks.
    active = []
    FOR e IN edges:
        IF e.y_min <= y_sub AND y_sub < e.y_max:
            x = e.x0 + (y_sub - e.y0) * e.inv_slope
            push_back(active, (x, e.dir))             // dir = +1 (downward) or -1 (upward)
    sort_by_x(active)
    winding = 0; prev_x = 0.0
    FOR (x, dir) IN active:
        inside = (fill_rule == EvenOdd) ? (abs(winding) % 2 == 1) : (winding != 0)
        IF inside:
            mark_subpixel_span(hits, prev_x, x)
        winding += dir
        prev_x = x

// Premultiplied Porter-Duff source-over:
// dst_premul = src_premul + dst_premul * (1.0 - src_a)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `svg_primitives_and_inspect` | Render basic `<rect>`, `<circle>`, `<path>` with `translate`/`rotate` and run `inspect`; verify valid PNG via `#28` and exact interior solid pixels | `CustomFunc` (PNG decode + PSNR/pixel check) |
| `conformance` | `svg_winding_star_and_nested_rings` | Self-intersecting 5-point star & concentric opposite-direction rings under `fill-rule="nonzero"` vs `fill-rule="evenodd"`: verify `PSNR >= 36 dB`, `SSIM >= 0.99`, and exact `0` error pixels in solid interiors/holes | `CustomFunc` (PSNR `>= 36`, SSIM `>= 0.99`) |
| `conformance` | `svg_seamless_tiles_and_premul_alpha` | Adjacent diagonal triangles sharing exact edges (zero 1-px cracks!) + semi-transparent `#FF000080` over `#00FF00` background + linear gradient + round/miter strokes | `CustomFunc` (PSNR `>= 36`, SSIM `>= 0.99`) |
| `adversarial` | `svg_malformed_xml_path_and_cli_errors` | Unclosed XML tag, invalid path command `?`, invalid `--width 0` → exit `1` or `2` with non-empty `stderr` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_512x512_complex_scene` | Deterministic scene with `N=50` vs `10N=500` curved Bézier paths, gradients, and strokes rasterized at `512x512` | `PSNR >= 36 dB` & `SSIM >= 0.99` against reference gold image, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-12`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`svgx`)

Export from `svgx` for `#83–#100`:
- `ParseSVG(xmlBytes)` & `Document`
- `Rasterize(doc, width, height, bg) -> RGBAImage` (reused by `#86 phys2dx` for optional debug frame rendering)
- `Matrix2D` (`Mul`, `TransformPoint`, `Translate`, `Rotate`, `Scale`)
