# Challenge #28: W3C PNG Image Decoder, Filter Engine & Lossless Encoder (`png-codec`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#28` / `png-codec` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression, PNG, BigInt & AEAD (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Dense 2D pixel buffers with stride indexing, sub-byte packed pixel unpacking (1/2/4-bit) & 16-bit big-endian samples, all 5 PNG scanline prediction filters (including exact Paeth tie-breaking), Adam7 7-pass progressive interlacing, and multi-`IDAT` Zlib chunk assembly |
| **Design Pressures** | `DP-05` (Unsigned mod-256 filter wrap-around vs signed Paeth integer math, 1/2/4/16-bit bit-packing), `DP-12` (Dense 2D image buffer locality & per-pixel throughput) |
| **Contributes Stdlib** | `pngx` — W3C PNG decoder & lossless RGBA8 encoder (`Decode`, `Encode`, `RGBAImage`; directly reused by `#82` SVG rasterizer & `#83` 3D raytracer!) |
| **Reuses Stdlib** | `#12` (`clispec`), `#21` (`binx`), `#22` (`crcx`), `#23` (`cryptox`), `#27` (`deflatex`) |

---

## 1. Objective & Real-World Utility

Build `png-codec`, a headless **W3C PNG** decoder, validator, lossless encoder, and pixel transformer (`pngx`). PNG pulls together every binary building block of Stage 3 — big-endian chunk framing, per-chunk CRC-32 (`#22`), concatenated Zlib `IDAT` streams (`#27`), sub-byte bit packing, integer scanline prediction (`None`/`Sub`/`Up`/`Average`/`Paeth`), and 2D Adam7 interlacing — producing a reusable image library that powers Stage 9's SVG rasterizer (`#82`) and 3D raytracer (`#83`) with 100% automated pixel-hash verification.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline**: Implement PNG chunk framing, CRC-32 verification (`#22`), Zlib `IDAT` assembly (`#27`), scanline filtering/unfiltering, Adam7 de-interlacing, and pixel conversion yourself in `pngx`; do not call `image/png`, `libpng`, `stb_image`, or `Pillow`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
png-codec <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read from `stdin`.

### W3C PNG Decoding & Canonical RGBA8 Specification
1. **Signature & Chunk Framing**:
   - Exact 8-byte header: `89 50 4E 47 0D 0A 1A 0A`.
   - Each chunk: 4-byte BE `length` (`<= 2^31-1`), 4-byte ASCII `type`, `data[length]`, 4-byte BE `crc32` (IEEE CRC-32 over `type || data`, verified via `#22 crcx`; any mismatch → exit `1`!).
   - Required structure: first chunk MUST be `IHDR` (length `13`); `IDAT` chunks MUST be contiguous (at least one `IDAT`); last chunk MUST be `IEND` (length `0`, no trailing bytes). Unknown ancillary chunks (lowercase 1st letter of type) are skipped after CRC check; unknown critical chunks (uppercase 1st letter other than `IHDR`/`PLTE`/`IDAT`/`IEND`) → exit `1`!
2. **`IHDR` Validation**:
   - `width > 0`, `height > 0`, `width * height <= 16777216` (16M-pixel safety guard).
   - `compression == 0`, `filter == 0`, `interlace ∈ {0, 1}`.
   - Valid `(color_type, bit_depth)` pairs ONLY:
     - `0` (Grayscale): `1, 2, 4, 8, 16`
     - `2` (RGB): `8, 16`
     - `3` (Indexed Palette): `1, 2, 4, 8` (requires `PLTE` chunk before first `IDAT`, length divisible by 3, `1..256` entries)
     - `4` (Grayscale+Alpha): `8, 16`
     - `6` (RGBA): `8, 16`
   - Any other combination → exit `1`.
