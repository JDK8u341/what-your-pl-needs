package audiox

import (
	"errors"
	"math"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

// IsPowerOfTwo checks if n >= 1 is a power of two.
func IsPowerOfTwo(n int) bool {
	return n >= 1 && (n&(n-1)) == 0
}

// Radix2FFT performs an in-place O(N log N) Cooley-Tukey Radix-2 FFT.
// If invert is true, computes the inverse FFT (divided by N).
func Radix2FFT(re, im []float64, invert bool) error {
	n := len(re)
	if n != len(im) || !IsPowerOfTwo(n) {
		return errors.New("audiox: FFT length must be equal power of two")
	}
	if n == 1 {
		return nil
	}

	// Bit-reversal permutation
	j := 0
	for i := 1; i < n; i++ {
		bit := n >> 1
		for (j & bit) != 0 {
			j ^= bit
			bit >>= 1
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}

	sign := -1.0
	if invert {
		sign = 1.0
	}
	for length := 2; length <= n; length <<= 1 {
		half := length >> 1
		ang := sign * (2.0 * math.Pi / float64(length))
		wlenRe := math.Cos(ang)
		wlenIm := math.Sin(ang)
		for start := 0; start < n; start += length {
			wRe, wIm := 1.0, 0.0
			for k := 0; k < half; k++ {
				uRe := re[start+k]
				uIm := im[start+k]
				vRe := re[start+k+half]
				vIm := im[start+k+half]
				tRe := wRe*vRe - wIm*vIm
				tIm := wRe*vIm + wIm*vRe
				re[start+k] = uRe + tRe
				im[start+k] = uIm + tIm
				re[start+k+half] = uRe - tRe
				im[start+k+half] = uIm - tIm
				nextWRe := wRe*wlenRe - wIm*wlenIm
				wIm = wRe*wlenIm + wIm*wlenRe
				wRe = nextWRe
			}
		}
	}

	if invert {
		invN := 1.0 / float64(n)
		for i := 0; i < n; i++ {
			re[i] *= invN
			im[i] *= invN
		}
	}
	return nil
}

// InverseFFT computes the inverse Radix-2 FFT.
func InverseFFT(re, im []float64) error {
	return Radix2FFT(re, im, true)
}

// Peak represents a spectral peak bin.
type Peak struct {
	Bin       int
	FreqHz    float64
	Magnitude float64
}

// AnalysisReport holds spectral and Parseval energy verification metrics.
type AnalysisReport struct {
	SampleRate     uint32
	NumSamples     int
	FFTSize        int
	TimeEnergy     float64
	FreqEnergy     float64
	ParsevalRelErr float64
	Peaks          []Peak
}

// Analyze performs Parseval energy validation, Hann-windowed peak detection, and optional STFT spectrogram.
func Analyze(wav *WAVData, fftSize, hop, topK int, wantSpec bool) (*AnalysisReport, *pngx.Image, error) {
	if wav == nil {
		return nil, nil, errors.New("audiox: nil WAVData")
	}
	if fftSize == 0 {
		n := len(wav.Mono)
		p := 16
		for p*2 <= n && p*2 <= 65536 {
			p *= 2
		}
		fftSize = p
	}
	if fftSize < 16 || fftSize > 65536 || !IsPowerOfTwo(fftSize) {
		return nil, nil, errors.New("audiox: fft-size must be a power of 2 in [16..65536]")
	}
	if topK <= 0 {
		topK = 5
	}
	if hop <= 0 {
		hop = fftSize / 4
		if hop < 1 {
			hop = 1
		}
	}

	// 1. Unwindowed Parseval energy check over first fftSize samples (zero-padded if shorter)
	re := make([]float64, fftSize)
	im := make([]float64, fftSize)
	copyCount := len(wav.Mono)
	if copyCount > fftSize {
		copyCount = fftSize
	}
	timeE := 0.0
	for i := 0; i < copyCount; i++ {
		x := wav.Mono[i]
		re[i] = x
		timeE += x * x
	}
	if err := Radix2FFT(re, im, false); err != nil {
		return nil, nil, err
	}
	freqSum := 0.0
	for k := 0; k < fftSize; k++ {
		freqSum += re[k]*re[k] + im[k]*im[k]
	}
	freqE := freqSum / float64(fftSize)
	denom := math.Max(timeE, 1e-18)
	relErr := math.Abs(timeE-freqE) / denom

	// 2. Hann-windowed magnitude spectrum for peak finding
	for i := 0; i < fftSize; i++ {
		im[i] = 0
		if i < copyCount {
			w := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fftSize-1)))
			re[i] = wav.Mono[i] * w
		} else {
			re[i] = 0
		}
	}
	if err := Radix2FFT(re, im, false); err != nil {
		return nil, nil, err
	}

	half := fftSize / 2
	bins := make([]Peak, half+1)
	for k := 0; k <= half; k++ {
		mag := math.Hypot(re[k], im[k])
		bins[k] = Peak{
			Bin:       k,
			FreqHz:    float64(k) * float64(wav.SampleRate) / float64(fftSize),
			Magnitude: mag,
		}
	}
	sortx.SortStable(bins, func(a, b Peak) int {
		if a.Magnitude > b.Magnitude {
			return -1
		}
		if a.Magnitude < b.Magnitude {
			return 1
		}
		if a.Bin < b.Bin {
			return -1
		}
		if a.Bin > b.Bin {
			return 1
		}
		return 0
	})
	if topK > len(bins) {
		topK = len(bins)
	}
	peaks := make([]Peak, topK)
	copy(peaks, bins[:topK])

	var specImg *pngx.Image
	if wantSpec {
		specImg = buildSpectrogramPNG(wav.Mono, fftSize, hop)
	}

	return &AnalysisReport{
		SampleRate:     wav.SampleRate,
		NumSamples:     len(wav.Mono),
		FFTSize:        fftSize,
		TimeEnergy:     timeE,
		FreqEnergy:     freqE,
		ParsevalRelErr: relErr,
		Peaks:          peaks,
	}, specImg, nil
}

