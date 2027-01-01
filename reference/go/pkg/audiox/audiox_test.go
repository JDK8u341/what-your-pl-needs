package audiox

import (
	"math"
	"testing"
)

func TestSynthWAVParsevalAndFFT65536(t *testing.T) {
	scoreJSON := `{
		"sample_rate": 44100,
		"duration_sec": 1.5,
		"master_gain": 0.8,
		"filter": {"type": "lowpass", "cutoff_hz": 2000.0, "q": 0.70710678},
		"notes": [
			{"wave": "sine", "freq_hz": 440.0, "start_sec": 0.0, "dur_sec": 1.5, "amp": 0.5, "adsr": {"a": 0.005, "d": 0.01, "s": 1.0, "r": 0.01}},
			{"wave": "sine", "freq_hz": 8000.0, "start_sec": 0.0, "dur_sec": 1.5, "amp": 0.5, "adsr": {"a": 0.005, "d": 0.01, "s": 1.0, "r": 0.01}}
		]
	}`
	sc, err := ParseScoreJSON([]byte(scoreJSON))
	if err != nil {
		t.Fatalf("ParseScoreJSON: %v", err)
	}
	samples, err := SynthesizeScore(sc)
	if err != nil {
		t.Fatalf("SynthesizeScore: %v", err)
	}
	wavBytes, err := EncodeWAV(samples, sc.SampleRate, FormatPCM16)
	if err != nil {
		t.Fatalf("EncodeWAV: %v", err)
	}
	dec, err := DecodeWAV(wavBytes)
	if err != nil {
		t.Fatalf("DecodeWAV: %v", err)
	}
	rep, spec, err := Analyze(dec, 65536, 16384, 5, true)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.ParsevalRelErr > 1e-10 {
		t.Fatalf("ParsevalRelErr = %g, want < 1e-10", rep.ParsevalRelErr)
	}
	if math.Abs(rep.Peaks[0].FreqHz-440.0) > 1.0 {
		t.Fatalf("top peak freq = %g Hz, want ~440 Hz", rep.Peaks[0].FreqHz)
	}
	if spec == nil || spec.Width < 1 || spec.Height < 1 {
		t.Fatalf("expected valid spectrogram image")
	}
}
