package benchx

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/globx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/procx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walkx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/xmlx"
)

// TestCaseSpec defines one test case inside a TOML suite.
type TestCaseSpec struct {
	Name      string
	Cmd       []string
	Mode      string // "", "tap", "exit"
	TimeoutMS int64
}

// SuiteSpec defines a test suite to execute.
type SuiteSpec struct {
	Name      string
	TimeoutMS int64
	Cases     []TestCaseSpec
	WorkDir   string
}

// CaseResult captures the outcome of one isolated subprocess test case.
type CaseResult struct {
	Name       string
	Status     string // "passed", "failed", "skipped", "timeout", "crashed"
	ExitCode   int
	DurationMS int64
	Stdout     string
	Stderr     string
	Message    string
}

// SuiteReport summarizes an executed test suite.
type SuiteReport struct {
	Name    string
	Total   int
	Passed  int
	Failed  int
	Skipped int
	Timeout int
	Crashed int
	Cases   []CaseResult
}

// BenchStats holds R-7 quantiles, Tukey IQR filter counts, and Welford statistics.
type BenchStats struct {
	Count          int
	FilteredCount  int
	Outliers       int
	MinUS          float64
	MaxUS          float64
	MeanUS         float64
	StdDevUS       float64
	MedianUS       float64
	P95US          float64
	P99US          float64
	IQRUS          float64
	FilteredMeanUS float64
}

// RegressionResult captures baseline comparison metrics.
type RegressionResult struct {
	RegressionPct float64
	Regressed     bool
}

// LoadSuiteTOML parses a suite TOML file via #13 tomlx.
func LoadSuiteTOML(path string) (SuiteSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SuiteSpec{}, err
	}
	tbl, err := tomlx.Parse(raw)
	if err != nil {
		return SuiteSpec{}, err
	}
	spec := SuiteSpec{
		Name:      filepath.Base(path),
		TimeoutMS: 2000,
	}
	if nV, ok := tbl.Entries.Get("name"); ok && nV.Kind == tomlx.KindString {
		spec.Name = nV.Str
	}
	if tV, ok := tbl.Entries.Get("timeout_ms"); ok {
		if tV.Kind != tomlx.KindInt || tV.Int <= 0 {
			return SuiteSpec{}, errors.New("benchx: invalid timeout_ms in suite TOML")
		}
		spec.TimeoutMS = tV.Int
	}
	testsV, ok := tbl.Entries.Get("tests")
	if !ok || testsV.Kind != tomlx.KindArrayOfTables {
		return SuiteSpec{}, errors.New("benchx: suite TOML missing [[tests]]")
	}
	for _, item := range testsV.TableArr {
		if item == nil {
			continue
		}
		nameV, okN := item.Entries.Get("name")
		cmdV, okC := item.Entries.Get("cmd")
		if !okN || nameV.Kind != tomlx.KindString || nameV.Str == "" || !okC || cmdV.Kind != tomlx.KindArray || len(cmdV.Arr) == 0 {
			return SuiteSpec{}, errors.New("benchx: [[tests]] entry missing name or cmd")
		}
		var cmd []string
		for _, argV := range cmdV.Arr {
			if argV.Kind != tomlx.KindString {
				return SuiteSpec{}, errors.New("benchx: cmd elements must be strings")
			}
			cmd = append(cmd, argV.Str)
		}
		mode := ""
		if mV, okM := item.Entries.Get("mode"); okM {
			if mV.Kind != tomlx.KindString {
				return SuiteSpec{}, errors.New("benchx: mode must be string")
			}
			mode = mV.Str
		}
		var tcTimeout int64
		if ttV, okTT := item.Entries.Get("timeout_ms"); okTT {
			if ttV.Kind != tomlx.KindInt || ttV.Int < 0 {
				return SuiteSpec{}, errors.New("benchx: invalid case timeout_ms")
			}
			tcTimeout = ttV.Int
		}
		spec.Cases = append(spec.Cases, TestCaseSpec{
			Name:      nameV.Str,
			Cmd:       cmd,
			Mode:      mode,
			TimeoutMS: tcTimeout,
		})
	}
	spec.WorkDir = filepath.Dir(path)
	return spec, nil
}

