package obsx

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// Span represents one distributed trace span.
type Span struct {
	TraceID      string
	SpanID       string
	ParentSpanID string
	Service      string
	Name         string
	StartUs      int64
	EndUs        int64
	Flags        string
	Orphan       bool
	Children     []*Span
}

// TraceView represents the reconstructed causal tree and critical path for a trace.
type TraceView struct {
	TraceID             string
	SpanCount           int
	Roots               []*Span
	Orphans             []*Span
	CriticalPathUs      int64
	CriticalPathSpanIDs []string
}

const defaultMaxTraces = 1024

// TraceStore ingests out-of-order W3C Trace Context spans and builds causal trace trees.
type TraceStore struct {
	mu        sync.RWMutex
	traces    *mapx.Map[string, []*Span]
	order     []string
	maxTraces int
}

// NewTraceStore constructs a TraceStore.
func NewTraceStore() *TraceStore {
	return &TraceStore{
		traces:    mapx.NewStringMap[[]*Span](),
		maxTraces: defaultMaxTraces,
	}
}

func isHexStr(s string, exactLen int) bool {
	if len(s) != exactLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func allZeros(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

// ParseTraceparent validates and parses a W3C traceparent header: "00-<32hex>-<16hex>-<2hex>".
func ParseTraceparent(hdr string) (traceID, spanID, flags string, ok bool) {
	hdr = strings.TrimSpace(hdr)
	if len(hdr) != 55 || hdr[2] != '-' || hdr[35] != '-' || hdr[52] != '-' {
		return "", "", "", false
	}
	ver := hdr[0:2]
	if ver != "00" {
		return "", "", "", false
	}
	tid := strings.ToLower(hdr[3:35])
	sid := strings.ToLower(hdr[36:52])
	flg := strings.ToLower(hdr[53:55])
	if !isHexStr(tid, 32) || allZeros(tid) {
		return "", "", "", false
	}
	if !isHexStr(sid, 16) || allZeros(sid) {
		return "", "", "", false
	}
	if !isHexStr(flg, 2) {
		return "", "", "", false
	}
	return tid, sid, flg, true
}

func jsonInt64Field(obj *jsonx.Value, key string) (int64, bool) {
	v, ok := obj.ObjGet(key)
	if !ok || v.Kind != jsonx.KindNumber {
		return 0, false
	}
	n, err := strconv.ParseInt(v.NumRaw, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func jsonStrField(obj *jsonx.Value, key string) string {
	v, ok := obj.ObjGet(key)
	if !ok || v.Kind != jsonx.KindString {
		return ""
	}
	return v.Str
}

// ParseSpansJSON parses JSON `{"spans":[...]}` or `[...]` into validated Span values.
func ParseSpansJSON(data []byte) ([]*Span, error) {
	root, err := jsonx.Parse(data, 64)
	if err != nil {
		return nil, err
	}
	var arr []*jsonx.Value
	switch root.Kind {
	case jsonx.KindArray:
		arr = root.Arr
	case jsonx.KindObject:
		sv, ok := root.ObjGet("spans")
		if !ok || sv.Kind != jsonx.KindArray {
			return nil, errors.New("expected 'spans' array")
		}
		arr = sv.Arr
	default:
		return nil, errors.New("expected JSON object or array")
	}

	out := make([]*Span, 0, len(arr))
	for _, el := range arr {
		if el.Kind != jsonx.KindObject {
			return nil, errors.New("span element must be object")
		}
		traceID := strings.ToLower(jsonStrField(el, "trace_id"))
		spanID := strings.ToLower(jsonStrField(el, "span_id"))
		parentID := strings.ToLower(jsonStrField(el, "parent_span_id"))
		flags := "01"
		if tp := jsonStrField(el, "traceparent"); tp != "" {
			tid, sid, flg, ok := ParseTraceparent(tp)
			if !ok {
				return nil, fmt.Errorf("invalid W3C traceparent %q", tp)
			}
			if traceID == "" {
				traceID = tid
			} else if traceID != tid {
				return nil, errors.New("trace_id does not match traceparent")
			}
			if spanID == "" {
				spanID = sid
			} else if spanID != sid {
				return nil, errors.New("span_id does not match traceparent")
			}
			flags = flg
		}
		if !isHexStr(traceID, 32) || allZeros(traceID) {
			return nil, fmt.Errorf("invalid trace_id %q", traceID)
		}
		if !isHexStr(spanID, 16) || allZeros(spanID) {
			return nil, fmt.Errorf("invalid span_id %q", spanID)
		}
		if parentID != "" && !isHexStr(parentID, 16) {
			return nil, fmt.Errorf("invalid parent_span_id %q", parentID)
		}
		startUs, ok1 := jsonInt64Field(el, "start_us")
		endUs, ok2 := jsonInt64Field(el, "end_us")
		if !ok1 || !ok2 || endUs < startUs {
			return nil, errors.New("invalid start_us/end_us")
		}
		out = append(out, &Span{
			TraceID:      traceID,
			SpanID:       spanID,
			ParentSpanID: parentID,
			Service:      jsonStrField(el, "service"),
			Name:         jsonStrField(el, "name"),
			StartUs:      startUs,
			EndUs:        endUs,
			Flags:        flags,
		})
	}
	return out, nil
}

// IngestSpans adds spans (in any order) into the trace store, bounded by FIFO trace eviction.
func (ts *TraceStore) IngestSpans(spans []*Span) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	maxT := ts.maxTraces
	if maxT <= 0 {
		maxT = defaultMaxTraces
	}
	for _, sp := range spans {
		cp := *sp
		cp.Children = nil
		cp.Orphan = false
		list, exists := ts.traces.Get(cp.TraceID)
		ts.traces.Put(cp.TraceID, append(list, &cp))
		if !exists {
			ts.order = append(ts.order, cp.TraceID)
			for ts.traces.Len() > maxT && len(ts.order) > 0 {
				oldest := ts.order[0]
				copy(ts.order, ts.order[1:])
				ts.order[len(ts.order)-1] = ""
				ts.order = ts.order[:len(ts.order)-1]
				ts.traces.Delete(oldest)
			}
		}
	}
}

func sortSpans(list []*Span) {
	for i := 1; i < len(list); i++ {
		cur := list[i]
		j := i - 1
		for j >= 0 && (list[j].StartUs > cur.StartUs || (list[j].StartUs == cur.StartUs && list[j].SpanID > cur.SpanID)) {
			list[j+1] = list[j]
			j--
		}
		list[j+1] = cur
	}
}

// GetTraceTree reconstructs the causal DAG, marks orphan spans, and computes the exact critical path.
func (ts *TraceStore) GetTraceTree(traceID string) (*TraceView, bool) {
	traceID = strings.ToLower(strings.TrimSpace(traceID))
	ts.mu.RLock()
	rawList, ok := ts.traces.Get(traceID)
	if !ok || len(rawList) == 0 {
		ts.mu.RUnlock()
		return nil, false
	}
	nodes := make([]*Span, 0, len(rawList))
	byID := mapx.NewStringMap[*Span]()
	for _, s := range rawList {
		cp := *s
		cp.Children = nil
		cp.Orphan = false
		if _, exists := byID.Get(cp.SpanID); !exists {
			nodes = append(nodes, &cp)
			byID.Put(cp.SpanID, &cp)
		}
	}
	ts.mu.RUnlock()

	var roots []*Span
	var orphans []*Span
	for _, n := range nodes {
		if n.ParentSpanID == "" || n.ParentSpanID == "0000000000000000" {
			roots = append(roots, n)
			continue
		}
		if p, found := byID.Get(n.ParentSpanID); found {
			p.Children = append(p.Children, n)
		} else {
			n.Orphan = true
			orphans = append(orphans, n)
		}
	}

	sortSpans(roots)
	sortSpans(orphans)
	for _, n := range nodes {
		sortSpans(n.Children)
	}

	// Compute critical path across roots (or orphans if trace has no root).
	var critIDs []string
	var critUs int64
	candidates := roots
	if len(candidates) == 0 {
		candidates = orphans
	}
	var bestRoot *Span
	for _, r := range candidates {
		dur := r.EndUs - r.StartUs
		if bestRoot == nil || dur > critUs {
			bestRoot = r
			critUs = dur
		}
	}
	if bestRoot != nil {
		critIDs, critUs = computeCriticalPath(bestRoot)
	}

	return &TraceView{
		TraceID:             traceID,
		SpanCount:           len(nodes),
		Roots:               roots,
		Orphans:             orphans,
		CriticalPathUs:      critUs,
		CriticalPathSpanIDs: critIDs,
	}, true
}

// computeCriticalPath implements the Jaeger/Dapper backward interval critical path on a rooted span tree.
func computeCriticalPath(u *Span) ([]string, int64) {
	if len(u.Children) == 0 {
		return []string{u.SpanID}, u.EndUs - u.StartUs
	}

	// Walk backward from curEnd = u.EndUs down to u.StartUs picking non-overlapping latest-finishing children.
	type seg struct {
		ids []string
	}
	var childSegs []seg
	curEnd := u.EndUs
	for curEnd > u.StartUs {
		var best *Span
		bestEnd := int64(-1)
		for _, c := range u.Children {
			if c.EndUs <= u.StartUs || c.StartUs >= curEnd {
				continue
			}
			effEnd := c.EndUs
			if effEnd > curEnd {
				effEnd = curEnd
			}
			if best == nil || effEnd > bestEnd || (effEnd == bestEnd && (c.EndUs-c.StartUs) > (best.EndUs-best.StartUs)) {
				best = c
				bestEnd = effEnd
			}
		}
		if best == nil {
			break
		}
		subIDs, _ := computeCriticalPath(best)
		childSegs = append(childSegs, seg{ids: subIDs})
		if best.StartUs >= curEnd {
			break
		}
		curEnd = best.StartUs
	}

	// Reverse childSegs so they appear in chronological order after u.SpanID
	ids := []string{u.SpanID}
	for i := len(childSegs) - 1; i >= 0; i-- {
		ids = append(ids, childSegs[i].ids...)
	}
	return ids, u.EndUs - u.StartUs
}

// SpanToJSON converts a Span subtree to jsonx.Value recursively.
func SpanToJSON(s *Span) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("trace_id", jsonx.StringVal(s.TraceID))
	obj.ObjSet("span_id", jsonx.StringVal(s.SpanID))
	if s.ParentSpanID != "" {
		obj.ObjSet("parent_span_id", jsonx.StringVal(s.ParentSpanID))
	}
	obj.ObjSet("service", jsonx.StringVal(s.Service))
	obj.ObjSet("name", jsonx.StringVal(s.Name))
	obj.ObjSet("start_us", jsonx.IntVal(s.StartUs))
	obj.ObjSet("end_us", jsonx.IntVal(s.EndUs))
	obj.ObjSet("orphan", jsonx.BoolVal(s.Orphan))
	ch := make([]*jsonx.Value, len(s.Children))
	for i, c := range s.Children {
		ch[i] = SpanToJSON(c)
	}
	obj.ObjSet("children", jsonx.ArrayVal(ch))
	return obj
}