3. **Concatenated `IDAT` + Scanline Unfiltering + Adam7**:
   - Concatenate payloads of all `IDAT` chunks into one Zlib stream and decompress via `#27 deflatex` (verify exact expected byte count of filtered scanlines; short/extra data → exit `1`!).
   - `bpp = max(1, (channels * bit_depth + 7) / 8)` bytes per pixel for filter neighbor lookback (`a = left`, `b = above`, `c = upper-left`; out-of-bounds neighbors = `0`).
   - All 5 scanline filter types (`0=None`, `1=Sub`, `2=Up`, `3=Average`, `4=Paeth`; invalid filter byte `>= 5` → exit `1`!):
     - `None`: `Raw(x) = Filt(x)`
     - `Sub`: `Raw(x) = (Filt(x) + a) & 0xFF`
     - `Up`: `Raw(x) = (Filt(x) + b) & 0xFF`
     - `Average`: `Raw(x) = (Filt(x) + ((a + b) >> 1)) & 0xFF` *(integer sum before `>> 1`, no 8-bit overflow!)*
     - `Paeth`: `Raw(x) = (Filt(x) + PaethPredictor(a, b, c)) & 0xFF` *(strict tie order `a`, then `b`, then `c`!)*
   - **Adam7 Interlacing (`interlace == 1`)**: 7 independent sub-image passes (passes with `pass_w == 0 || pass_h == 0` emit **zero** scanline bytes, including no filter byte!):
     - Pass 1: `(row0=0, col0=0, drow=8, dcol=8)`
     - Pass 2: `(0, 4, 8, 8)`
     - Pass 3: `(4, 0, 8, 4)`
     - Pass 4: `(0, 2, 4, 4)`
     - Pass 5: `(2, 0, 4, 2)`
     - Pass 6: `(0, 1, 2, 2)`
     - Pass 7: `(1, 0, 2, 1)`
     - Sub-image dimensions: `pass_w = (width - col0 + dcol - 1) / dcol` (if `width > col0`, else `0`), `pass_h = (height - row0 + drow - 1) / drow` (if `height > row0`, else `0`).
4. **Canonical RGBA8 Pixel Expansion (`width * height * 4` bytes, row-major `[R, G, B, A]`)**:
   - Sub-byte samples packed MSB-first within each byte (`bit_depth ∈ {1, 2, 4}`; pad bits at end of each scanline ignored):
     - Grayscale scaling: `1-bit: s*255`, `2-bit: s*85`, `4-bit: s*17`.
     - Palette index: raw integer `0..(1<<bit_depth)-1` (`>= num_plte` → exit `1`!).
   - 16-bit big-endian samples: convert to 8-bit via high byte `uint8(sample16 >> 8)`.
   - `tRNS` transparency chunk (must precede `IDAT`, invalid for color types `4`/`6`):
     - Type `0`: 2-byte BE `gray_trns`; if raw pixel sample `== gray_trns`, `A = 0` else `255`.
     - Type `2`: 6-byte BE `(r_trns, g_trns, b_trns)`; if raw `(r, g, b)` matches, `A = 0` else `255`.
     - Type `3`: `k` alpha bytes (`k <= num_plte`); `A = (idx < k) ? tRNS[idx] : 255`.

### Subcommands
1. **`png-codec inspect [FILE]`**
   - Fully decodes & validates the PNG and prints canonical JSON to `stdout`:
     ```json
     {"width":32,"height":32,"bit_depth":8,"color_type":6,"interlace":1,"chunks":["IHDR","IDAT","IEND"],"rgba_sha256":"<64 lowercase hex>"}
     ```
2. **`png-codec to-rgba [FILE]`**
   - Decodes PNG and writes exact canonical RGBA8 bytes (`width * height * 4`) to `stdout`.
3. **`png-codec from-rgba --width <W> --height <H> [--filter <none|sub|up|avg|paeth|auto>] [FILE]`**
   - Reads exactly `W * H * 4` raw RGBA8 bytes (mismatch or `W<=0`/`H<=0` → exit `1`/`2`), encodes a valid W3C PNG (color type `6`, bit depth `8`, interlace `0`; default `--filter auto` chooses the filter minimizing `sum(abs(int8(filt_byte)))` per scanline), and writes PNG bytes to `stdout`.
4. **`png-codec transform --op <flip-h|flip-v|grayscale|crop> [--rect x,y,w,h] [FILE]`**
   - Decodes PNG, transforms RGBA8 pixels, and writes valid RGBA8 PNG to `stdout`:
     - `flip-h` / `flip-v`: horizontal / vertical mirror.
     - `grayscale`: exact integer BT.601 luma `Y = (77*R + 150*G + 29*B + 128) >> 8` → `(Y, Y, Y, A)`.
     - `crop --rect x,y,w,h`: requires `0 <= x, 0 <= y, w > 0, h > 0, x+w <= W, y+h <= H` (out-of-bounds → exit `1`).

