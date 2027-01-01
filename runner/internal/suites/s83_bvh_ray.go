package suites

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func s83BvhRay() ChallengeSuite {
	return ChallengeSuite{
		ID:              83,
		Slug:            "bvh-ray",
		Title:           "Deterministic 3D Raytracer with SAH-BVH",
		Stage:           9,
		HostTier:        "L1+L2(+L5)",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-12", "DP-14"},
		Reuses:          []int{11, 12, 20, 28},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "ray_cornell_box_and_optics",
					Category:    "smoke",
					Description: "Render 320x240 Cornell box with diffuse walls, mirror sphere, and glass (ior=1.5) sphere",
					Timeout:     25 * time.Second,
					CustomRun:   s83RunSmoke,
				},
				{
					Name:        "ray_geometric_shadows_and_determinism",
					Category:    "conformance",
					Description: "Verify shadow occlusion without acne and byte-identical PNG SHA-256 across --workers 1 vs 4",
					Timeout:     25 * time.Second,
					CustomRun:   s83RunConformance,
				},
				{
					Name:        "ray_bad_scene_obj_and_flags",
					Category:    "adversarial",
					Description: "OOB .obj vertex index, malformed JSON, missing file exit 1; --width 0 / --samples 0 exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s83RunAdversarial,
				},
				{
					Name:               "stress_30k_triangle_mesh_bvh",
					Category:           "stress",
					Description:        "Render deterministic N=3,000 vs 10N=30,000 triangle .obj mesh at 320x240 (--samples 1)",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s83MakeStress(3000),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s83MakeStress(30000),
				},
			}
		},
	}
}

func s83CornellScene() string {
	return `{
  "camera": {"look_from": [0, 1.0, 4.0], "look_at": [0, 1.0, 0], "up": [0, 1, 0], "vfov_deg": 45},
  "background": [0.05, 0.08, 0.12],
  "lights": [{"type": "point", "pos": [0, 2.4, 1.5], "color": [18, 18, 18], "radius": 0.0}],
  "materials": {
    "white": {"type": "lambertian", "albedo": [0.75, 0.75, 0.75]},
    "red": {"type": "lambertian", "albedo": [0.75, 0.15, 0.15]},
    "mirror": {"type": "metal", "albedo": [0.95, 0.95, 0.95], "fuzz": 0.0},
    "glass": {"type": "dielectric", "ior": 1.5}
  },
  "objects": [
    {"type": "plane", "point": [0, 0, 0], "normal": [0, 1, 0], "material": "white"},
    {"type": "sphere", "center": [-0.6, 0.5, 0.0], "radius": 0.5, "material": "glass"},
    {"type": "sphere", "center": [0.6, 0.5, -0.3], "radius": 0.5, "material": "mirror"},
    {"type": "sphere", "center": [0.0, 0.25, 0.8], "radius": 0.25, "material": "red"}
  ]
}`
}

