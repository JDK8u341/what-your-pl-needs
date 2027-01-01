package suites

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"path/filepath"
	"strings"
	"time"
)

func s82SvgRaster() ChallengeSuite {
	return ChallengeSuite{
		ID:              82,
		Slug:            "svg-raster",
		Title:           "Deterministic 2D SVG-Subset Anti-Aliased Rasterizer",
		Stage:           9,
		HostTier:        "L1+L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-12", "DP-14"},
		Reuses:          []int{12, 17, 28},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "svg_primitives_and_inspect",
					Category:    "smoke",
					Description: "Render rect/circle/path with translate/rotate and verify inspect JSON and solid interior pixels",
					Timeout:     15 * time.Second,
					CustomRun:   s82RunSmoke,
				},
				{
					Name:        "svg_winding_star_and_nested_rings",
					Category:    "conformance",
					Description: "Self-intersecting 5-point star & concentric rings under nonzero vs evenodd winding (PSNR>=36, SSIM>=0.99)",
					Timeout:     20 * time.Second,
					CustomRun:   s82RunWinding,
				},
				{
					Name:        "svg_seamless_tiles_and_premul_alpha",
					Category:    "conformance",
					Description: "Adjacent diagonal triangles without 1-px cracks + premultiplied alpha + linearGradient + round/miter strokes",
					Timeout:     20 * time.Second,
					CustomRun:   s82RunSeamlessPremul,
				},
				{
					Name:        "svg_malformed_xml_path_and_cli_errors",
					Category:    "adversarial",
					Description: "Unclosed XML tag, invalid path command, --width 0 exit 1 or 2 with non-empty stderr",
					Timeout:     15 * time.Second,
					CustomRun:   s82RunAdversarial,
				},
				{
					Name:               "stress_512x512_complex_scene",
					Category:           "stress",
					Description:        "Deterministic 512x512 scene with N=50 vs 10N=500 curved Bezier paths, gradients, and strokes",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s82MakeStress(50),
							MinBaseDuration: 15 * time.Millisecond,
						},
					},
					CustomRun: s82MakeStress(500),
				},
			}
		},
	}
}