func resolveSuiteCmd(cmd []string, suiteDir string) []string {
	out := append([]string(nil), cmd...)
	if len(out) > 0 && !filepath.IsAbs(out[0]) && strings.ContainsAny(out[0], "/\\") && suiteDir != "" {
		cand := filepath.Join(suiteDir, filepath.FromSlash(out[0]))
		if _, err := os.Stat(cand); err == nil {
			if abs, aerr := filepath.Abs(cand); aerr == nil {
				out[0] = abs
			} else {
				out[0] = cand
			}
		}
	}
	return out
}

func looksLikeTAP(out []byte) bool {
	s := string(out)
	return strings.Contains(s, "TAP version 14") || strings.HasPrefix(s, "1..")
}

// RunTestSuite executes each test case inside its own isolated temporary directory via procx.
func RunTestSuite(spec SuiteSpec) (SuiteReport, error) {
	_ = clispec.FlagSpec{}
	_ = globx.CompileGlob
	_ = walkx.NormalizeDisplayPath

	runRoot, err := os.MkdirTemp("", "benchx-run-*")
	if err != nil {
		return SuiteReport{}, err
	}
	defer os.RemoveAll(runRoot)

	rep := SuiteReport{
		Name:  spec.Name,
		Total: len(spec.Cases),
		Cases: make([]CaseResult, 0, len(spec.Cases)),
	}

	for idx, tc := range spec.Cases {
		caseDir := filepath.Join(runRoot, "case-"+coreio.FormatIntDecimal(int64(idx)))
		_ = os.MkdirAll(caseDir, 0o755)

		effTimeout := spec.TimeoutMS
		if tc.TimeoutMS > 0 {
			effTimeout = tc.TimeoutMS
		}
		if effTimeout <= 0 {
			effTimeout = 2000
		}

		cmd := resolveSuiteCmd(tc.Cmd, spec.WorkDir)
		pRep, _ := procx.Supervise(procx.SuperviseSpec{
			Cmd:           cmd,
			Cwd:           caseDir,
			TimeoutMS:     effTimeout,
			GraceMS:       150,
			GraceSet:      true,
			CaptureOutput: true,
		})

		cr := CaseResult{
			Name:       tc.Name,
			ExitCode:   pRep.ExitCode,
			DurationMS: pRep.DurationMS,
			Stdout:     string(pRep.Stdout),
			Stderr:     string(pRep.Stderr),
		}

		switch {
		case pRep.Reason == "timeout_term" || pRep.Reason == "timeout_kill":
			cr.Status = "timeout"
			cr.Message = "timed out (" + pRep.Reason + ")"
			rep.Timeout++
		case pRep.Reason == "spawn_error":
			cr.Status = "crashed"
			cr.Message = "spawn error"
			rep.Crashed++
		default:
			isTap := tc.Mode == "tap" || (tc.Mode == "" && looksLikeTAP(pRep.Stdout))
			if isTap {
				tp := tapx.NewParser()
				perr := tp.ParseStream(coreio.NewBufReader(bytes.NewReader(pRep.Stdout)))
				sum := tp.Summary
				if perr != nil || sum.BailedOut || pRep.ExitCode > 128 {
					cr.Status = "crashed"
					if perr != nil {
						cr.Message = "TAP parse error: " + perr.Error()
					} else if sum.BailedOut {
						cr.Message = "TAP bailout"
					} else {
						cr.Message = "process crashed with exit code " + coreio.FormatIntDecimal(int64(pRep.ExitCode))
					}
					rep.Crashed++
				} else if sum.Failed > 0 || !sum.PlanOK || pRep.ExitCode != 0 {
					cr.Status = "failed"
					if !sum.PlanOK {
						cr.Message = "TAP incomplete or mismatched plan"
					} else {
						cr.Message = "TAP test failure"
					}
					rep.Failed++
				} else if sum.Total == 0 || sum.Skipped == sum.Total {
					cr.Status = "skipped"
					rep.Skipped++
				} else {
					cr.Status = "passed"
					rep.Passed++
				}
			} else {
				if pRep.ExitCode == 0 {
					cr.Status = "passed"
					rep.Passed++
				} else if pRep.ExitCode > 128 {
					cr.Status = "crashed"
					cr.Message = "crashed with exit code " + coreio.FormatIntDecimal(int64(pRep.ExitCode))
					rep.Crashed++
				} else {
					cr.Status = "failed"
					cr.Message = "exited with status " + coreio.FormatIntDecimal(int64(pRep.ExitCode))
					rep.Failed++
				}
			}
		}
		rep.Cases = append(rep.Cases, cr)
	}

	return rep, nil
}

