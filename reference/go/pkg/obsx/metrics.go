package obsx

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/colx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// LabelPair represents a metric label key/value pair.
type LabelPair struct {
	Key   string
	Value string
}

// Sample represents a single time-series point.
type Sample struct {
	TsMs int64
	Val  float64
}

// TimeSeries stores samples for one unique (metric + labels) series, periodically checkpointing via #74 colx.
type TimeSeries struct {
	Metric       string
	Labels       []LabelPair
	CanonicalKey string
	Samples      []Sample
	ColTsBytes   []byte
	ColValBytes  []byte
}

// MetricsStore is a cardinality-bounded OpenMetrics TSDB and PromQL-subset evaluator.
type MetricsStore struct {
	mu                 sync.RWMutex
	maxSeries          int
	metricTypes        *mapx.Map[string, string]
	seriesMap          *mapx.Map[string, *TimeSeries]
	seriesList         []*TimeSeries
	byMetric           *mapx.Map[string, []*TimeSeries]
	overflowSeries     *TimeSeries
	droppedSeriesTotal int64
	totalIngested      int64
}

// NewMetricsStore constructs a MetricsStore bounded to maxSeries distinct series.
func NewMetricsStore(maxSeries int) *MetricsStore {
	if maxSeries < 1 {
		maxSeries = 4096
	}
	return &MetricsStore{
		maxSeries:   maxSeries,
		metricTypes: mapx.NewStringMap[string](),
		seriesMap:   mapx.NewStringMap[*TimeSeries](),
		byMetric:    mapx.NewStringMap[[]*TimeSeries](),
		overflowSeries: &TimeSeries{
			Metric:       "__cardinality_overflow__",
			CanonicalKey: "__cardinality_overflow__",
		},
	}
}

// SeriesCount returns the number of active tracked series (excluding overflow sentinel).
func (ms *MetricsStore) SeriesCount() int {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	return len(ms.seriesList)
}

// DroppedSeriesTotal returns how many unseen series samples were redirected to overflow.
func (ms *MetricsStore) DroppedSeriesTotal() int64 {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	return ms.droppedSeriesTotal
}

// MaxSeries returns the configured cardinality ceiling.
func (ms *MetricsStore) MaxSeries() int {
	return ms.maxSeries
}

func isValidMetricIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == ':'
}

func isValidMetricIdentChar(c byte) bool {
	return isValidMetricIdentStart(c) || (c >= '0' && c <= '9')
}

