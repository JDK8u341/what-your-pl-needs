package audiox

import (
	"errors"
	"fmt"
	"math"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

// FilterType selects Biquad IIR filter response.
type FilterType uint8

const (
	FilterNone FilterType = iota
	FilterLowpass
	FilterHighpass
	FilterBandpass
)

// BiquadFilter implements a Direct Form II-T 2nd-order IIR filter.
type BiquadFilter struct {
	b0, b1, b2 float64
	a1, a2     float64
	z1, z2     float64
}

// NewBiquadFilter computes Audio EQ Cookbook coefficients for the given filter parameters.
func NewBiquadFilter(ft FilterType, sampleRate, cutoffHz, q float64) (*BiquadFilter, error) {
	if ft == FilterNone {
		return &BiquadFilter{b0: 1}, nil
	}
	if sampleRate < 8000 {
		return nil, errors.New("audiox: sample_rate must be >= 8000")
	}
	if cutoffHz <= 0 || cutoffHz >= sampleRate*0.5 {
		return nil, fmt.Errorf("audiox: cutoff_hz %g must be in (0, %g)", cutoffHz, sampleRate*0.5)
	}
	if q <= 0 {
		return nil, errors.New("audiox: filter q must be > 0")
	}

	w0 := 2.0 * math.Pi * cutoffHz / sampleRate
	cw0 := math.Cos(w0)
	sw0 := math.Sin(w0)
	alpha := sw0 / (2.0 * q)

	var b0, b1, b2, a0, a1, a2 float64
	switch ft {
	case FilterLowpass:
		b0 = (1.0 - cw0) * 0.5
		b1 = 1.0 - cw0
		b2 = (1.0 - cw0) * 0.5
		a0 = 1.0 + alpha
		a1 = -2.0 * cw0
		a2 = 1.0 - alpha
	case FilterHighpass:
		b0 = (1.0 + cw0) * 0.5
		b1 = -(1.0 + cw0)
		b2 = (1.0 + cw0) * 0.5
		a0 = 1.0 + alpha
		a1 = -2.0 * cw0
		a2 = 1.0 - alpha
	case FilterBandpass:
		b0 = alpha
		b1 = 0
		b2 = -alpha
		a0 = 1.0 + alpha
		a1 = -2.0 * cw0
		a2 = 1.0 - alpha
	}

	invA0 := 1.0 / a0
	return &BiquadFilter{
		b0: b0 * invA0,
		b1: b1 * invA0,
		b2: b2 * invA0,
		a1: a1 * invA0,
		a2: a2 * invA0,
	}, nil
}

// Process processes one sample using Direct Form II Transposed for superior numerical stability.
func (f *BiquadFilter) Process(x float64) float64 {
	y := f.b0*x + f.z1
	f.z1 = f.b1*x - f.a1*y + f.z2
	f.z2 = f.b2*x - f.a2*y
	if math.IsNaN(y) || math.IsInf(y, 0) {
		f.z1 = 0
		f.z2 = 0
		return 0
	}
	return y
}

// ADSR specifies Attack, Decay, Sustain level, Release durations.
type ADSR struct {
	A, D, S, R float64
}

// Note describes one polyphonic synthesizer note event.
type Note struct {
	Wave     string
	FreqHz   float64
	StartSec float64
	DurSec   float64
	Amp      float64
	ADSR     ADSR
}

// FilterSpec configures an optional master Biquad filter.
type FilterSpec struct {
	Type     FilterType
	CutoffHz float64
	Q        float64
}

// Score describes a JSON polyphonic synthesizer score.
type Score struct {
	SampleRate  uint32
	DurationSec float64
	MasterGain  float64
	Filter      *FilterSpec
	Notes       []Note
}

// ParseScoreJSON parses a #84 JSON score via #11 jsonx.
func ParseScoreJSON(data []byte) (*Score, error) {
	root, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		return nil, fmt.Errorf("score json: %w", err)
	}
	if root == nil || root.Kind != jsonx.KindObject {
		return nil, errors.New("score json: root must be object")
	}

	sc := &Score{
		SampleRate: 44100,
		MasterGain: 1.0,
	}
	if v, ok := root.ObjGet("sample_rate"); ok {
		f, err := v.Float64()
		if err != nil || f < 8000 || f > 384000 {
			return nil, errors.New("invalid sample_rate (must be >= 8000)")
		}
		sc.SampleRate = uint32(math.Round(f))
	}
	if v, ok := root.ObjGet("duration_sec"); ok {
		f, err := v.Float64()
		if err != nil || f <= 0 {
			return nil, errors.New("invalid duration_sec")
		}
		sc.DurationSec = f
	} else {
		return nil, errors.New("score missing duration_sec")
	}
	if v, ok := root.ObjGet("master_gain"); ok {
		f, err := v.Float64()
		if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, errors.New("invalid master_gain")
		}
		sc.MasterGain = f
	}

	if fv, ok := root.ObjGet("filter"); ok && fv.Kind != jsonx.KindNull {
		if fv.Kind != jsonx.KindObject {
			return nil, errors.New("filter must be object")
		}
		fs := &FilterSpec{Q: 0.70710678}
		tv, ok := fv.ObjGet("type")
		if !ok || tv.Kind != jsonx.KindString {
			return nil, errors.New("filter missing type")
		}
		switch tv.Str {
		case "lowpass":
			fs.Type = FilterLowpass
		case "highpass":
			fs.Type = FilterHighpass
		case "bandpass":
			fs.Type = FilterBandpass
		default:
			return nil, fmt.Errorf("unknown filter type %q", tv.Str)
		}
		cv, ok := fv.ObjGet("cutoff_hz")
		if !ok {
			return nil, errors.New("filter missing cutoff_hz")
		}
		cf, err := cv.Float64()
		if err != nil {
			return nil, err
		}
		fs.CutoffHz = cf
		if qv, ok := fv.ObjGet("q"); ok {
			qf, err := qv.Float64()
			if err != nil {
				return nil, err
			}
			fs.Q = qf
		}
		if _, err := NewBiquadFilter(fs.Type, float64(sc.SampleRate), fs.CutoffHz, fs.Q); err != nil {
			return nil, err
		}
		sc.Filter = fs
	}

	if nv, ok := root.ObjGet("notes"); ok {
		if nv.Kind != jsonx.KindArray {
			return nil, errors.New("notes must be array")
		}
		for _, item := range nv.Arr {
			if item.Kind != jsonx.KindObject {
				return nil, errors.New("note must be object")
			}
			note := Note{Wave: "sine", Amp: 0.5, ADSR: ADSR{A: 0.005, D: 0.01, S: 1.0, R: 0.005}}
			if wv, ok := item.ObjGet("wave"); ok {
				if wv.Kind != jsonx.KindString {
					return nil, errors.New("note.wave must be string")
				}
				switch wv.Str {
				case "sine", "saw", "square", "triangle":
					note.Wave = wv.Str
				default:
					return nil, fmt.Errorf("unsupported waveform %q", wv.Str)
				}
			}
			fv, ok := item.ObjGet("freq_hz")
			if !ok {
				return nil, errors.New("note missing freq_hz")
			}
			freq, err := fv.Float64()
			if err != nil || freq <= 0 || math.IsNaN(freq) || math.IsInf(freq, 0) {
				return nil, errors.New("note freq_hz must be > 0")
			}
			note.FreqHz = freq
			if sv, ok := item.ObjGet("start_sec"); ok {
				f, err := sv.Float64()
				if err != nil || f < 0 {
					return nil, errors.New("invalid start_sec")
				}
				note.StartSec = f
			}
			if dv, ok := item.ObjGet("dur_sec"); ok {
				f, err := dv.Float64()
				if err != nil || f < 0 {
					return nil, errors.New("invalid dur_sec")
				}
				note.DurSec = f
			}
			if av, ok := item.ObjGet("amp"); ok {
				f, err := av.Float64()
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					return nil, errors.New("invalid amp")
				}
				note.Amp = f
			}
			if ev, ok := item.ObjGet("adsr"); ok && ev.Kind == jsonx.KindObject {
				if a, ok := ev.ObjGet("a"); ok {
					note.ADSR.A, _ = a.Float64()
				}
				if d, ok := ev.ObjGet("d"); ok {
					note.ADSR.D, _ = d.Float64()
				}
				if s, ok := ev.ObjGet("s"); ok {
					note.ADSR.S, _ = s.Float64()
				}
				if r, ok := ev.ObjGet("r"); ok {
					note.ADSR.R, _ = r.Float64()
				}
			}
			sc.Notes = append(sc.Notes, note)
		}
	}
	return sc, nil
}