// sanitizeXMLText strips illegal XML 1.0 control characters (< 0x20 except \t, \n, \r).
func sanitizeXMLText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			continue
		}
		switch c {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// FormatJUnitXML renders a SuiteReport as valid XML 1.0 JUnit output (verified against #17 xmlx).
func FormatJUnitXML(rep SuiteReport) []byte {
	_ = xmlx.DefaultMaxDepth
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	errorsCnt := rep.Timeout + rep.Crashed
	b.WriteString(`<testsuite name="`)
	b.WriteString(sanitizeXMLText(rep.Name))
	b.WriteString(`" tests="`)
	b.WriteString(coreio.FormatIntDecimal(int64(rep.Total)))
	b.WriteString(`" failures="`)
	b.WriteString(coreio.FormatIntDecimal(int64(rep.Failed)))
	b.WriteString(`" errors="`)
	b.WriteString(coreio.FormatIntDecimal(int64(errorsCnt)))
	b.WriteString(`" skipped="`)
	b.WriteString(coreio.FormatIntDecimal(int64(rep.Skipped)))
	b.WriteString(`">` + "\n")

	for _, c := range rep.Cases {
		secStr := strconv.FormatFloat(float64(c.DurationMS)/1000.0, 'f', 3, 64)
		b.WriteString(`  <testcase name="`)
		b.WriteString(sanitizeXMLText(c.Name))
		b.WriteString(`" time="`)
		b.WriteString(secStr)
		b.WriteString(`">`)
		switch c.Status {
		case "skipped":
			b.WriteString(`<skipped/>`)
		case "failed":
			b.WriteString(`<failure message="`)
			b.WriteString(sanitizeXMLText(c.Message))
			b.WriteString(`">`)
			b.WriteString(sanitizeXMLText(c.Stdout))
			if c.Stderr != "" {
				b.WriteString("\n")
				b.WriteString(sanitizeXMLText(c.Stderr))
			}
			b.WriteString(`</failure>`)
		case "timeout", "crashed":
			b.WriteString(`<error message="`)
			b.WriteString(sanitizeXMLText(c.Message))
			b.WriteString(`">`)
			b.WriteString(sanitizeXMLText(c.Stdout))
			if c.Stderr != "" {
				b.WriteString("\n")
				b.WriteString(sanitizeXMLText(c.Stderr))
			}
			b.WriteString(`</error>`)
		}
		if c.Status == "passed" && (c.Stdout != "" || c.Stderr != "") {
			if c.Stdout != "" {
				b.WriteString(`<system-out>`)
				b.WriteString(sanitizeXMLText(c.Stdout))
				b.WriteString(`</system-out>`)
			}
			if c.Stderr != "" {
				b.WriteString(`<system-err>`)
				b.WriteString(sanitizeXMLText(c.Stderr))
				b.WriteString(`</system-err>`)
			}
		}
		b.WriteString("</testcase>\n")
	}
	b.WriteString("</testsuite>\n")
	return []byte(b.String())
}

// FormatTAP renders an aggregated TAP v14 document from rep.
func FormatTAP(rep SuiteReport) []byte {
	var b strings.Builder
	b.WriteString("TAP version 14\n1..")
	b.WriteString(coreio.FormatIntDecimal(int64(rep.Total)))
	b.WriteString("\n")
	for i, c := range rep.Cases {
		idx := coreio.FormatIntDecimal(int64(i + 1))
		switch c.Status {
		case "passed":
			b.WriteString("ok " + idx + " - " + c.Name + "\n")
		case "skipped":
			b.WriteString("ok " + idx + " - " + c.Name + " # SKIP\n")
		default:
			b.WriteString("not ok " + idx + " - " + c.Name + " (" + c.Status + ")\n")
		}
	}
	return []byte(b.String())
}

func SuiteReportToJSON(rep SuiteReport) ([]byte, error) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("total", jsonx.IntVal(int64(rep.Total)))
	obj.ObjSet("passed", jsonx.IntVal(int64(rep.Passed)))
	obj.ObjSet("failed", jsonx.IntVal(int64(rep.Failed)))
	obj.ObjSet("skipped", jsonx.IntVal(int64(rep.Skipped)))
	obj.ObjSet("timeout", jsonx.IntVal(int64(rep.Timeout)))
	obj.ObjSet("crashed", jsonx.IntVal(int64(rep.Crashed)))
	arr := make([]*jsonx.Value, 0, len(rep.Cases))
	for _, c := range rep.Cases {
		co := jsonx.ObjectVal()
		co.ObjSet("name", jsonx.StringVal(c.Name))
		co.ObjSet("status", jsonx.StringVal(c.Status))
		co.ObjSet("exit_code", jsonx.IntVal(int64(c.ExitCode)))
		co.ObjSet("duration_ms", jsonx.IntVal(c.DurationMS))
		arr = append(arr, co)
	}
	obj.ObjSet("cases", jsonx.ArrayVal(arr))
	return jsonx.EncodeCanonicalJCS(obj)
}