func isValidLabelName(s string) bool {
	if len(s) == 0 {
		return false
	}
	if !((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z') || s[0] == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func sortLabels(labels []LabelPair) {
	for i := 1; i < len(labels); i++ {
		cur := labels[i]
		j := i - 1
		for j >= 0 && labels[j].Key > cur.Key {
			labels[j+1] = labels[j]
			j--
		}
		labels[j+1] = cur
	}
}

func canonicalSeriesKey(metric string, labels []LabelPair) string {
	if len(labels) == 0 {
		return metric
	}
	cp := make([]LabelPair, len(labels))
	copy(cp, labels)
	sortLabels(cp)
	var sb strings.Builder
	sb.WriteString(metric)
	sb.WriteByte('{')
	for i, lp := range cp {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(lp.Key)
		sb.WriteByte('=')
		sb.WriteString(lp.Value)
		sb.WriteByte('\x00')
	}
	sb.WriteByte('}')
	return sb.String()
}

func parseLabelsBlock(raw string) ([]LabelPair, error) {
	var out []LabelPair
	i := 0
	n := len(raw)
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		kStart := i
		for i < n && raw[i] != '=' && raw[i] != ' ' && raw[i] != '\t' {
			i++
		}
		key := raw[kStart:i]
		if !isValidLabelName(key) {
			return nil, fmt.Errorf("invalid label name %q", key)
		}
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= n || raw[i] != '=' {
			return nil, fmt.Errorf("expected '=' after label %q", key)
		}
		i++
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i >= n || raw[i] != '"' {
			return nil, fmt.Errorf("expected quoted value for label %q", key)
		}
		i++
		var vb strings.Builder
		closed := false
		for i < n {
			c := raw[i]
			if c == '\\' {
				i++
				if i >= n {
					return nil, errors.New("unterminated label escape")
				}
				switch raw[i] {
				case 'n':
					vb.WriteByte('\n')
				case 't':
					vb.WriteByte('\t')
				case '"':
					vb.WriteByte('"')
				case '\\':
					vb.WriteByte('\\')
				default:
					return nil, fmt.Errorf("invalid escape \\%c in label", raw[i])
				}
				i++
				continue
			}
			if c == '"' {
				closed = true
				i++
				break
			}
			if c == '\n' {
				return nil, errors.New("unescaped newline in label value")
			}
			vb.WriteByte(c)
			i++
		}
		if !closed {
			return nil, errors.New("unclosed label string")
		}
		out = append(out, LabelPair{Key: key, Value: vb.String()})
		for i < n && (raw[i] == ' ' || raw[i] == '\t') {
			i++
		}
		if i < n && raw[i] != ',' {
			return nil, fmt.Errorf("expected ',' between labels, got %q", raw[i])
		}
	}
	return out, nil
}

func parseOpenMetricsTimestampMs(tok string, fallbackMs int64) (int64, error) {
	if tok == "" {
		return fallbackMs, nil
	}
	if strings.ContainsAny(tok, ".eE") {
		f, err := strconv.ParseFloat(tok, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("invalid timestamp %q", tok)
		}
		return int64(math.Round(f * 1000.0)), nil
	}
	v, err := strconv.ParseInt(tok, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid timestamp %q", tok)
	}
	// Unix seconds range [1e9, 1e11) -> convert to ms; ms >= 1e11 or small relative ms stays ms.
	if v >= 1_000_000_000 && v < 100_000_000_000 {
		return v * 1000, nil
	}
	return v, nil
}

func parseOpenMetricsLine(line string, defaultTsMs int64) (metric string, labels []LabelPair, val float64, tsMs int64, err error) {
	s := strings.TrimSpace(line)
	i := 0
	n := len(s)
	if n == 0 || !isValidMetricIdentStart(s[0]) {
		return "", nil, 0, 0, errors.New("invalid metric name")
	}
	for i < n && isValidMetricIdentChar(s[i]) {
		i++
	}
	metric = s[:i]
	if i < n && s[i] == '{' {
		// Find matching unescaped closing brace.
		braceStart := i + 1
		inQuote := false
		closeIdx := -1
		for j := braceStart; j < n; j++ {
			c := s[j]
			if inQuote {
				if c == '\\' {
					j++
					continue
				}
				if c == '"' {
					inQuote = false
				}
			} else {
				if c == '"' {
					inQuote = true
				} else if c == '}' {
					closeIdx = j
					break
				}
			}
		}
		if closeIdx < 0 {
			return "", nil, 0, 0, errors.New("unclosed label brace")
		}
		labels, err = parseLabelsBlock(s[braceStart:closeIdx])
		if err != nil {
			return "", nil, 0, 0, err
		}
		i = closeIdx + 1
	}
	if i >= n || (s[i] != ' ' && s[i] != '\t') {
		return "", nil, 0, 0, errors.New("expected whitespace before sample value")
	}
	rest := strings.TrimSpace(s[i:])
	if rest == "" {
		return "", nil, 0, 0, errors.New("missing sample value")
	}
	fields := strings.Fields(rest)
	if len(fields) < 1 || len(fields) > 2 {
		return "", nil, 0, 0, fmt.Errorf("unexpected trailing tokens in line %q", line)
	}
	val, err = parsePromFloat(fields[0])
	if err != nil {
		return "", nil, 0, 0, err
	}
	tsMs = defaultTsMs
	if len(fields) == 2 {
		tsMs, err = parseOpenMetricsTimestampMs(fields[1], defaultTsMs)
		if err != nil {
			return "", nil, 0, 0, err
		}
	}
	return metric, labels, val, tsMs, nil
}

func parsePromFloat(tok string) (float64, error) {
	switch strings.ToLower(tok) {
	case "nan":
		return math.NaN(), nil
	case "+inf", "inf":
		return math.Inf(1), nil
	case "-inf":
		return math.Inf(-1), nil
	}
	return strconv.ParseFloat(tok, 64)
}

// IngestOpenMetrics parses and ingests an OpenMetrics / Prometheus text payload.
func (ms *MetricsStore) IngestOpenMetrics(text string, defaultTsMs int64) (int, error) {
	type parsedSample struct {
		metric string
		labels []LabelPair
		val    float64
		tsMs   int64
	}
	var parsedTypes []LabelPair
	var parsedSamples []parsedSample

	lines := strings.Split(text, "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "# TYPE ") {
				fields := strings.Fields(line[len("# TYPE "):])
				if len(fields) != 2 || !isValidMetricIdentStart(fields[0][0]) {
					return 0, fmt.Errorf("malformed # TYPE line: %q", line)
				}
				parsedTypes = append(parsedTypes, LabelPair{Key: fields[0], Value: fields[1]})
			}
			continue
		}
		metric, labels, val, tsMs, err := parseOpenMetricsLine(line, defaultTsMs)
		if err != nil {
			return 0, fmt.Errorf("openmetrics parse error (%q): %w", line, err)
		}
		parsedSamples = append(parsedSamples, parsedSample{metric: metric, labels: labels, val: val, tsMs: tsMs})
	}

	ms.mu.Lock()
	defer ms.mu.Unlock()
	for _, pt := range parsedTypes {
		ms.metricTypes.Put(pt.Key, pt.Value)
	}
	for _, ps := range parsedSamples {
		key := canonicalSeriesKey(ps.metric, ps.labels)
		ts, ok := ms.seriesMap.Get(key)
		if !ok {
			if len(ms.seriesList) >= ms.maxSeries {
				ms.droppedSeriesTotal++
				ms.overflowSeries.Samples = append(ms.overflowSeries.Samples, Sample{TsMs: ps.tsMs, Val: float64(ms.droppedSeriesTotal)})
				if len(ms.overflowSeries.Samples) > 256 {
					ms.overflowSeries.Samples = ms.overflowSeries.Samples[len(ms.overflowSeries.Samples)-64:]
				}
				continue
			}
			sortLabels(ps.labels)
			ts = &TimeSeries{
				Metric:       ps.metric,
				Labels:       ps.labels,
				CanonicalKey: key,
			}
			ms.seriesMap.Put(key, ts)
			ms.seriesList = append(ms.seriesList, ts)
			existing, _ := ms.byMetric.Get(ps.metric)
			ms.byMetric.Put(ps.metric, append(existing, ts))
		}
		ms.appendSampleLocked(ts, Sample{TsMs: ps.tsMs, Val: ps.val})
		ms.totalIngested++
	}
	return len(parsedSamples), nil
}

