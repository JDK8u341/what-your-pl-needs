package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	RegisterStage9()
}

// RegisterStage9 registers Stage 9 challenges (#81-#90) into the global registry.
func RegisterStage9() {
	Register(s81PtyEditor())
	Register(s82SvgRaster())
	Register(s83BvhRay())
	Register(s84WavFft())
	Register(s85ReactiveSheet())
	Register(s86Physics2d())
	Register(s87Rv32imEmu())
	Register(s88Elf64Audit())
	Register(s89ShmRingbuf())
	Register(s90CFfiBridge())
}

func s9Remaining(ctx CustomRunContext, fallback time.Duration) time.Duration {
	return s7CtxRemaining(ctx, fallback)
}

func s9RunCLI(ctx CustomRunContext, workDir string, stdin []byte, timeout time.Duration, args ...string) SubprocessOutcome {
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return SubprocessOutcome{ExitCode: -1, StartErr: ctx.Ctx.Err(), TimedOut: true}
	}
	argv := append(append([]string{}, ctx.BaseCmd...), args...)
	if workDir == "" {
		workDir = ctx.WorkDir
	}
	return ctx.RunProcess(argv, workDir, ctx.Env, stdin, s9Remaining(ctx, timeout))
}

func s9StartProc(ctx CustomRunContext, workDir string, timeout time.Duration, args ...string) (ManagedProc, error) {
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return nil, ctx.Ctx.Err()
	}
	argv := append(append([]string{}, ctx.BaseCmd...), args...)
	if workDir == "" {
		workDir = ctx.WorkDir
	}
	return ctx.StartManaged(ManagedProcSpec{
		Argv:           argv,
		CommandBaseDir: ctx.CommandBaseDir,
		WorkDir:        workDir,
		Env:            ctx.Env,
		UnsetEnv:       ctx.UnsetEnv,
		Timeout:        s9Remaining(ctx, timeout),
	})
}

func s9MakeDir(ctx CustomRunContext, name string) (string, func(), error) {
	base := ctx.WorkDir
	if base == "" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "wypn-s9-"+name+"-*")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func s9WriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func s9ParseJSONObject(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(data)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("decode JSON object (%q): %w", strings.TrimSpace(string(data)), err)
	}
	return m, nil
}

func s9ToFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	default:
		return 0, false
	}
}

func s9ToInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		i, err := x.Int64()
		if err == nil {
			return i, true
		}
		f, err := x.Float64()
		return int64(f), err == nil
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}

func s9Fail(msg string, inv int, peak uint64, dur time.Duration, out SubprocessOutcome) CustomRunResult {
	return CustomRunResult{
		Passed:          false,
		Message:         msg,
		ExitCode:        out.ExitCode,
		TimedOut:        out.TimedOut,
		Duration:        dur,
		PeakRSSBytes:    s7MaxU64(peak, out.PeakRSSBytes),
		InvocationCount: inv,
		ActualBytes:     out.Stdout,
		Stderr:          out.Stderr,
	}
}

func s9DecodePNG(path string) (*image.NRGBA, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return s9DecodePNGBytes(raw)
}

func s9DecodePNGBytes(raw []byte) (*image.NRGBA, error) {
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	nrgba := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			c := img.At(b.Min.X+x, b.Min.Y+y)
			r, g, bl, a := c.RGBA()
			var nr, ng, nb, na uint8
			na = uint8(a >> 8)
			if a > 0 {
				nr = uint8((r * 255) / a)
				ng = uint8((g * 255) / a)
				nb = uint8((bl * 255) / a)
			}
			off := y*nrgba.Stride + x*4
			nrgba.Pix[off] = nr
			nrgba.Pix[off+1] = ng
			nrgba.Pix[off+2] = nb
			nrgba.Pix[off+3] = na
		}
	}
	return nrgba, nil
}

func s9ImageMetrics(a, b *image.NRGBA) (psnr, ssim, rmse float64, err error) {
	if a.Bounds().Dx() != b.Bounds().Dx() || a.Bounds().Dy() != b.Bounds().Dy() {
		return 0, 0, 1, fmt.Errorf("image size mismatch %v vs %v", a.Bounds(), b.Bounds())
	}
	w, h := a.Bounds().Dx(), a.Bounds().Dy()
	n := float64(w * h * 4)
	var mseSum float64
	var meanA, meanB float64
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o1 := y*a.Stride + x*4
			o2 := y*b.Stride + x*4
			for c := 0; c < 4; c++ {
				v1 := float64(a.Pix[o1+c]) / 255.0
				v2 := float64(b.Pix[o2+c]) / 255.0
				d := v1 - v2
				mseSum += d * d
				meanA += v1
				meanB += v2
			}
		}
	}
	mse := mseSum / n
	rmse = math.Sqrt(mse)
	if mse < 1e-12 {
		psnr = 99.0
	} else {
		psnr = 10.0 * math.Log10(1.0/mse)
	}
	meanA /= n
	meanB /= n
	var varA, varB, covAB float64
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o1 := y*a.Stride + x*4
			o2 := y*b.Stride + x*4
			for c := 0; c < 4; c++ {
				d1 := float64(a.Pix[o1+c])/255.0 - meanA
				d2 := float64(b.Pix[o2+c])/255.0 - meanB
				varA += d1 * d1
				varB += d2 * d2
				covAB += d1 * d2
			}
		}
	}
	varA /= n
	varB /= n
	covAB /= n
	const c1 = 0.01 * 0.01
	const c2 = 0.03 * 0.03
	ssim = ((2*meanA*meanB + c1) * (2*covAB + c2)) / ((meanA*meanA + meanB*meanB + c1) * (varA + varB + c2))
	return psnr, ssim, rmse, nil
}