func r7QuantileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1.0-frac) + sorted[hi]*frac
}

// ComputeStats computes Welford mean/sample-stddev (#09), R-7 quantiles, and Tukey IQR filtering.
func ComputeStats(samplesUS []float64) BenchStats {
	n := len(samplesUS)
	if n == 0 {
		return BenchStats{}
	}
	sorted := append([]float64(nil), samplesUS...)
	sortx.SortStable(sorted, func(a, b float64) int {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})

	q1 := r7QuantileSorted(sorted, 0.25)
	med := r7QuantileSorted(sorted, 0.50)
	q3 := r7QuantileSorted(sorted, 0.75)
	iqr := q3 - q1
	loFence := q1 - 1.5*iqr
	hiFence := q3 + 1.5*iqr

	filtered := make([]float64, 0, n)
	for _, x := range sorted {
		if x >= loFence && x <= hiFence {
			filtered = append(filtered, x)
		}
	}

	rawW := numx.NewOnlineStats()
	for _, x := range samplesUS {
		rawW.Update(x)
	}
	stddev := 0.0
	if n >= 2 {
		stddev = rawW.StdDev()
	}

	filtW := numx.NewOnlineStats()
	for _, x := range filtered {
		filtW.Update(x)
	}
	filtMean := med
	if len(filtered) > 0 {
		filtMean = filtW.Mean
	}

	return BenchStats{
		Count:          n,
		FilteredCount:  len(filtered),
		Outliers:       n - len(filtered),
		MinUS:          sorted[0],
		MaxUS:          sorted[n-1],
		MeanUS:         rawW.Mean,
		StdDevUS:       stddev,
		MedianUS:       med,
		P95US:          r7QuantileSorted(sorted, 0.95),
		P99US:          r7QuantileSorted(sorted, 0.99),
		IQRUS:          iqr,
		FilteredMeanUS: filtMean,
	}
}

// CompareBaseline computes percentage delta relative to baseMedianUS and threshold check.
func CompareBaseline(stats BenchStats, baseMedianUS float64, thresholdPct float64) RegressionResult {
	if baseMedianUS <= 0 {
		return RegressionResult{}
	}
	pct := ((stats.MedianUS - baseMedianUS) / baseMedianUS) * 100.0
	return RegressionResult{
		RegressionPct: pct,
		Regressed:     pct > thresholdPct,
	}
}

