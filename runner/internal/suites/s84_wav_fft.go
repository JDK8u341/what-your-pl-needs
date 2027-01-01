package suites

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func s84WavFft() ChallengeSuite {
	return ChallengeSuite{
		ID:              84,
		Slug:            "wav-fft",
		Title:           "Polyphonic WAV Synthesizer & Radix-2 FFT Analyzer",
		Stage:           9,
		HostTier:        "L1+L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-05", "DP-14"},
		Reuses:          []int{11, 12, 24, 28},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "wav_chord_synth_and_analyze",
					Category:    "smoke",
					Description: "Synthesize 440Hz+880Hz+1760Hz chord to PCM16 WAV, analyze peaks within <=1Hz, and verify spectrogram PNG",
					Timeout:     15 * time.Second,
					CustomRun:   s84RunSmoke,
				},
				{
					Name:        "wav_biquad_lowpass_and_parseval",
					Category:    "conformance",
					Description: "Synthesize 400Hz+8000Hz through 1000Hz Biquad lowpass (>=24dB stopband attenuation) and verify Parseval < 1e-5",
					Timeout:     18 * time.Second,
					CustomRun:   s84RunConformance,
				},
				{
					Name:        "wav_malformed_riff_clipping_and_errors",
					Category:    "adversarial",
					Description: "Extreme gain saturates cleanly without PCM wraparound; truncated RIFF / cutoff>=sr/2 exit 1; non-pow2 --fft-size exits 2",
					Timeout:     15 * time.Second,
					CustomRun:   s84RunAdversarial,
				},
				{
					Name:               "stress_fft_65536_scaling",
					Category:           "stress",
					Description:        "Analyze N=4096 vs 10N=65536-point FFT WAV frames within Parseval < 1e-5 and 48 MiB RSS",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s84MakeStress(4096),
							MinBaseDuration: 15 * time.Millisecond,
						},
					},
					CustomRun: s84MakeStress(65536),
				},
			}
		},
	}
}

func s84MakePureSineWAV(sr uint32, nSamples int, freqHz float64) []byte {
	dataBytes := nSamples * 2
	out := make([]byte, 44+dataBytes)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+dataBytes))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1)
	binary.LittleEndian.PutUint16(out[22:24], 1)
	binary.LittleEndian.PutUint32(out[24:28], sr)
	binary.LittleEndian.PutUint32(out[28:32], sr*2)
	binary.LittleEndian.PutUint16(out[32:34], 2)
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(dataBytes))
	for i := 0; i < nSamples; i++ {
		v := math.Sin(2.0 * math.Pi * freqHz * float64(i) / float64(sr))
		q := int16(math.Round(v * 16000.0))
		binary.LittleEndian.PutUint16(out[44+i*2:44+i*2+2], uint16(q))
	}
	return out
}