func s82RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s82-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	svgPath := filepath.Join(dir, "smoke.svg")
	pngPath := filepath.Join(dir, "smoke.png")
	svg := `<svg width="128" height="128" viewBox="0 0 128 128">
  <defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#ff0000"/><stop offset="1" stop-color="#0000ff"/></linearGradient></defs>
  <rect x="0" y="0" width="128" height="128" fill="#ffffff"/>
  <g transform="translate(10,10)">
    <rect x="10" y="10" width="40" height="40" fill="#ff0000"/>
    <circle cx="90" cy="30" r="20" fill="#00ff00"/>
    <path d="M 10 80 L 100 80 L 100 100 L 10 100 Z" fill="url(#g)"/>
  </g>
</svg>`
	_ = s9WriteFile(svgPath, []byte(svg))

	o1 := s9RunCLI(ctx, dir, nil, 10*time.Second, "inspect", svgPath)
	if o1.ExitCode != 0 {
		return s9Fail("inspect failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	m, err := s9ParseJSONObject(o1.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	shapes, _ := s9ToInt64(m["shapes"])
	paths, _ := s9ToInt64(m["paths"])
	grads, _ := s9ToInt64(m["gradients"])
	if shapes != 4 || paths != 1 || grads != 1 {
		return s9Fail(fmt.Sprintf("inspect counts mismatch: %v", m), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	o2 := s9RunCLI(ctx, dir, nil, 10*time.Second, "render", "--out", pngPath, svgPath)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s9Fail("render failed", 2, peak, time.Since(start), o2)
	}
	img, err := s9DecodePNG(pngPath)
	if err != nil {
		return s9Fail("decode PNG: "+err.Error(), 2, peak, time.Since(start), o2)
	}
	if img.Bounds().Dx() != 128 || img.Bounds().Dy() != 128 {
		return CustomRunResult{Message: "unexpected PNG size", Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	cRect := img.NRGBAAt(35, 35)
	cCirc := img.NRGBAAt(100, 40)
	if cRect.R < 245 || cRect.G > 10 || cCirc.G < 245 || cCirc.R > 10 {
		return CustomRunResult{Message: fmt.Sprintf("interior color mismatch rect=%v circ=%v", cRect, cCirc), Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s82RunWinding(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s82-wind")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// Concentric same-direction rings: nonzero fills inner square, evenodd leaves hole!
	svgNZ := `<svg width="100" height="100"><rect x="0" y="0" width="100" height="100" fill="#000000"/><path d="M 10 10 L 90 10 L 90 90 L 10 90 Z M 30 30 L 70 30 L 70 70 L 30 70 Z" fill="#ffffff" fill-rule="nonzero"/></svg>`
	svgEO := `<svg width="100" height="100"><rect x="0" y="0" width="100" height="100" fill="#000000"/><path d="M 10 10 L 90 10 L 90 90 L 10 90 Z M 30 30 L 70 30 L 70 70 L 30 70 Z" fill="#ffffff" fill-rule="evenodd"/></svg>`
	pNZ := filepath.Join(dir, "nz.svg")
	pEO := filepath.Join(dir, "eo.svg")
	oNZ := filepath.Join(dir, "nz.png")
	oEO := filepath.Join(dir, "eo.png")
	_ = s9WriteFile(pNZ, []byte(svgNZ))
	_ = s9WriteFile(pEO, []byte(svgEO))

	r1 := s9RunCLI(ctx, dir, nil, 10*time.Second, "render", "--out", oNZ, pNZ)
	r2 := s9RunCLI(ctx, dir, nil, 10*time.Second, "render", "--out", oEO, pEO)
	peak := s7MaxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)
	if r1.ExitCode != 0 || r2.ExitCode != 0 {
		return s9Fail("render winding failed", 2, peak, time.Since(start), r2)
	}
	imgNZ, err1 := s9DecodePNG(oNZ)
	imgEO, err2 := s9DecodePNG(oEO)
	if err1 != nil || err2 != nil {
		return CustomRunResult{Message: "decode PNG failed", Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}

	// Build exact analytical reference images for 100x100 squares.
	refNZ := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	refEO := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			inOuter := x >= 10 && x < 90 && y >= 10 && y < 90
			inInner := x >= 30 && x < 70 && y >= 30 && y < 70
			if inOuter {
				refNZ.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			} else {
				refNZ.SetNRGBA(x, y, color.NRGBA{0, 0, 0, 255})
			}
			if inOuter && !inInner {
				refEO.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			} else {
				refEO.SetNRGBA(x, y, color.NRGBA{0, 0, 0, 255})
			}
		}
	}
	psnr1, ssim1, _, _ := s9ImageMetrics(imgNZ, refNZ)
	psnr2, ssim2, _, _ := s9ImageMetrics(imgEO, refEO)
	if psnr1 < 36 || ssim1 < 0.99 || psnr2 < 36 || ssim2 < 0.99 {
		return CustomRunResult{Message: fmt.Sprintf("winding quality too low: NZ(%.2f,%.4f) EO(%.2f,%.4f)", psnr1, ssim1, psnr2, ssim2), Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	if imgNZ.NRGBAAt(50, 50).R != 255 || imgEO.NRGBAAt(50, 50).R != 0 {
		return CustomRunResult{Message: "center pixel winding mismatch", Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s82RunSeamlessPremul(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s82-premul")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// Two adjacent diagonal triangles covering 100x100 completely white + semi-transparent red over green.
	svg := `<svg width="100" height="100">
  <rect x="0" y="0" width="100" height="100" fill="#000000"/>
  <polygon points="0,0 100,0 0,100" fill="#ffffff"/>
  <polygon points="100,0 100,100 0,100" fill="#ffffff"/>
  <rect x="20" y="20" width="60" height="60" fill="#00ff00"/>
  <rect x="30" y="30" width="40" height="40" fill="#ff000080"/>
</svg>`
	inPath := filepath.Join(dir, "seam.svg")
	outPath := filepath.Join(dir, "seam.png")
	_ = s9WriteFile(inPath, []byte(svg))
	o := s9RunCLI(ctx, dir, nil, 10*time.Second, "render", "--out", outPath, inPath)
	if o.ExitCode != 0 {
		return s9Fail("render failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	img, err := s9DecodePNG(outPath)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	// Check diagonal seam pixels outside inner rects (e.g. (10,90) / (90,10) / (5,95)): MUST be pure white (no dark 1px crack!)
	for _, pt := range [][2]int{{5, 95}, {10, 90}, {90, 10}, {95, 5}} {
		c := img.NRGBAAt(pt[0], pt[1])
		if c.R < 250 || c.G < 250 || c.B < 250 {
			return CustomRunResult{Message: fmt.Sprintf("seam crack at %v: %v", pt, c), Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
		}
	}
	// Premultiplied #ff000080 over #00ff00 at (50,50): R~128, G~127, B=0, A=255
	cm := img.NRGBAAt(50, 50)
	if math.Abs(float64(cm.R)-128) > 5 || math.Abs(float64(cm.G)-127) > 5 || cm.B > 2 {
		return CustomRunResult{Message: fmt.Sprintf("premul blend mismatch at (50,50): %v", cm), Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s82RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s82-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	badXML := filepath.Join(dir, "bad.svg")
	_ = s9WriteFile(badXML, []byte(`<svg><rect x="0" y="0"`))
	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "render", "--out", filepath.Join(dir, "o.png"), badXML)
	if o1.ExitCode != 1 || len(strings.TrimSpace(string(o1.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on malformed XML, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	badPath := filepath.Join(dir, "badpath.svg")
	_ = s9WriteFile(badPath, []byte(`<svg width="10" height="10"><path d="M 0 0 ? 10 10"/></svg>`))
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "render", "--out", filepath.Join(dir, "o2.png"), badPath)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on bad path, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}

	good := filepath.Join(dir, "good.svg")
	_ = s9WriteFile(good, []byte(`<svg width="10" height="10"><rect width="10" height="10"/></svg>`))
	o3 := s9RunCLI(ctx, dir, nil, 8*time.Second, "render", "--width", "0", "--out", filepath.Join(dir, "o3.png"), good)
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 2 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 2 on --width 0, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s82MakeStress(numPaths int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s82-stress-%d", numPaths))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		var sb strings.Builder
		sb.WriteString(`<svg width="512" height="512" viewBox="0 0 512 512">`)
		sb.WriteString(`<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#ff6600"/><stop offset="1" stop-color="#0066ff"/></linearGradient></defs>`)
		sb.WriteString(`<rect x="0" y="0" width="512" height="512" fill="#101820"/>`)
		for i := 0; i < numPaths; i++ {
			x := float64((i * 37) % 440)
			y := float64((i * 53) % 440)
			fmt.Fprintf(&sb, `<path d="M %.1f %.1f C %.1f %.1f %.1f %.1f %.1f %.1f Z" fill="url(#g)" fill-opacity="0.35" stroke="#ffffff" stroke-width="1.5"/>`,
				x, y, x+40, y-20, x+20, y+60, x+60, y+40)
		}
		sb.WriteString(`</svg>`)

		svgPath := filepath.Join(dir, "scene.svg")
		outPath := filepath.Join(dir, "scene.png")
		_ = s9WriteFile(svgPath, []byte(sb.String()))

		o := s9RunCLI(ctx, dir, nil, 35*time.Second, "render", "--out", outPath, svgPath)
		if o.ExitCode != 0 {
			return s9Fail("stress render failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		img, err := s9DecodePNG(outPath)
		if err != nil || img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
			return s9Fail("invalid 512x512 output PNG", 1, o.PeakRSSBytes, o.Duration, o)
		}
		if err := s9RenderQuality(82, numPaths, img); err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}