func (ms *MetricsStore) appendSampleLocked(ts *TimeSeries, smp Sample) {
	// Keep samples sorted ascending by TsMs; replace if identical timestamp.
	n := len(ts.Samples)
	if n > 0 && ts.Samples[n-1].TsMs == smp.TsMs {
		ts.Samples[n-1].Val = smp.Val
		return
	}
	ts.Samples = append(ts.Samples, smp)
	if n > 0 && ts.Samples[n-1].TsMs > smp.TsMs {
		for i := len(ts.Samples) - 1; i > 0 && ts.Samples[i].TsMs < ts.Samples[i-1].TsMs; i-- {
			ts.Samples[i], ts.Samples[i-1] = ts.Samples[i-1], ts.Samples[i]
		}
	}
	// Periodically snapshot compact colx Gorilla/DeltaOfDelta representation.
	if len(ts.Samples)%64 == 0 && len(ts.Samples) > 0 {
		tsArr := make([]int64, len(ts.Samples))
		valArr := make([]float64, len(ts.Samples))
		for i, s := range ts.Samples {
			tsArr[i] = s.TsMs
			valArr[i] = s.Val
		}
		ts.ColTsBytes = colx.DeltaOfDeltaEncode(tsArr)
		ts.ColValBytes = colx.GorillaEncode(valArr)
	}
	if len(ts.Samples) > 4096 {
		ts.Samples = ts.Samples[len(ts.Samples)-2048:]
	}
}