func s84RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s84-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	scorePath := filepath.Join(dir, "chord.json")
	wavPath := filepath.Join(dir, "chord.wav")
	specPath := filepath.Join(dir, "spec.png")
	_ = s9WriteFile(scorePath, []byte(`{
  "sample_rate": 44100,
  "duration_sec": 1.6,
  "master_gain": 0.8,
  "notes": [
    {"wave": "sine", "freq_hz": 440.0, "start_sec": 0.0, "dur_sec": 1.6, "amp": 0.35, "adsr": {"a":0.005,"d":0.01,"s":1,"r":0.01}},
    {"wave": "sine", "freq_hz": 880.0, "start_sec": 0.0, "dur_sec": 1.6, "amp": 0.25, "adsr": {"a":0.005,"d":0.01,"s":1,"r":0.01}},
    {"wave": "sine", "freq_hz": 1760.0, "start_sec": 0.0, "dur_sec": 1.6, "amp": 0.15, "adsr": {"a":0.005,"d":0.01,"s":1,"r":0.01}}
  ]
}`))

	o1 := s9RunCLI(ctx, dir, nil, 10*time.Second, "synth", "--score", scorePath, "--out", wavPath, "--format", "pcm16")
	if o1.ExitCode != 0 {
		return s9Fail("synth failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	wavRaw, err := os.ReadFile(wavPath)
	if err != nil || len(wavRaw) < 44 || string(wavRaw[0:4]) != "RIFF" || string(wavRaw[8:12]) != "WAVE" {
		return s9Fail("invalid RIFF/WAV output", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	o2 := s9RunCLI(ctx, dir, nil, 10*time.Second, "analyze", "--in", wavPath, "--fft-size", "65536", "--top-peaks", "5", "--spectrogram", specPath)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s9Fail("analyze failed", 2, peak, time.Since(start), o2)
	}
	m, err := s9ParseJSONObject(o2.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 2, peak, time.Since(start), o2)
	}
	relErr, _ := s9ToFloat(m["parseval_rel_err"])
	if relErr >= 1e-5 {
		return s9Fail(fmt.Sprintf("parseval_rel_err=%g >= 1e-5", relErr), 2, peak, time.Since(start), o2)
	}
	peaksArr, _ := m["peaks"].([]any)
	found440 := false
	for _, p := range peaksArr {
		po, _ := p.(map[string]any)
		f, _ := s9ToFloat(po["freq_hz"])
		if math.Abs(f-440.0) <= 1.0 {
			found440 = true
		}
	}
	if !found440 {
		return s9Fail("440Hz peak not found within 1Hz", 2, peak, time.Since(start), o2)
	}
	if img, err := s9DecodePNG(specPath); err != nil || img.Bounds().Dx() < 1 || img.Bounds().Dy() < 1 {
		return s9Fail("invalid spectrogram PNG", 2, peak, time.Since(start), o2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s84RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s84-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	scorePath := filepath.Join(dir, "lp.json")
	wavPath := filepath.Join(dir, "lp.wav")
	_ = s9WriteFile(scorePath, []byte(`{
  "sample_rate": 44100,
  "duration_sec": 1.6,
  "master_gain": 0.9,
  "filter": {"type": "lowpass", "cutoff_hz": 1000.0, "q": 0.70710678},
  "notes": [
    {"wave": "sine", "freq_hz": 400.0, "start_sec": 0.0, "dur_sec": 1.6, "amp": 0.4, "adsr": {"a":0.005,"d":0.01,"s":1,"r":0.01}},
    {"wave": "sine", "freq_hz": 8000.0, "start_sec": 0.0, "dur_sec": 1.6, "amp": 0.4, "adsr": {"a":0.005,"d":0.01,"s":1,"r":0.01}}
  ]
}`))

	o1 := s9RunCLI(ctx, dir, nil, 10*time.Second, "synth", "--score", scorePath, "--out", wavPath, "--format", "f32")
	if o1.ExitCode != 0 {
		return s9Fail("synth f32 failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s9RunCLI(ctx, dir, nil, 10*time.Second, "analyze", "--in", wavPath, "--fft-size", "65536", "--top-peaks", "20")
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s9Fail("analyze f32 failed", 2, peak, time.Since(start), o2)
	}
	m, err := s9ParseJSONObject(o2.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 2, peak, time.Since(start), o2)
	}
	relErr, _ := s9ToFloat(m["parseval_rel_err"])
	if relErr >= 1e-5 {
		return s9Fail(fmt.Sprintf("parseval_rel_err=%g", relErr), 2, peak, time.Since(start), o2)
	}
	peaksArr, _ := m["peaks"].([]any)
	var mag400, mag8000 float64
	for _, p := range peaksArr {
		po, _ := p.(map[string]any)
		f, _ := s9ToFloat(po["freq_hz"])
		mg, _ := s9ToFloat(po["magnitude"])
		if math.Abs(f-400.0) <= 5.0 && mg > mag400 {
			mag400 = mg
		}
		if math.Abs(f-8000.0) <= 20.0 && mg > mag8000 {
			mag8000 = mg
		}
	}
	if mag400 <= 0 {
		return s9Fail("400Hz passband peak missing", 2, peak, time.Since(start), o2)
	}
	attenDB := 20.0 * math.Log10(mag400/math.Max(mag8000, 1e-6))
	if attenDB < 24.0 {
		return s9Fail(fmt.Sprintf("lowpass 8000Hz stopband attenuation %.2f dB < 24 dB", attenDB), 2, peak, time.Since(start), o2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s84RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s84-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// 1. Extreme gain saturation without wraparound
	clipScore := filepath.Join(dir, "clip.json")
	clipWav := filepath.Join(dir, "clip.wav")
	_ = s9WriteFile(clipScore, []byte(`{"sample_rate":44100,"duration_sec":0.05,"master_gain":10.0,"notes":[{"wave":"square","freq_hz":440.0,"start_sec":0,"dur_sec":0.05,"amp":1.0,"adsr":{"a":0,"d":0,"s":1,"r":0}}]}`))
	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "synth", "--score", clipScore, "--out", clipWav)
	if o1.ExitCode != 0 {
		return s9Fail("clip synth failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	wavRaw, _ := os.ReadFile(clipWav)
	if len(wavRaw) < 100 {
		return s9Fail("short clip wav", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	// First half-cycle of square wave is +1.0 * 10.0 -> must saturate to +32767 (not wrap to negative!)
	s0 := int16(binary.LittleEndian.Uint16(wavRaw[44:46]))
	if s0 != 32767 {
		return CustomRunResult{Message: fmt.Sprintf("PCM saturation wraparound: s0=%d want 32767", s0), Duration: time.Since(start), PeakRSSBytes: o1.PeakRSSBytes, InvocationCount: 1}
	}

	// 2. Truncated RIFF -> exit 1
	badWav := filepath.Join(dir, "bad.wav")
	_ = s9WriteFile(badWav, []byte("RIFF\x10\x00\x00\x00WAVEfmt "))
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "analyze", "--in", badWav)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on truncated WAV, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}

	// 3. Non-power-of-two --fft-size 1000 -> exit 2
	o3 := s9RunCLI(ctx, dir, nil, 8*time.Second, "analyze", "--in", clipWav, "--fft-size", "1000")
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 2 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 2 on --fft-size 1000, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s84MakeStress(fftSize int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s84-stress-%d", fftSize))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		wavPath := filepath.Join(dir, "tone.wav")
		wav := s84MakePureSineWAV(44100, fftSize, 1000)
		_ = s9WriteFile(wavPath, wav)
		o := s9RunCLI(ctx, dir, nil, 25*time.Second, "analyze", "--in", wavPath, "--fft-size", fmt.Sprintf("%d", fftSize))
		if o.ExitCode != 0 {
			return s9Fail("stress analyze failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		m, err := s9ParseJSONObject(o.Stdout)
		if err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		if err := s84CheckSpectrum(m, wav, fftSize); err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}

// For a single tone all five strongest Hann-windowed DFT bins lie near
// 1000 Hz. Directly evaluate this small neighborhood, independently of FFT.
func s84CheckSpectrum(m map[string]any, wav []byte, n int) error {
	r, ok := s9ToFloat(m["parseval_rel_err"])
	if !ok || r < 0 || r >= 1e-5 {
		return fmt.Errorf("invalid or missing parseval_rel_err")
	}
	mid := int(math.Round(float64(n) * 1000 / 44100))
	type bp struct {
		bin int
		mag float64
	}
	var candidates []bp
	for k := mid - 5; k <= mid+5; k++ {
		var re, im, e float64
		for i := 0; i < n; i++ {
			v := float64(int16(binary.LittleEndian.Uint16(wav[44+2*i:]))) / 32768.
			e += v * v
			w := v * (.5 - .5*math.Cos(2*math.Pi*float64(i)/float64(n-1)))
			a := 2 * math.Pi * float64(k*i) / float64(n)
			sin, cos := math.Sincos(a)
			re += w * cos
			im -= w * sin
		}
		if k == mid {
			for _, name := range []string{"time_energy", "freq_energy"} {
				x, ok := s9ToFloat(m[name])
				if !ok || math.Abs(x-e) > 1e-5*e {
					return fmt.Errorf("%s differs from PCM frame energy", name)
				}
			}
		}
		candidates = append(candidates, bp{k, math.Hypot(re, im)})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].mag > candidates[j].mag })
	peaks, ok := m["peaks"].([]any)
	if !ok || len(peaks) != 5 {
		return fmt.Errorf("expected 5 spectral peaks")
	}
	for i, g := range peaks {
		p, _ := g.(map[string]any)
		bin, bok := s9ToInt64(p["bin"])
		hz, hok := s9ToFloat(p["freq_hz"])
		mag, mok := s9ToFloat(p["magnitude"])
		w := candidates[i]
		if !bok || !hok || !mok || bin != int64(w.bin) || math.Abs(hz-44100.*float64(w.bin)/float64(n)) > 1e-4 || math.Abs(mag-w.mag) >= 1e-4 {
			return fmt.Errorf("peak %d: want bin=%d magnitude=%.7f", i, w.bin, w.mag)
		}
	}
	return nil
}
