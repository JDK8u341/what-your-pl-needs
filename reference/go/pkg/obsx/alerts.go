package obsx

import (
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// AlertState represents the lifecycle state of an alerting rule.
type AlertState string

const (
	AlertInactive AlertState = "inactive"
	AlertPending  AlertState = "pending"
	AlertFiring   AlertState = "firing"
	AlertResolved AlertState = "resolved"
)

// AlertRule defines a threshold rule evaluated against MetricsStore.
type AlertRule struct {
	Name      string
	Expr      string
	Threshold float64
	Op        string // ">", ">=", "<", "<=", "=="
	ForMs     int64
	Webhook   string
}

// AlertTransition records a state transition timestamped by the engine clock.
type AlertTransition struct {
	From  AlertState
	To    AlertState
	TsMs  int64
	Value float64
}

// AlertStatus tracks runtime state for one rule.
type AlertStatus struct {
	Rule         AlertRule
	State        AlertState
	PendingSince int64
	FiredAt      int64
	ResolvedAt   int64
	LastValue    float64
	HasValue     bool
	Transitions  []AlertTransition
}

type webhookDelivery struct {
	url     string
	payload []byte
}

// AlertEngine evaluates AlertRules over MetricsStore and dispatches webhooks on Firing/Resolved transitions.
type AlertEngine struct {
	mu             sync.Mutex
	metrics        *MetricsStore
	defaultWebhook string
	rules          *mapx.Map[string, *AlertStatus]
	order          []string
	client         *httpclientx.Client
	stderr         io.Writer
}

// NewAlertEngine constructs an AlertEngine attached to metrics.
func NewAlertEngine(metrics *MetricsStore, defaultWebhook string, stderr io.Writer) *AlertEngine {
	if stderr == nil {
		stderr = io.Discard
	}
	return &AlertEngine{
		metrics:        metrics,
		defaultWebhook: defaultWebhook,
		rules:          mapx.NewStringMap[*AlertStatus](),
		client:         httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 2 * time.Second}),
		stderr:         stderr,
	}
}

// AddRule registers or replaces an alert rule in Inactive state.
func (ae *AlertEngine) AddRule(rule AlertRule) error {
	if strings.TrimSpace(rule.Name) == "" || strings.TrimSpace(rule.Expr) == "" {
		return fmt.Errorf("alert rule requires name and expr")
	}
	switch rule.Op {
	case "", ">", ">=", "<", "<=", "==":
		if rule.Op == "" {
			rule.Op = ">"
		}
	default:
		return fmt.Errorf("unsupported op %q", rule.Op)
	}
	if rule.ForMs < 0 {
		rule.ForMs = 0
	}

	ae.mu.Lock()
	defer ae.mu.Unlock()
	if _, exists := ae.rules.Get(rule.Name); !exists {
		ae.order = append(ae.order, rule.Name)
	}
	ae.rules.Put(rule.Name, &AlertStatus{
		Rule:  rule,
		State: AlertInactive,
	})
	return nil
}

func evalOp(val float64, op string, thr float64) bool {
	if math.IsNaN(val) {
		return false
	}
	switch op {
	case ">":
		return val > thr
	case ">=":
		return val >= thr
	case "<":
		return val < thr
	case "<=":
		return val <= thr
	case "==":
		return val == thr
	default:
		return false
	}
}

func mustJSONCompact(v *jsonx.Value) []byte {
	b, _ := jsonx.EncodeCompact(v)
	return b
}