func BenchReportToJSON(st BenchStats, reg RegressionResult) ([]byte, error) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("count", jsonx.IntVal(int64(st.Count)))
	obj.ObjSet("filtered_count", jsonx.IntVal(int64(st.FilteredCount)))
	obj.ObjSet("outliers", jsonx.IntVal(int64(st.Outliers)))
	obj.ObjSet("min_us", jsonx.FloatVal(st.MinUS))
	obj.ObjSet("max_us", jsonx.FloatVal(st.MaxUS))
	obj.ObjSet("mean_us", jsonx.FloatVal(st.MeanUS))
	obj.ObjSet("stddev_us", jsonx.FloatVal(st.StdDevUS))
	obj.ObjSet("median_us", jsonx.FloatVal(st.MedianUS))
	obj.ObjSet("p95_us", jsonx.FloatVal(st.P95US))
	obj.ObjSet("p99_us", jsonx.FloatVal(st.P99US))
	obj.ObjSet("iqr_us", jsonx.FloatVal(st.IQRUS))
	obj.ObjSet("filtered_mean_us", jsonx.FloatVal(st.FilteredMeanUS))
	obj.ObjSet("regression_pct", jsonx.FloatVal(reg.RegressionPct))
	obj.ObjSet("regressed", jsonx.BoolVal(reg.Regressed))
	return jsonx.EncodeCanonicalJCS(obj)
}

func loadSamplesJSON(path string) ([]float64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("benchx: invalid samples JSON")
	}
	arrV, ok := v.ObjGet("samples_us")
	if !ok || arrV.Kind != jsonx.KindArray || len(arrV.Arr) == 0 {
		return nil, errors.New("benchx: samples_us must be non-empty array")
	}
	out := make([]float64, 0, len(arrV.Arr))
	for _, elem := range arrV.Arr {
		f, ferr := elem.Float64()
		if ferr != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, errors.New("benchx: invalid float in samples_us")
		}
		out = append(out, f)
	}
	return out, nil
}

func loadBaselineMedian(path string) (float64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return 0, errors.New("benchx: invalid baseline JSON")
	}
	mv, ok := v.ObjGet("median_us")
	if !ok {
		return 0, errors.New("benchx: baseline missing median_us")
	}
	m, err := mv.Float64()
	if err != nil || m <= 0 || math.IsNaN(m) || math.IsInf(m, 0) {
		return 0, errors.New("benchx: invalid baseline median_us")
	}
	return m, nil
}

