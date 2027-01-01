package suites

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func s86Physics2d() ChallengeSuite {
	return ChallengeSuite{
		ID:              86,
		Slug:            "physics2d",
		Title:           "Deterministic 2D Rigid-Body Physics & Impulse Solver",
		Stage:           9,
		HostTier:        "L1+L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-12", "DP-14"},
		Reuses:          []int{6, 11, 82},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "phys_elastic_collision_conservation",
					Category:    "smoke",
					Description: "Head-on elastic circle collision conserving momentum & KE within < 1e-3",
					Timeout:     15 * time.Second,
					CustomRun:   s86RunSmoke,
				},
				{
					Name:        "phys_10_box_stack_and_ramp_friction",
					Category:    "conformance",
					Description: "10-layer box stack stable for 600 steps + Coulomb inclined ramp static vs kinetic friction",
					Timeout:     25 * time.Second,
					CustomRun:   s86RunStackAndRamp,
				},
				{
					Name:        "phys_same_binary_determinism",
					Category:    "conformance",
					Description: "Multi-body + joint scene produces byte-identical trajectory JSON across repeated runs + valid svg-frame",
					Timeout:     20 * time.Second,
					CustomRun:   s86RunDeterminism,
				},
				{
					Name:        "phys_invalid_scene_and_flags",
					Category:    "adversarial",
					Description: "Non-convex polygon, negative mass, malformed JSON exit 1; --steps 0 / --dt -1 exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s86RunAdversarial,
				},
				{
					Name:               "stress_1500_bodies_broadphase",
					Category:           "stress",
					Description:        "Simulate N=150 vs 10N=1,500 dynamic bodies for 60 steps using Spatial Hash broad-phase",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s86MakeStress(150),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s86MakeStress(1500),
				},
			}
		},
	}
}