func parseDurationMs(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "ms") {
		n, err := strconv.ParseInt(strings.TrimSuffix(s, "ms"), 10, 64)
		return n, err
	}
	if len(s) < 2 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	unit := s[len(s)-1]
	n, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
	if err != nil {
		return 0, err
	}
	switch unit {
	case 's':
		return n * 1000, nil
	case 'm':
		return n * 60 * 1000, nil
	case 'h':
		return n * 3600 * 1000, nil
	default:
		return 0, fmt.Errorf("unknown duration unit %q", s)
	}
}

func parseSelector(sel string) (metric string, matchers []LabelPair, err error) {
	sel = strings.TrimSpace(sel)
	if idx := strings.IndexByte(sel, '{'); idx >= 0 {
		endIdx := strings.LastIndexByte(sel, '}')
		if endIdx < idx {
			return "", nil, errors.New("unclosed selector brace")
		}
		metric = strings.TrimSpace(sel[:idx])
		matchers, err = parseLabelsBlock(sel[idx+1 : endIdx])
		return metric, matchers, err
	}
	return sel, nil, nil
}

func seriesMatches(ts *TimeSeries, matchers []LabelPair) bool {
	for _, m := range matchers {
		found := false
		for _, lp := range ts.Labels {
			if lp.Key == m.Key && lp.Value == m.Value {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func seriesLabel(ts *TimeSeries, key string) (string, bool) {
	for _, lp := range ts.Labels {
		if lp.Key == key {
			return lp.Value, true
		}
	}
	return "", false
}

// ComputeCounterResetRate calculates counter-reset-aware piecewise delta sum divided by dt_sec.
func ComputeCounterResetRate(samples []Sample, winMs int64, nowMs int64) float64 {
	if len(samples) < 2 {
		return 0
	}
	refEnd := nowMs
	// Check if samples exist in [nowMs - winMs, nowMs]; if none and dataset is historical/external, anchor at latest sample.
	inWin := collectWindowSamples(samples, refEnd, winMs)
	if len(inWin) < 2 {
		latestTs := samples[len(samples)-1].TsMs
		if refEnd <= 0 || latestTs < refEnd-winMs {
			inWin = collectWindowSamples(samples, latestTs, winMs)
		}
	}
	if len(inWin) < 2 {
		return 0
	}
	totalInc := 0.0
	for i := 1; i < len(inWin); i++ {
		prev := inWin[i-1].Val
		curr := inWin[i].Val
		if curr >= prev {
			totalInc += curr - prev
		} else {
			// Counter Reset detected (e.g., 9500 -> 120 after restart).
			totalInc += curr
		}
	}
	dtSec := float64(inWin[len(inWin)-1].TsMs-inWin[0].TsMs) / 1000.0
	if dtSec <= 0 {
		return 0
	}
	return totalInc / dtSec
}

func collectWindowSamples(samples []Sample, endMs, winMs int64) []Sample {
	if winMs <= 0 {
		return samples
	}
	startMs := endMs - winMs
	var out []Sample
	for _, s := range samples {
		if s.TsMs >= startMs && s.TsMs <= endMs {
			out = append(out, s)
		}
	}
	return out
}

// QueryRate computes the counter-reset-aware rate(metric{matchers}[winMs]).
func (ms *MetricsStore) QueryRate(metric string, matchers []LabelPair, winMs int64, nowMs int64) (float64, error) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	list, ok := ms.byMetric.Get(metric)
	if !ok || len(list) == 0 {
		return 0, fmt.Errorf("metric %q not found", metric)
	}
	totalRate := 0.0
	matched := 0
	for _, ts := range list {
		if seriesMatches(ts, matchers) {
			matched++
			totalRate += ComputeCounterResetRate(ts.Samples, winMs, nowMs)
		}
	}
	if matched == 0 {
		return 0, fmt.Errorf("no matching series for %q", metric)
	}
	return totalRate, nil
}

type histBucket struct {
	le  float64
	val float64
}

func (ms *MetricsStore) aggregateBucketSeriesLocked(metric string, matchers []LabelPair, winMs int64, nowMs int64, useRate bool) ([]histBucket, error) {
	list, ok := ms.byMetric.Get(metric)
	if !ok || len(list) == 0 {
		return nil, fmt.Errorf("histogram bucket metric %q not found", metric)
	}
	// Group by le value (summing across multiple series matching matchers)
	byLE := mapx.NewStringMap[float64]()
	var leKeys []string
	matched := 0
	for _, ts := range list {
		if !seriesMatches(ts, matchers) {
			continue
		}
		leStr, hasLE := seriesLabel(ts, "le")
		if !hasLE {
			continue
		}
		matched++
		var v float64
		if useRate {
			v = ComputeCounterResetRate(ts.Samples, winMs, nowMs)
		} else if len(ts.Samples) > 0 {
			v = ts.Samples[len(ts.Samples)-1].Val
		}
		if prev, exists := byLE.Get(leStr); exists {
			byLE.Put(leStr, prev+v)
		} else {
			byLE.Put(leStr, v)
			leKeys = append(leKeys, leStr)
		}
	}
	if matched == 0 {
		return nil, fmt.Errorf("no histogram buckets matching %q", metric)
	}
	buckets := make([]histBucket, 0, len(leKeys))
	for _, k := range leKeys {
		leVal, err := parsePromFloat(k)
		if err != nil {
			continue
		}
		v, _ := byLE.Get(k)
		buckets = append(buckets, histBucket{le: leVal, val: v})
	}
	// Sort ascending by le
	for i := 1; i < len(buckets); i++ {
		cur := buckets[i]
		j := i - 1
		for j >= 0 && buckets[j].le > cur.le {
			buckets[j+1] = buckets[j]
			j--
		}
		buckets[j+1] = cur
	}
	return buckets, nil
}

// ComputeHistogramQuantile computes linear-interpolated quantile phi in [0,1] over sorted cumulative buckets.
func ComputeHistogramQuantile(phi float64, buckets []histBucket) float64 {
	if len(buckets) < 2 {
		return math.NaN()
	}
	if phi < 0 {
		return math.Inf(-1)
	}
	if phi > 1 {
		return math.Inf(1)
	}
	// Ensure non-decreasing cumulative counts
	for i := 1; i < len(buckets); i++ {
		if buckets[i].val < buckets[i-1].val {
			buckets[i].val = buckets[i-1].val
		}
	}
	total := buckets[len(buckets)-1].val
	if total <= 0 {
		return math.NaN()
	}
	if phi == 1 {
		return buckets[len(buckets)-2].le
	}
	rank := phi * total
	for i := 0; i < len(buckets); i++ {
		if buckets[i].val >= rank {
			if math.IsInf(buckets[i].le, 1) {
				if i > 0 {
					return buckets[i-1].le
				}
				return 0
			}
			var prevBound, prevCount float64
			if i > 0 {
				prevBound = buckets[i-1].le
				prevCount = buckets[i-1].val
			} else if buckets[0].le <= 0 {
				return buckets[0].le
			}
			currBound := buckets[i].le
			currCount := buckets[i].val
			if currCount == prevCount {
				return prevBound
			}
			return prevBound + (currBound-prevBound)*((rank-prevCount)/(currCount-prevCount))
		}
	}
	return buckets[len(buckets)-2].le
}

// QueryQuantile evaluates histogram_quantile(phi, rate(metric[winMs])).
func (ms *MetricsStore) QueryQuantile(phi float64, metric string, matchers []LabelPair, winMs int64, nowMs int64, useRate bool) (float64, error) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	buckets, err := ms.aggregateBucketSeriesLocked(metric, matchers, winMs, nowMs, useRate)
	if err != nil {
		return 0, err
	}
	return ComputeHistogramQuantile(phi, buckets), nil
}

// QueryExpr evaluates rate(...), histogram_quantile(phi, ...), or instant metric{...} expressions.
func (ms *MetricsStore) QueryExpr(expr string, nowMs int64) (float64, error) {
	s := strings.TrimSpace(expr)
	if strings.HasPrefix(s, "histogram_quantile(") && strings.HasSuffix(s, ")") {
		inner := s[len("histogram_quantile(") : len(s)-1]
		comma := strings.IndexByte(inner, ',')
		if comma < 0 {
			return 0, errors.New("malformed histogram_quantile expression")
		}
		phi, err := strconv.ParseFloat(strings.TrimSpace(inner[:comma]), 64)
		if err != nil {
			return 0, fmt.Errorf("invalid quantile phi: %w", err)
		}
		arg := strings.TrimSpace(inner[comma+1:])
		if strings.HasPrefix(arg, "sum(") && strings.HasSuffix(arg, ")") {
			// allow optional sum(...) wrapper or sum(...) by (le)
			arg = strings.TrimSpace(arg[len("sum(") : len(arg)-1])
		}
		useRate := false
		var winMs int64
		selStr := arg
		if strings.HasPrefix(arg, "rate(") && strings.HasSuffix(arg, ")") {
			useRate = true
			rateInner := strings.TrimSpace(arg[len("rate(") : len(arg)-1])
			lb := strings.LastIndexByte(rateInner, '[')
			rb := strings.LastIndexByte(rateInner, ']')
			if lb < 0 || rb < lb {
				return 0, errors.New("missing window [dur] in rate()")
			}
			winMs, err = parseDurationMs(rateInner[lb+1 : rb])
			if err != nil {
				return 0, err
			}
			selStr = strings.TrimSpace(rateInner[:lb])
		}
		metric, matchers, err := parseSelector(selStr)
		if err != nil {
			return 0, err
		}
		return ms.QueryQuantile(phi, metric, matchers, winMs, nowMs, useRate)
	}

	if strings.HasPrefix(s, "rate(") && strings.HasSuffix(s, ")") {
		rateInner := strings.TrimSpace(s[len("rate(") : len(s)-1])
		lb := strings.LastIndexByte(rateInner, '[')
		rb := strings.LastIndexByte(rateInner, ']')
		if lb < 0 || rb < lb {
			return 0, errors.New("missing window [dur] in rate()")
		}
		winMs, err := parseDurationMs(rateInner[lb+1 : rb])
		if err != nil {
			return 0, err
		}
		metric, matchers, err := parseSelector(strings.TrimSpace(rateInner[:lb]))
		if err != nil {
			return 0, err
		}
		return ms.QueryRate(metric, matchers, winMs, nowMs)
	}

	// Instant scalar selector metric{...}
	metric, matchers, err := parseSelector(s)
	if err != nil {
		return 0, err
	}
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	list, ok := ms.byMetric.Get(metric)
	if !ok || len(list) == 0 {
		return 0, fmt.Errorf("metric %q not found", metric)
	}
	sum := 0.0
	matched := 0
	for _, ts := range list {
		if seriesMatches(ts, matchers) && len(ts.Samples) > 0 {
			matched++
			sum += ts.Samples[len(ts.Samples)-1].Val
		}
	}
	if matched == 0 {
		return 0, fmt.Errorf("no matching series for %q", metric)
	}
	return sum, nil
}