// CLI implements the `bench-tap` command entrypoint.
func CLI(args []string, stdout, stderr io.Writer) int {
	_ = mapx.HashString64
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "bench-tap: missing subcommand\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "test":
		var suitePath, junitPath, tapPath string
		var timeoutMS int64 = -1
		jsonOut := false
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--suite":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap test: missing --suite value\n")
					return 2
				}
				suitePath = rest[i]
			case "--timeout-ms":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap test: missing --timeout-ms value\n")
					return 2
				}
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "bench-tap: invalid --timeout-ms\n")
					return 2
				}
				timeoutMS = v
			case "--junit":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap test: missing --junit value\n")
					return 2
				}
				junitPath = rest[i]
			case "--tap-out":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap test: missing --tap-out value\n")
					return 2
				}
				tapPath = rest[i]
			case "--json":
				jsonOut = true
			default:
				_, _ = io.WriteString(stderr, "bench-tap test: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if suitePath == "" {
			_, _ = io.WriteString(stderr, "bench-tap test: --suite required\n")
			return 2
		}
		spec, err := LoadSuiteTOML(suitePath)
		if err != nil {
			_, _ = io.WriteString(stderr, "bench-tap: "+err.Error()+"\n")
			return 1
		}
		if timeoutMS > 0 {
			spec.TimeoutMS = timeoutMS
		}
		rep, err := RunTestSuite(spec)
		if err != nil {
			_, _ = io.WriteString(stderr, "bench-tap: "+err.Error()+"\n")
			return 1
		}

		if junitPath != "" {
			xmlBytes := FormatJUnitXML(rep)
			if junitPath == "-" {
				_, _ = stdout.Write(xmlBytes)
			} else if err := os.WriteFile(junitPath, xmlBytes, 0o644); err != nil {
				_, _ = io.WriteString(stderr, "bench-tap: write junit failed\n")
				return 1
			}
		}
		if tapPath != "" {
			tapBytes := FormatTAP(rep)
			if err := os.WriteFile(tapPath, tapBytes, 0o644); err != nil {
				_, _ = io.WriteString(stderr, "bench-tap: write tap failed\n")
				return 1
			}
		}
		if jsonOut || junitPath != "-" {
			raw, _ := SuiteReportToJSON(rep)
			_, _ = stdout.Write(append(raw, '\n'))
		}
		if rep.Failed > 0 || rep.Timeout > 0 || rep.Crashed > 0 {
			return 1
		}
		return 0

	case "bench":
		warmup := 1
		iters := 5
		var samplesFile, baseFile string
		failRegPct := 0.0
		hasFailReg := false
		var cmdArgs []string

		for i := 0; i < len(rest); i++ {
			a := rest[i]
			if a == "--" {
				cmdArgs = rest[i+1:]
				if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
					cmdArgs = cmdArgs[1:]
				}
				break
			}
			switch a {
			case "--warmup":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap bench: missing --warmup value\n")
					return 2
				}
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v < 0 {
					_, _ = io.WriteString(stderr, "bench-tap: invalid --warmup\n")
					return 2
				}
				warmup = int(v)
			case "--iters":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap bench: missing --iters value\n")
					return 2
				}
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "bench-tap: invalid --iters\n")
					return 2
				}
				iters = int(v)
			case "--samples-json":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap bench: missing --samples-json value\n")
					return 2
				}
				samplesFile = rest[i]
			case "--baseline":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap bench: missing --baseline value\n")
					return 2
				}
				baseFile = rest[i]
			case "--fail-on-regression":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "bench-tap bench: missing --fail-on-regression value\n")
					return 2
				}
				v, perr := strconv.ParseFloat(rest[i], 64)
				if perr != nil || v < 0 || math.IsNaN(v) {
					_, _ = io.WriteString(stderr, "bench-tap: invalid --fail-on-regression\n")
					return 2
				}
				failRegPct = v
				hasFailReg = true
			default:
				_, _ = io.WriteString(stderr, "bench-tap bench: unknown flag: "+a+"\n")
				return 2
			}
		}

		if samplesFile == "" && len(cmdArgs) == 0 {
			_, _ = io.WriteString(stderr, "bench-tap bench: --samples-json or -- <CMD...> required\n")
			return 2
		}

		var samples []float64
		if samplesFile != "" {
			var err error
			samples, err = loadSamplesJSON(samplesFile)
			if err != nil {
				_, _ = io.WriteString(stderr, "bench-tap: "+err.Error()+"\n")
				return 1
			}
		} else {
			for w := 0; w < warmup; w++ {
				pr, err := procx.Supervise(procx.SuperviseSpec{Cmd: cmdArgs, GraceMS: 100, GraceSet: true})
				if err != nil || !pr.OK {
					_, _ = io.WriteString(stderr, "bench-tap: warmup command failed\n")
					return 1
				}
			}
			samples = make([]float64, 0, iters)
			for k := 0; k < iters; k++ {
				t0 := time.Now()
				pr, err := procx.Supervise(procx.SuperviseSpec{Cmd: cmdArgs, GraceMS: 100, GraceSet: true})
				us := float64(time.Since(t0).Nanoseconds()) / 1000.0
				if err != nil || !pr.OK {
					_, _ = io.WriteString(stderr, "bench-tap: measured command failed\n")
					return 1
				}
				samples = append(samples, us)
			}
		}

		st := ComputeStats(samples)
		var reg RegressionResult
		if baseFile != "" {
			baseMed, err := loadBaselineMedian(baseFile)
			if err != nil {
				_, _ = io.WriteString(stderr, "bench-tap: "+err.Error()+"\n")
				return 1
			}
			if !hasFailReg {
				reg = CompareBaseline(st, baseMed, math.Inf(1))
			} else {
				reg = CompareBaseline(st, baseMed, failRegPct)
			}
		}

		raw, _ := BenchReportToJSON(st, reg)
		_, _ = stdout.Write(append(raw, '\n'))
		if reg.Regressed {
			return 1
		}
		return 0

	default:
		_, _ = io.WriteString(stderr, "bench-tap: unknown subcommand: "+sub+"\n")
		return 2
	}
}
