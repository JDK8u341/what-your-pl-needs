# Challenge #84: Polyphonic WAV Synthesizer & Radix-2 FFT Analyzer (`wav-fft`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#84` / `wav-fft` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1+L2` (File I/O + `libm` `sin`/`cos`/`log10`/`sqrt`/`pow`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | $O(N \log N)$ **Radix-2 Cooley-Tukey FFT** (bit-reversal permutation + iterative butterfly stages), numerically stable 2nd-order **Biquad IIR filter** (Direct Form I/II-T), multi-voice ADSR polyphonic synthesis with anti-wrap saturation, RIFF/WAV PCM16 & Float32 container codec, and Parseval energy-conserving spectrogram generation |
| **Design Pressures** | `DP-01` ($N = 65{,}536$-point FFT kills $O(N^2)$ DFT's 4.3 billion multiply-adds), `DP-05` (Little-endian RIFF/WAV chunk framing & signed 16-bit PCM clamping without wraparound), `DP-14` (Biquad numerical stability near Nyquist, zero `NaN`/`Inf`, and Parseval energy conservation `< 1e-5`) |
| **Contributes Stdlib** | `audiox` — RIFF/WAV reader/writer, polyphonic synth & Biquad IIR filter, Radix-2 Cooley-Tukey FFT & STFT spectrogram |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#24` (`cborx`), `#28` (`pngx`) |

---

## 1. Objective & Real-World Utility

Build `wav-fft`, a bidirectional Digital Signal Processing (DSP) library (`audiox`) and CLI performing both **polyphonic audio synthesis** and **spectral FFT analysis**. Implementing DSP cleanly requires strict container framing (RIFF/WAV), floating-point saturation rather than integer wraparound, filter stability near Nyquist, and an $O(N \log N)$ FFT satisfying Parseval's theorem to machine precision.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
  - `L2`: `libm` elementary math (`sin`, `cos`, `log10`, `sqrt`, `pow`, `floor`).
- **Honor-System Guideline**: Implement RIFF/WAV encoding/decoding, oscillators, ADSR envelopes, Biquad IIR filters, Hann windowing, bit-reversal permutation, and iterative Radix-2 Cooley-Tukey FFT yourself in `audiox` (reusing `#24` endian helpers and `#28 pngx` for spectrograms). Do **not** call `FFTW`, `kissfft`, `NumPy`, `SciPy`, or external audio/DSP libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
wav-fft <subcommand> [FLAGS] [FILE]
```
Unknown subcommand, missing required flags, or invalid numeric flags (`--fft-size` not a power of 2 in `[16..65536]`) → diagnostic to `stderr`, exit `2`.

### Subcommands

#### 1. `wav-fft synth --score <SCORE.json> --out <OUT.wav> [--format pcm16|f32]`
- Reads JSON score (`#11 jsonx`):
  ```json
  {
    "sample_rate": 44100,
    "duration_sec": 1.0,
    "master_gain": 0.8,
    "filter": {"type": "lowpass", "cutoff_hz": 1000.0, "q": 0.70710678},
    "notes": [
      {"wave": "sine", "freq_hz": 440.0, "start_sec": 0.0, "dur_sec": 1.0, "amp": 0.3,
       "adsr": {"a": 0.01, "d": 0.05, "s": 0.8, "r": 0.05}}
    ]
  }
  ```
- Supports waveforms `sine`, `saw`, `square`, `triangle` (validating `freq_hz > 0`, `sample_rate >= 8000`, `0 < cutoff_hz < sample_rate/2`, `q > 0`).
- Sums active voices sample-by-sample, applies optional 2nd-order Biquad IIR filter (`lowpass` / `highpass` / `bandpass`, Audio EQ Cookbook coefficients), multiplies by `master_gain`, hard-clips `[-1.0, 1.0]` before PCM16 quantization (`round(clamp(x, -1, 1) * 32767.0)` — zero integer wraparound, zero `NaN`/`Inf`!).
- Writes standard canonical 44-byte header + data chunk RIFF/WAV (`pcm16`: `AudioFormat=1`, `BitsPerSample=16`; `f32`: `AudioFormat=3`, `BitsPerSample=32`) to `<OUT.wav>`, exit `0`.

#### 2. `wav-fft analyze --in <IN.wav> [--fft-size <N>] [--hop <H>] [--top-peaks <K>] [--spectrogram <OUT.png>]`
- Decodes RIFF/WAV (`AudioFormat=1` 16-bit PCM or `AudioFormat=3` 32-bit float; downmixes multi-channel to mono by arithmetic mean; invalid header/truncated chunk → exit `1`).
- `--fft-size <N>`: power of 2 (default `min(next_pow2_le(samples), 65536)` or explicit `N`; if input shorter than `N`, zero-pads to `N`).
- Computes:
  1. **Unwindowed Full-Frame Energy & Parseval Check**: `time_energy = sum(x[n]^2)` vs `freq_energy = (1/N) * sum(|X[k]|^2)` over the first `N` samples.
  2. **Hann-Windowed Magnitude Spectrum**: `w[n] = 0.5 * (1 - cos(2*pi*n/(N-1)))`, Radix-2 FFT, one-sided magnitude spectrum `mag[k]` for `k = 0..N/2`, top `K` (default `5`) peak frequencies sorted by magnitude descending.
  3. Optional `--spectrogram <OUT.png>`: STFT (`hop`, default `N/4`) log-magnitude grayscale/heatmap RGBA8 PNG via `#28 pngx`.
- Prints canonical JSON to `stdout`:
  ```json
  {
    "sample_rate": 44100,
    "num_samples": 65536,
    "fft_size": 65536,
    "time_energy": 1234.56789,
    "freq_energy": 1234.56789,
    "parseval_rel_err": 1.2e-15,
    "peaks": [{"bin": 654, "freq_hz": 440.14, "magnitude": 8192.0}]
  }
  ```

### Exit Codes
- `0`: Success.
- `1`: Invalid JSON score, malformed RIFF/WAV, unsupported format, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Iterative Radix-2 Cooley-Tukey FFT (`audiox`)
```text
FUNCTION fft_radix2(re: Array<f64>, im: Array<f64>, invert: bool):
    n = len(re)                                  // n is a power of 2
    // 1. In-place bit-reversal permutation
    j = 0
    FOR i = 1 TO n - 1:
        bit = n >> 1
        WHILE (j & bit) != 0:
            j = j ^ bit
            bit >>= 1
        j = j ^ bit
        IF i < j:
            swap(re[i], re[j]); swap(im[i], im[j])

    // 2. Iterative butterfly stages of size len = 2, 4, ..., n
    sign = invert ? 1.0 : -1.0
    len = 2
    WHILE len <= n:
        half = len >> 1
        ang = sign * (2.0 * PI / f64(len))
        wlen_re = cos(ang); wlen_im = sin(ang)
        FOR start = 0 TO n - 1 STEP len:
            w_re = 1.0; w_im = 0.0
            FOR k = 0 TO half - 1:
                u_re = re[start + k];        u_im = im[start + k]
                t_re = w_re * re[start + k + half] - w_im * im[start + k + half]
                t_im = w_re * im[start + k + half] + w_im * re[start + k + half]
                re[start + k]        = u_re + t_re;  im[start + k]        = u_im + t_im
                re[start + k + half] = u_re - t_re;  im[start + k + half] = u_im - t_im
                next_w_re = w_re * wlen_re - w_im * wlen_im
                w_im = w_re * wlen_im + w_im * wlen_re
                w_re = next_w_re
        len <<= 1
    IF invert:
        FOR i = 0 TO n - 1: re[i] /= f64(n); im[i] /= f64(n)
```

### Numerically Stable Biquad Lowpass IIR & RIFF/WAV
```text
FUNCTION biquad_lowpass_coeffs(sr: f64, f0: f64, q: f64) -> BiquadCoeffs:
    w0 = 2.0 * PI * f0 / sr
    alpha = sin(w0) / (2.0 * q)
    cw0 = cos(w0)
    b0 = (1.0 - cw0) / 2.0; b1 = 1.0 - cw0; b2 = (1.0 - cw0) / 2.0
    a0 = 1.0 + alpha;       a1 = -2.0 * cw0; a2 = 1.0 - alpha
    RETURN BiquadCoeffs{b0/a0, b1/a0, b2/a0, a1/a0, a2/a0}   // Direct Form II-T state: z1, z2 = 0

// RIFF/WAV 44-byte canonical header (little-endian):
// "RIFF" | (36 + data_bytes):u32 | "WAVE" | "fmt " | 16:u32 | fmt:u16 | ch:u16 | sr:u32
// | byte_rate:u32 | block_align:u16 | bps:u16 | "data" | data_bytes:u32 | samples...
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `wav_chord_synth_and_analyze` | Synthesize `440Hz + 880Hz + 1760Hz` chord to PCM16 WAV, run `analyze`, verify valid RIFF/WAV header, zero `NaN`, peak frequencies within `<= ±1.0 Hz`, and valid spectrogram PNG | `CustomFunc` (WAV parse + peak tolerance) |
| `conformance` | `wav_biquad_lowpass_and_parseval` | Synthesize dual-tone `400Hz + 8000Hz` through `1000Hz` Biquad lowpass (verify stopband attenuation `>= 24 dB`) and verify near-Nyquist `filter` stability + Parseval energy error `< 1e-5` | `CustomFunc` (`NumericTol` + Parseval check) |
| `adversarial` | `wav_malformed_riff_clipping_and_errors` | Extreme gain `10.0` saturates cleanly at `±32767` without PCM wraparound; truncated RIFF header, non-WAV magic, `cutoff >= sr/2` → exit `1`; `--fft-size 1000` (non-pow2) → exit `2` | `AllOf` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_fft_65536_scaling` | `analyze` on synthetic deterministic WAV frames of `N=4,096` vs `10N` (`65,536`-point FFT) | Exact spectral bin magnitudes within `< 1e-4` & `parseval_rel_err < 1e-5`, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-14` (kills $O(N^2)$ DFT!) |

---

## 6. Stdlib Reuse Contract (`audiox`)

Export from `audiox` for `#85–#100`:
- `DecodeWAV`, `EncodeWAV`
- `Radix2FFT`, `InverseFFT`
- `BiquadFilter`, `SynthesizeScore`