### Exit Codes
- `0`: Success.
- `1`: Bad signature/CRC/chunk/Zlib/filter/dimension/palette/rect, wrong raw byte count, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Paeth Predictor & Adam7 Sub-Image De-Interlacer (`pngx`)
```text
FUNCTION paeth_predictor(a: int, b: int, c: int) -> int:
    p  = a + b - c                       // signed int arithmetic (NO mod 256!)
    pa = abs(p - a)
    pb = abs(p - b)
    pc = abs(p - c)
    IF pa <= pb AND pa <= pc: RETURN a   // strict tie-break: a -> b -> c
    IF pb <= pc:              RETURN b
    RETURN c

FUNCTION unfilter_scanline(ftype: u8, filt: Bytes, prev: Bytes, bpp: int) -> Result<Bytes, Error>:
    n = len(filt); raw = Bytes(n)
    FOR i = 0 TO n - 1:
        a = (i >= bpp) ? int(raw[i - bpp]) : 0
        b = (len(prev) > 0) ? int(prev[i]) : 0
        c = (i >= bpp AND len(prev) > 0) ? int(prev[i - bpp]) : 0
        pred = MATCH ftype:
            0 -> 0
            1 -> a
            2 -> b
            3 -> (a + b) >> 1
            4 -> paeth_predictor(a, b, c)
            _ -> RETURN Err("invalid PNG filter byte")
        raw[i] = u8((int(filt[i]) + pred) & 0xFF)
    RETURN Ok(raw)

CONST ADAM7 = [
    (0,0,8,8), (0,4,8,8), (4,0,8,4), (0,2,4,4), (2,0,4,2), (0,1,2,2), (1,0,2,1)
]

FUNCTION decode_adam7(zdata: Bytes, w: int, h: int, color_type, bit_depth, plte, trns) -> RGBA:
    rgba = Bytes(w * h * 4); off = 0
    FOR (r0, c0, dr, dc) IN ADAM7:
        IF w <= c0 OR h <= r0: CONTINUE       // empty pass consumes 0 bytes!
        pw = (w - c0 + dc - 1) / dc
        ph = (h - r0 + dr - 1) / dr
        row_bytes = (pw * channels(color_type) * bit_depth + 7) / 8
        prev = empty_bytes()
        FOR py = 0 TO ph - 1:
            ftype = zdata[off]; off += 1
            raw = unfilter_scanline(ftype, zdata[off .. off+row_bytes], prev, bpp)?
            off += row_bytes; prev = raw
            FOR px = 0 TO pw - 1:
                (R,G,B,A) = unpack_pixel(raw, px, color_type, bit_depth, plte, trns)?
                dst = ((r0 + py*dr) * w + (c0 + px*dc)) * 4
                rgba[dst..dst+4] = [R, G, B, A]
    RETURN rgba
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `inspect_and_rgba_roundtrip` | Decode reference RGBA8 PNG → `inspect` JSON + `to-rgba` + `from-rgba --filter auto` decoded by independent reference PNG decoder | `CanonicalJSON` / `ExactBytes` / `CustomFunc` |
| `conformance` | `all_color_types_and_depths` | Reference PNGs covering Gray 1/2/4/8/16-bit, RGB 8/16-bit, Indexed Palette 1/2/4/8-bit + `tRNS`, Gray+Alpha 8/16-bit, RGBA 8/16-bit, and multi-`IDAT` split chunks | `CanonicalJSON` |
| `conformance` | `all_5_scanline_filters` | Craft PNGs forcing each filter (`0=None`, `1=Sub`, `2=Up`, `3=Average`, `4=Paeth` including tie-break pixels) → exact `rgba_sha256` | `CanonicalJSON` |
| `conformance` | `adam7_interlaced_odd_sizes` | Adam7 interlaced PNGs at `1×1`, `3×5`, `7×7`, `15×13`, `32×32` (including 1-bit & 4-bit palette interlaced) → exact RGBA8 match | `CanonicalJSON` |
| `conformance` | `transforms_pixel_exact` | `flip-h`, `flip-v`, `grayscale` (exact BT.601 formula), and `crop --rect` verified by independent PNG decoder | `CustomFunc` |
| `adversarial` | `corrupt_png_reject` | Bad signature, 1-bit flipped `IHDR`/`IDAT` CRC-32, invalid `(color_type=2, bit_depth=4)`, missing `PLTE` for type 3, palette index OOB, bad filter byte `5`, unknown critical chunk `ABCD`, truncated `IDAT`, OOB crop rect → exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_encode_decode_image` | `from-rgba --filter auto` + `inspect` scaling on `N=160×160` (25.6k px) vs `10N=512×500` (256k px) synthetic gradient+pattern images | Exact `rgba_sha256`, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`pngx`)

Export from `pngx` for `#29–#100`:
- `Image` (`Width`, `Height`, `RGBA []byte`)
- `Decode(r Reader) (*Image, Meta, error)` and `Encode(w Writer, img *Image, filter FilterMode) error` — directly reused by `#82` (2D SVG rasterizer) and `#83` (3D SAH-BVH raytracer)!