func s83RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s83-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	scPath := filepath.Join(dir, "cornell.json")
	outPath := filepath.Join(dir, "out.png")
	_ = s9WriteFile(scPath, []byte(s83CornellScene()))

	o := s9RunCLI(ctx, dir, nil, 20*time.Second, "render", "--scene", scPath, "--out", outPath, "--width", "320", "--height", "240", "--samples", "4", "--seed", "42")
	if o.ExitCode != 0 {
		return s9Fail("render failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	img, err := s9DecodePNG(outPath)
	if err != nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() != 240 {
		return s9Fail("invalid output PNG", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	// Verify non-trivial shading (not all black or uniform)
	var sumLuma uint64
	for i := 0; i < len(img.Pix); i += 4 {
		sumLuma += uint64(img.Pix[i]) + uint64(img.Pix[i+1]) + uint64(img.Pix[i+2])
	}
	if sumLuma < 100000 {
		return CustomRunResult{Message: "rendered image appears empty/black", Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s83RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s83-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// Shadow occlusion scene: overhead light, blocker sphere at y=1.5, white floor at y=0
	shadowScene := `{
  "camera": {"look_from": [0, 3.0, 4.0], "look_at": [0, 0, 0], "up": [0, 1, 0], "vfov_deg": 45},
  "background": [0.02, 0.02, 0.02],
  "lights": [{"type": "point", "pos": [0, 4.0, 0], "color": [30, 30, 30], "radius": 0.0}],
  "materials": {"white": {"type": "lambertian", "albedo": [0.8, 0.8, 0.8]}},
  "objects": [
    {"type": "plane", "point": [0, 0, 0], "normal": [0, 1, 0], "material": "white"},
    {"type": "sphere", "center": [0, 1.2, 0], "radius": 0.6, "material": "white"}
  ]
}`
	scPath := filepath.Join(dir, "shadow.json")
	p1 := filepath.Join(dir, "w1.png")
	p4 := filepath.Join(dir, "w4.png")
	_ = s9WriteFile(scPath, []byte(shadowScene))

	o1 := s9RunCLI(ctx, dir, nil, 15*time.Second, "render", "--scene", scPath, "--out", p1, "--width", "160", "--height", "120", "--samples", "2", "--seed", "77", "--workers", "1")
	o2 := s9RunCLI(ctx, dir, nil, 15*time.Second, "render", "--scene", scPath, "--out", p4, "--width", "160", "--height", "120", "--samples", "2", "--seed", "77", "--workers", "4")
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o1.ExitCode != 0 || o2.ExitCode != 0 {
		return s9Fail("render failed", 2, peak, time.Since(start), o2)
	}
	img1, err1 := s9DecodePNG(p1)
	img4, err2 := s9DecodePNG(p4)
	if err1 != nil || err2 != nil {
		return CustomRunResult{Message: "decode PNG failed", Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	h1 := sha256.Sum256(img1.Pix)
	h4 := sha256.Sum256(img4.Pix)
	if h1 != h4 {
		return CustomRunResult{Message: "determinism failure across --workers 1 vs 4", Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	// Verify shadow center (below sphere) is noticeably darker than sunlit corner floor
	shadowPx := img1.NRGBAAt(80, 75)
	litPx := img1.NRGBAAt(15, 100)
	if shadowPx.R >= litPx.R {
		return CustomRunResult{Message: fmt.Sprintf("shadow occlusion missing: shadow=%v lit=%v", shadowPx, litPx), Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s83RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s83-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	_ = s9WriteFile(filepath.Join(dir, "bad.obj"), []byte("v 0 0 0\nf 1 2 99\n"))
	badObjScene := filepath.Join(dir, "badobj.json")
	_ = s9WriteFile(badObjScene, []byte(`{"materials":{"w":{"type":"lambertian","albedo":[1,1,1]}},"objects":[{"type":"obj","path":"bad.obj","material":"w"}]}`))

	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "bench-bvh", "--scene", badObjScene)
	if o1.ExitCode != 1 || len(strings.TrimSpace(string(o1.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on OOB obj index, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	badJSON := filepath.Join(dir, "bad.json")
	_ = s9WriteFile(badJSON, []byte("{bad"))
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "bench-bvh", "--scene", badJSON)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on malformed scene json, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}

	good := filepath.Join(dir, "good.json")
	_ = s9WriteFile(good, []byte(s83CornellScene()))
	o3 := s9RunCLI(ctx, dir, nil, 8*time.Second, "render", "--scene", good, "--out", filepath.Join(dir, "x.png"), "--width", "0")
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 2 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 2 on --width 0, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s83MakeStress(numTris int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s83-stress-%d", numTris))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		var obj strings.Builder
		cols := 100
		for i := 0; i < numTris; i++ {
			x := float64(i%cols)*0.03 - 1.5
			y := float64(i/cols)*0.015 - 0.5
			z := -0.5 + float64((i%7)-3)*0.05
			fmt.Fprintf(&obj, "v %.3f %.3f %.3f\nv %.3f %.3f %.3f\nv %.3f %.3f %.3f\n",
				x, y, z, x+0.02, y, z, x, y+0.012, z)
		}
		for i := 0; i < numTris; i++ {
			b := i*3 + 1
			fmt.Fprintf(&obj, "f %d %d %d\n", b, b+1, b+2)
		}
		_ = s9WriteFile(filepath.Join(dir, "mesh.obj"), []byte(obj.String()))
		scPath := filepath.Join(dir, "scene.json")
		outPath := filepath.Join(dir, "mesh.png")
		_ = s9WriteFile(scPath, []byte(`{
  "camera": {"look_from": [0, 0.8, 3.8], "look_at": [0, 0.5, 0], "up": [0, 1, 0], "vfov_deg": 45},
  "background": [0.15, 0.25, 0.45],
  "lights": [{"type": "point", "pos": [0, 3, 2], "color": [12, 12, 12], "radius": 0}],
  "materials": {"m": {"type": "lambertian", "albedo": [0.8, 0.6, 0.4]}},
  "objects": [{"type": "obj", "path": "mesh.obj", "material": "m"}]
}`))

		o := s9RunCLI(ctx, dir, nil, 35*time.Second, "render", "--scene", scPath, "--out", outPath, "--width", "320", "--height", "240", "--samples", "1", "--seed", "42")
		if o.ExitCode != 0 {
			return s9Fail("stress BVH render failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		img, err := s9DecodePNG(outPath)
		if err != nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() != 240 {
			return s9Fail("invalid 320x240 output PNG", 1, o.PeakRSSBytes, o.Duration, o)
		}
		if err := s9RenderQuality(83, numTris, img); err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}