// SynthesizeScore synthesizes a polyphonic Score into mono float64 samples.
func SynthesizeScore(sc *Score) ([]float64, error) {
	if sc == nil {
		return nil, errors.New("audiox: nil score")
	}
	sr := float64(sc.SampleRate)
	totalSamples := int(math.Round(sc.DurationSec * sr))
	if totalSamples <= 0 {
		return nil, errors.New("audiox: zero duration")
	}
	buf := make([]float64, totalSamples)

	for _, note := range sc.Notes {
		if note.DurSec <= 0 || note.Amp == 0 {
			continue
		}
		startIdx := int(math.Round(note.StartSec * sr))
		noteDurSamples := int(math.Round(note.DurSec * sr))
		relSamples := int(math.Round(note.ADSR.R * sr))
		endIdx := startIdx + noteDurSamples + relSamples
		if startIdx < 0 {
			startIdx = 0
		}
		if endIdx > totalSamples {
			endIdx = totalSamples
		}
		phaseStep := note.FreqHz / sr
		phase := 0.0
		for i := startIdx; i < endIdx; i++ {
			tNote := float64(i-startIdx) / sr
			env := adsrEnv(tNote, note.DurSec, note.ADSR)
			osc := evalOsc(note.Wave, phase)
			buf[i] += osc * note.Amp * env
			phase += phaseStep
			if phase >= 1.0 {
				phase -= math.Floor(phase)
			}
		}
	}

	var flt *BiquadFilter
	if sc.Filter != nil {
		var err error
		flt, err = NewBiquadFilter(sc.Filter.Type, sr, sc.Filter.CutoffHz, sc.Filter.Q)
		if err != nil {
			return nil, err
		}
	}

	for i := 0; i < totalSamples; i++ {
		s := buf[i]
		if flt != nil {
			s = flt.Process(s)
		}
		s *= sc.MasterGain
		if math.IsNaN(s) || math.IsInf(s, 0) {
			s = 0
		}
		if s > 1.0 {
			s = 1.0
		} else if s < -1.0 {
			s = -1.0
		}
		buf[i] = s
	}
	return buf, nil
}