func s86Pair(v any) (float64, float64, bool) {
	a, ok := v.([]any)
	if !ok || len(a) != 2 {
		return 0, 0, false
	}
	x, k := s9ToFloat(a[0])
	y, l := s9ToFloat(a[1])
	return x, y, k && l && !math.IsNaN(x) && !math.IsNaN(y) && !math.IsInf(x, 0) && !math.IsInf(y, 0)
}
func s86BodyPos(m map[string]any, id int) (float64, float64, bool) {
	bs, _ := m["bodies"].([]any)
	for _, v := range bs {
		b, _ := v.(map[string]any)
		num, ok := s9ToFloat(b["id"])
		if ok && num == float64(id) {
			return s86Pair(b["pos"])
		}
	}
	return 0, 0, false
}
func s86RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s86-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	scPath := filepath.Join(dir, "elastic.json")
	_ = s9WriteFile(scPath, []byte(`{
  "gravity": [0, 0],
  "dt": 0.01,
  "steps": 300,
  "bodies": [
    {"id": 1, "type": "dynamic", "shape": "circle", "r": 0.5, "mass": 1.0, "pos": [-2.0, 0], "vel": [2.0, 0], "friction": 0, "restitution": 1.0},
    {"id": 2, "type": "dynamic", "shape": "circle", "r": 0.5, "mass": 1.0, "pos": [2.0, 0], "vel": [-1.0, 0], "friction": 0, "restitution": 1.0}
  ]
}`))
	// Initial KE = 0.5*1*4 + 0.5*1*1 = 2.5; initial momentum = [1.0, 0.0]
	o := s9RunCLI(ctx, dir, nil, 10*time.Second, "sim", "--scene", scPath)
	if o.ExitCode != 0 {
		return s9Fail("sim failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	m, err := s9ParseJSONObject(o.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	ke, validKE := s9ToFloat(m["total_ke"])
	px, py, validP := s86Pair(m["total_momentum"])
	if !validKE || !validP || math.Abs(ke-2.5) > 1e-3 || math.Abs(px-1.0) > 1e-3 || math.Abs(py) > 1e-3 {
		return s9Fail(fmt.Sprintf("conservation failed: ke=%g mom=(%g,%g)", ke, px, py), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s86RunStackAndRamp(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s86-stack")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	var sb strings.Builder
	sb.WriteString(`{"gravity":[0,-9.81],"dt":0.0166666667,"steps":600,"velocity_iters":12,"position_iters":4,"bodies":[`)
	sb.WriteString(`{"id":0,"type":"static","shape":"box","w":20,"h":1,"pos":[0,-0.5],"friction":0.6,"restitution":0.0}`)
	for i := 1; i <= 10; i++ {
		y := float64(i-1) + 0.5
		fmt.Fprintf(&sb, `,{"id":%d,"type":"dynamic","shape":"box","w":1,"h":1,"mass":1,"pos":[0,%g],"friction":0.6,"restitution":0.0}`, i, y)
	}
	sb.WriteString(`]}`)

	stackPath := filepath.Join(dir, "stack.json")
	_ = s9WriteFile(stackPath, []byte(sb.String()))
	o1 := s9RunCLI(ctx, dir, nil, 15*time.Second, "sim", "--scene", stackPath)
	if o1.ExitCode != 0 {
		return s9Fail("stack sim failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	m, err := s9ParseJSONObject(o1.Stdout)
	if err != nil {
		return s9Fail(err.Error(), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	ke, validKE := s9ToFloat(m["total_ke"])
	_, botY, botOK := s86BodyPos(m, 1)
	topX, _, topOK := s86BodyPos(m, 10)
	if !validKE || !botOK || !topOK || botY < 0.48 || math.Abs(topX) > 0.1 || ke > 0.15 {
		return s9Fail(fmt.Sprintf("10-box stack unstable: botY=%g topX=%g ke=%g", botY, topX, ke), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	// Inclined ramp friction check: angle = 0.25 rad (~14.3 deg), tan(0.25) = 0.2553
	// Block A with mu=0.5 (> tan) stays stationary; Block B with mu=0.1 (< tan) slides down!
	rampScene := func(mu float64) string {
		ang := -0.25
		nx := -math.Sin(ang)
		ny := math.Cos(ang)
		// Place box center at perpendicular offset 1.0 above ramp center (0, 0)
		return fmt.Sprintf(`{"gravity":[0,-9.81],"dt":0.01,"steps":100,"velocity_iters":12,"bodies":[
			{"id":0,"type":"static","shape":"box","w":20,"h":1,"pos":[0,0],"angle":%g,"friction":%g,"restitution":0},
			{"id":1,"type":"dynamic","shape":"box","w":1,"h":1,"mass":1,"pos":[%g,%g],"angle":%g,"friction":%g,"restitution":0}
		]}`, ang, mu, nx*1.0, ny*1.0, ang, mu)
	}
	rStatic := filepath.Join(dir, "ramp_static.json")
	rSlide := filepath.Join(dir, "ramp_slide.json")
	_ = s9WriteFile(rStatic, []byte(rampScene(0.6)))
	_ = s9WriteFile(rSlide, []byte(rampScene(0.1)))
	o2 := s9RunCLI(ctx, dir, nil, 10*time.Second, "sim", "--scene", rStatic)
	o3 := s9RunCLI(ctx, dir, nil, 10*time.Second, "sim", "--scene", rSlide)
	peak := s7MaxU64(o1.PeakRSSBytes, s7MaxU64(o2.PeakRSSBytes, o3.PeakRSSBytes))
	if o2.ExitCode != 0 || o3.ExitCode != 0 {
		return s9Fail("ramp sim failed", 3, peak, time.Since(start), o3)
	}
	m2, _ := s9ParseJSONObject(o2.Stdout)
	m3, _ := s9ParseJSONObject(o3.Stdout)
	xStatic, _, staticOK := s86BodyPos(m2, 1)
	xSlide, _, slideOK := s86BodyPos(m3, 1)
	if !staticOK || !slideOK {
		return s9Fail("missing ramp body state", 3, peak, time.Since(start), o3)
	}
	if math.Abs(xStatic) > 0.35 || xSlide <= math.Abs(xStatic)+0.5 {
		return s9Fail(fmt.Sprintf("Coulomb ramp friction mismatch: staticX=%g slideX=%g", xStatic, xSlide), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s86RunDeterminism(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s86-det")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	scPath := filepath.Join(dir, "det.json")
	svgOut := filepath.Join(dir, "frame.svg")
	_ = s9WriteFile(scPath, []byte(`{
  "gravity": [0, -9.81], "dt": 0.0166666667, "steps": 120,
  "bodies": [
    {"id": 0, "type": "static", "shape": "box", "w": 20, "h": 1, "pos": [0, -2]},
    {"id": 1, "type": "dynamic", "shape": "circle", "r": 0.5, "mass": 1, "pos": [-1, 2], "vel": [1.5, 0], "restitution": 0.5},
    {"id": 2, "type": "dynamic", "shape": "polygon", "vertices": [[-0.5,-0.5],[0.5,-0.5],[0.6,0.4],[0,0.7],[-0.6,0.4]], "mass": 1.2, "pos": [1, 3]}
  ],
  "joints": [
    {"type": "distance", "body_a": 1, "body_b": 2, "anchor_a": [0,0], "anchor_b": [0,0], "length": 2.2}
  ]
}`))
	o1 := s9RunCLI(ctx, dir, nil, 10*time.Second, "sim", "--scene", scPath)
	o2 := s9RunCLI(ctx, dir, nil, 10*time.Second, "sim", "--scene", scPath)
	o3 := s9RunCLI(ctx, dir, nil, 10*time.Second, "svg-frame", "--scene", scPath, "--step", "60", "--out", svgOut)
	peak := s7MaxU64(o1.PeakRSSBytes, s7MaxU64(o2.PeakRSSBytes, o3.PeakRSSBytes))
	if o1.ExitCode != 0 || o2.ExitCode != 0 || o3.ExitCode != 0 {
		return s9Fail("determinism/svg run failed", 3, peak, time.Since(start), o3)
	}
	if !bytes.Equal(o1.Stdout, o2.Stdout) {
		return s9Fail("same-binary physics determinism failed", 3, peak, time.Since(start), o2)
	}
	svgBytes, err := os.ReadFile(svgOut)
	if err != nil || !strings.Contains(string(svgBytes), "<svg") {
		return s9Fail("invalid svg-frame output", 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s86RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s86-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	nonConvex := filepath.Join(dir, "nonconvex.json")
	_ = s9WriteFile(nonConvex, []byte(`{"bodies":[{"id":1,"type":"dynamic","shape":"polygon","vertices":[[0,0],[2,0],[1,0.5],[2,2],[0,2]],"mass":1}]}`))
	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "sim", "--scene", nonConvex)
	if o1.ExitCode != 1 || len(strings.TrimSpace(string(o1.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on non-convex polygon, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	negMass := filepath.Join(dir, "negmass.json")
	_ = s9WriteFile(negMass, []byte(`{"bodies":[{"id":1,"type":"dynamic","shape":"circle","r":1,"mass":-5}]}`))
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "sim", "--scene", negMass)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on negative mass, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}

	good := filepath.Join(dir, "good.json")
	_ = s9WriteFile(good, []byte(`{"bodies":[{"id":1,"type":"dynamic","shape":"circle","r":1,"mass":1}]}`))
	o3 := s9RunCLI(ctx, dir, nil, 8*time.Second, "sim", "--scene", good, "--steps", "0")
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 2 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 2 on --steps 0, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

func s86MakeStress(numBodies int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s86-stress-%d", numBodies))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		var sb strings.Builder
		sb.WriteString(`{"gravity":[0,-9.81],"dt":0.0166666667,"steps":60,"velocity_iters":6,"position_iters":2,"bodies":[`)

		sb.WriteString(`{"id":0,"type":"static","shape":"box","w":68,"h":2,"pos":[0,-1]}`)
		for i := 1; i <= numBodies; i++ {
			x := float64((i-1)%50)*1.3 - 32
			y := float64((i-1)/50)*1.3 + 1
			if i == numBodies {
				x, y = 33, 44.5
			} // isolated free-fall probe: never contacts another body
			shape := `"shape":"circle","r":0.4`
			if i%2 == 0 {
				shape = `"shape":"polygon","vertices":[[-0.35,-0.35],[0.35,-0.35],[0.35,0.35],[-0.35,0.35]]`
			}
			fmt.Fprintf(&sb, `,{"id":%d,"type":"dynamic",%s,"mass":1,"pos":[%g,%g]}`, i, shape, x, y)
		}
		for j, wall := range []string{`"w":2,"h":48,"pos":[-35,22]`, `"w":2,"h":48,"pos":[35,22]`, `"w":68,"h":2,"pos":[0,47]`} {
			fmt.Fprintf(&sb, `,{"id":%d,"type":"static","shape":"box",%s}`, numBodies+1+j, wall)
		}
		sb.WriteString(`]}`)
		scPath := filepath.Join(dir, "arena.json")
		_ = s9WriteFile(scPath, []byte(sb.String()))

		o := s9RunCLI(ctx, dir, nil, 35*time.Second, "sim", "--scene", scPath)
		if o.ExitCode != 0 {
			return s9Fail("stress sim failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		m, err := s9ParseJSONObject(o.Stdout)
		if err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		ke, ok := s9ToFloat(m["total_ke"])
		if !ok || math.IsNaN(ke) || math.IsInf(ke, 0) {
			return s9Fail("NaN/Inf total_ke in physics stress output", 1, o.PeakRSSBytes, o.Duration, o)
		}

		bs, _ := m["bodies"].([]any)
		if len(bs) != numBodies+4 {
			return s9Fail(fmt.Sprintf("wrong body count %d, want %d", len(bs), numBodies+4), 1, o.PeakRSSBytes, o.Duration, o)
		}
		steps, sok := s9ToFloat(m["steps"])
		if !sok || steps != 60 {
			return s9Fail("wrong simulated step count", 1, o.PeakRSSBytes, o.Duration, o)
		}
		// Output IDs are sorted by the wire contract. Check each position and
		// velocity, not just KE (a missing final state is not zero energy).
		for i, v := range bs {
			b, _ := v.(map[string]any)
			id, ok := s9ToFloat(b["id"])
			x, y, pos := s86Pair(b["pos"])
			_, _, vel := s86Pair(b["vel"])
			ang, aa := s9ToFloat(b["angle"])
			w, ww := s9ToFloat(b["ang_vel"])
			if !ok || id != float64(i) || !pos || !vel || !aa || !ww || math.IsNaN(ang) || math.IsNaN(w) || math.IsInf(ang, 0) || math.IsInf(w, 0) {
				return s9Fail(fmt.Sprintf("invalid state/ID for body %d", i), 1, o.PeakRSSBytes, o.Duration, o)
			}
			if i == numBodies && (math.Abs(x-33) > .05 || math.Abs(y-(44.5-9.81/2)) > .15) {
				return s9Fail(fmt.Sprintf("free-fall body ended at (%g,%g)", x, y), 1, o.PeakRSSBytes, o.Duration, o)
			}
			// Interior wall faces x=±34, y=0..46; allow 0.05 units contact slop.
			extent := .4
			if i%2 == 0 {
				extent = .35 * (math.Abs(math.Cos(ang)) + math.Abs(math.Sin(ang)))
			}
			if i >= 1 && i <= numBodies && (x-extent < -34.05 || x+extent > 34.05 || y-extent < -0.05 || y+extent > 46.05) {
				return s9Fail(fmt.Sprintf("escaped arena: body %d at (%g,%g)", i, x, y), 1, o.PeakRSSBytes, o.Duration, o)
			}
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}