// Step evaluates all alert rules at nowMs and dispatches Firing/Resolved webhooks synchronously.
func (ae *AlertEngine) Step(nowMs int64) []*AlertStatus {
	ae.mu.Lock()
	var deliveries []webhookDelivery
	for _, name := range ae.order {
		st, ok := ae.rules.Get(name)
		if !ok {
			continue
		}
		val, err := ae.metrics.QueryExpr(st.Rule.Expr, nowMs)
		condTrue := false
		if err == nil {
			st.LastValue = val
			st.HasValue = true
			condTrue = evalOp(val, st.Rule.Op, st.Rule.Threshold)
		} else {
			st.HasValue = false
		}

		prev := st.State
		if !condTrue {
			switch st.State {
			case AlertInactive:
			case AlertPending:
				st.State = AlertInactive
				st.PendingSince = 0
				st.Transitions = append(st.Transitions, AlertTransition{From: prev, To: AlertInactive, TsMs: nowMs, Value: val})
			case AlertFiring:
				st.State = AlertResolved
				st.ResolvedAt = nowMs
				st.PendingSince = 0
				st.Transitions = append(st.Transitions, AlertTransition{From: prev, To: AlertResolved, TsMs: nowMs, Value: val})
				if target := ae.webhookTargetLocked(st); target != "" {
					deliveries = append(deliveries, webhookDelivery{
						url:     target,
						payload: buildWebhookPayload(st, nowMs, val),
					})
				}
			case AlertResolved:
				// Hold Resolved until either cond becomes true again or a distinct cooldown step later if desired;
				// keeping Resolved visible guarantees GET /api/v1/alerts shows "resolved" right after recovery.
			}
		} else {
			switch st.State {
			case AlertInactive, AlertResolved:
				if st.Rule.ForMs == 0 {
					st.State = AlertPending
					st.PendingSince = nowMs
					st.Transitions = append(st.Transitions, AlertTransition{From: prev, To: AlertPending, TsMs: nowMs, Value: val})
					st.State = AlertFiring
					st.FiredAt = nowMs
					st.Transitions = append(st.Transitions, AlertTransition{From: AlertPending, To: AlertFiring, TsMs: nowMs, Value: val})
					if target := ae.webhookTargetLocked(st); target != "" {
						deliveries = append(deliveries, webhookDelivery{
							url:     target,
							payload: buildWebhookPayload(st, nowMs, val),
						})
					}
				} else {
					st.State = AlertPending
					st.PendingSince = nowMs
					st.Transitions = append(st.Transitions, AlertTransition{From: prev, To: AlertPending, TsMs: nowMs, Value: val})
				}
			case AlertPending:
				if nowMs-st.PendingSince >= st.Rule.ForMs {
					st.State = AlertFiring
					st.FiredAt = nowMs
					st.Transitions = append(st.Transitions, AlertTransition{From: prev, To: AlertFiring, TsMs: nowMs, Value: val})
					if target := ae.webhookTargetLocked(st); target != "" {
						deliveries = append(deliveries, webhookDelivery{
							url:     target,
							payload: buildWebhookPayload(st, nowMs, val),
						})
					}
				}
			case AlertFiring:
			}
		}
	}
	snapshot := ae.snapshotLocked()
	ae.mu.Unlock()

	for _, d := range deliveries {
		resp, err := ae.client.Do(&httpclientx.Request{
			Method:  "POST",
			URL:     d.url,
			Headers: []http1x.Header{{Name: "Content-Type", Value: "application/json"}},
			Body:    d.payload,
		})
		if err != nil {
			fmt.Fprintf(ae.stderr, "obs-telemetry: webhook %s error: %v\n", d.url, err)
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	return snapshot
}

func (ae *AlertEngine) webhookTargetLocked(st *AlertStatus) string {
	if st.Rule.Webhook != "" {
		return st.Rule.Webhook
	}
	return ae.defaultWebhook
}

func buildWebhookPayload(st *AlertStatus, nowMs int64, val float64) []byte {
	obj := jsonx.ObjectVal()
	obj.ObjSet("rule", jsonx.StringVal(st.Rule.Name))
	obj.ObjSet("state", jsonx.StringVal(string(st.State)))
	obj.ObjSet("status", jsonx.StringVal(string(st.State)))
	obj.ObjSet("expr", jsonx.StringVal(st.Rule.Expr))
	obj.ObjSet("value", jsonx.FloatVal(val))
	obj.ObjSet("threshold", jsonx.FloatVal(st.Rule.Threshold))
	obj.ObjSet("ts_ms", jsonx.IntVal(nowMs))
	return mustJSONCompact(obj)
}

func (ae *AlertEngine) snapshotLocked() []*AlertStatus {
	out := make([]*AlertStatus, 0, len(ae.order))
	for _, name := range ae.order {
		if st, ok := ae.rules.Get(name); ok {
			cp := *st
			cp.Transitions = append([]AlertTransition(nil), st.Transitions...)
			out = append(out, &cp)
		}
	}
	return out
}

// Snapshot returns current statuses of all registered rules.
func (ae *AlertEngine) Snapshot() []*AlertStatus {
	ae.mu.Lock()
	defer ae.mu.Unlock()
	return ae.snapshotLocked()
}

// AlertsToJSON encodes alert statuses as a JSON array inside an object {"alerts":[...]}.
func AlertsToJSON(statuses []*AlertStatus) *jsonx.Value {
	arr := make([]*jsonx.Value, len(statuses))
	for i, st := range statuses {
		obj := jsonx.ObjectVal()
		obj.ObjSet("name", jsonx.StringVal(st.Rule.Name))
		obj.ObjSet("expr", jsonx.StringVal(st.Rule.Expr))
		obj.ObjSet("state", jsonx.StringVal(string(st.State)))
		obj.ObjSet("threshold", jsonx.FloatVal(st.Rule.Threshold))
		obj.ObjSet("op", jsonx.StringVal(st.Rule.Op))
		obj.ObjSet("for_ms", jsonx.IntVal(st.Rule.ForMs))
		if st.HasValue {
			obj.ObjSet("value", jsonx.FloatVal(st.LastValue))
		}
		trArr := make([]*jsonx.Value, len(st.Transitions))
		for j, tr := range st.Transitions {
			to := jsonx.ObjectVal()
			to.ObjSet("from", jsonx.StringVal(string(tr.From)))
			to.ObjSet("to", jsonx.StringVal(string(tr.To)))
			to.ObjSet("ts_ms", jsonx.IntVal(tr.TsMs))
			to.ObjSet("value", jsonx.FloatVal(tr.Value))
			trArr[j] = to
		}
		obj.ObjSet("transitions", jsonx.ArrayVal(trArr))
		arr[i] = obj
	}
	root := jsonx.ObjectVal()
	root.ObjSet("alerts", jsonx.ArrayVal(arr))
	return root
}