func evalOsc(wave string, phase float64) float64 {
	switch wave {
	case "sine":
		return math.Sin(2.0 * math.Pi * phase)
	case "saw":
		return 2.0*phase - 1.0
	case "square":
		if phase < 0.5 {
			return 1.0
		}
		return -1.0
	case "triangle":
		if phase < 0.25 {
			return 4.0 * phase
		}
		if phase < 0.75 {
			return 2.0 - 4.0*phase
		}
		return 4.0*phase - 4.0
	default:
		return 0
	}
}

func adsrEnv(t, dur float64, e ADSR) float64 {
	if t < 0 {
		return 0
	}
	s := e.S
	if s < 0 {
		s = 0
	} else if s > 1 {
		s = 1
	}
	if t < dur {
		if e.A > 0 && t < e.A {
			return t / e.A
		}
		tDec := t - e.A
		if e.D > 0 && tDec < e.D {
			return 1.0 - (1.0-s)*(tDec/e.D)
		}
		return s
	}
	// Release phase
	if e.R <= 0 {
		return 0
	}
	tRel := t - dur
	if tRel >= e.R {
		return 0
	}
	// Release starts from current envelope level at t=dur
	atDur := s
	if e.A > 0 && dur < e.A {
		atDur = dur / e.A
	} else if e.D > 0 && dur-e.A < e.D {
		atDur = 1.0 - (1.0-s)*((dur-e.A)/e.D)
	}
	return atDur * (1.0 - tRel/e.R)
}