func buildSpectrogramPNG(samples []float64, fftSize, hop int) *pngx.Image {
	nFrames := 1
	if len(samples) > fftSize {
		nFrames = 1 + (len(samples)-fftSize)/hop
	}
	if nFrames > 2048 {
		nFrames = 2048
	}
	height := fftSize/2 + 1
	if height > 512 {
		height = 512
	}
	rgba := make([]byte, nFrames*height*4)
	re := make([]float64, fftSize)
	im := make([]float64, fftSize)
	hann := make([]float64, fftSize)
	for i := 0; i < fftSize; i++ {
		hann[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(fftSize-1)))
	}

	binsPerRow := float64(fftSize/2) / float64(height)
	for col := 0; col < nFrames; col++ {
		start := col * hop
		for i := 0; i < fftSize; i++ {
			im[i] = 0
			if start+i < len(samples) {
				re[i] = samples[start+i] * hann[i]
			} else {
				re[i] = 0
			}
		}
		_ = Radix2FFT(re, im, false)
		for row := 0; row < height; row++ {
			bin := int(float64(height-1-row) * binsPerRow)
			if bin > fftSize/2 {
				bin = fftSize / 2
			}
			mag := math.Hypot(re[bin], im[bin])
			db := 20.0 * math.Log10(mag/float64(fftSize)+1e-6)
			norm := (db + 100.0) / 100.0
			if norm < 0 {
				norm = 0
			} else if norm > 1 {
				norm = 1
			}
			v := uint8(math.Round(norm * 255.0))
			off := (row*nFrames + col) * 4
			rgba[off] = v
			rgba[off+1] = v
			rgba[off+2] = v
			rgba[off+3] = 255
		}
	}
	return &pngx.Image{
		Width:  nFrames,
		Height: height,
		RGBA:   rgba,
	}
}

// ReportToJSON encodes AnalysisReport into canonical #11 jsonx.Value.
func ReportToJSON(rep *AnalysisReport) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("sample_rate", jsonx.UintVal(uint64(rep.SampleRate)))
	obj.ObjSet("num_samples", jsonx.IntVal(int64(rep.NumSamples)))
	obj.ObjSet("fft_size", jsonx.IntVal(int64(rep.FFTSize)))
	obj.ObjSet("time_energy", jsonx.FloatVal(rep.TimeEnergy))
	obj.ObjSet("freq_energy", jsonx.FloatVal(rep.FreqEnergy))
	obj.ObjSet("parseval_rel_err", jsonx.FloatVal(rep.ParsevalRelErr))
	arr := make([]*jsonx.Value, len(rep.Peaks))
	for i, pk := range rep.Peaks {
		pObj := jsonx.ObjectVal()
		pObj.ObjSet("bin", jsonx.IntVal(int64(pk.Bin)))
		pObj.ObjSet("freq_hz", jsonx.FloatVal(pk.FreqHz))
		pObj.ObjSet("magnitude", jsonx.FloatVal(pk.Magnitude))
		arr[i] = pObj
	}
	obj.ObjSet("peaks", jsonx.ArrayVal(arr))
	return obj
}
