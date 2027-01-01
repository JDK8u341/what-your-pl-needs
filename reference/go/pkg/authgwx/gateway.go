package authgwx

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/httpclientx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/resilx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

// UserConfig defines a user identity for OAuth2/TOTP issuance.
type UserConfig struct {
	Username   string
	Roles      []string
	Dept       string
	TOTPSecret []byte
}

// RouteRule defines an RBAC/ABAC policy rule on normalized request paths.
type RouteRule struct {
	Prefix        string
	Methods       []string
	Public        bool
	Roles         []string
	RequiredScope string
	RequiredDept  string
	Upstream      string
}

// PolicyConfig holds zero-trust gateway policy parsed from TOML.
type PolicyConfig struct {
	Issuer         string
	Audience       string
	Upstream       string
	SkewSeconds    int64
	TokenTTL       int64
	TOTPPeriod     int64
	TOTPDigits     int
	TOTPAlg        string
	TOTPSkewSteps  int64
	RequireTOTP    bool
	AuditLogPath   string
	RateCapacity   int64
	RatePerSec     float64
	DefaultDeny    bool
	InitialKeys    []*KeyEntry
	Users          []*UserConfig
	Routes         []*RouteRule
}

// LoadPolicyConfig parses a TOML policy document using #13 tomlx.
func LoadPolicyConfig(data []byte) (*PolicyConfig, error) {
	tbl, err := tomlx.Parse(data)
	if err != nil {
		return nil, err
	}
	cfg := &PolicyConfig{
		Issuer:        "plforge-auth",
		Audience:      "plforge-api",
		SkewSeconds:   0,
		TokenTTL:      3600,
		TOTPPeriod:    30,
		TOTPDigits:    6,
		TOTPAlg:       "SHA1",
		TOTPSkewSteps: 1,
		DefaultDeny:   true,
	}

	if v, ok := tbl.Entries.Get("issuer"); ok && v.Kind == tomlx.KindString && v.Str != "" {
		cfg.Issuer = v.Str
	}
	if v, ok := tbl.Entries.Get("audience"); ok && v.Kind == tomlx.KindString && v.Str != "" {
		cfg.Audience = v.Str
	}
	if v, ok := tbl.Entries.Get("upstream"); ok {
		if v.Kind == tomlx.KindString {
			cfg.Upstream = v.Str
		} else if v.Kind == tomlx.KindTable && v.Table != nil {
			if u, ok := v.Table.Entries.Get("addr"); ok && u.Kind == tomlx.KindString {
				cfg.Upstream = u.Str
			} else if u, ok := v.Table.Entries.Get("url"); ok && u.Kind == tomlx.KindString {
				cfg.Upstream = u.Str
			}
		}
	}
	if v, ok := tbl.Entries.Get("skew_seconds"); ok && v.Kind == tomlx.KindInt {
		cfg.SkewSeconds = v.Int
	}
	if v, ok := tbl.Entries.Get("token_ttl_seconds"); ok && v.Kind == tomlx.KindInt && v.Int > 0 {
		cfg.TokenTTL = v.Int
	}
	if v, ok := tbl.Entries.Get("totp_period_seconds"); ok && v.Kind == tomlx.KindInt && v.Int > 0 {
		cfg.TOTPPeriod = v.Int
	}
	if v, ok := tbl.Entries.Get("totp_digits"); ok && v.Kind == tomlx.KindInt && v.Int > 0 {
		cfg.TOTPDigits = int(v.Int)
	}
	if v, ok := tbl.Entries.Get("totp_alg"); ok && v.Kind == tomlx.KindString && v.Str != "" {
		cfg.TOTPAlg = v.Str
	}
	if v, ok := tbl.Entries.Get("totp_skew_steps"); ok && v.Kind == tomlx.KindInt {
		cfg.TOTPSkewSteps = v.Int
	}
	if v, ok := tbl.Entries.Get("require_totp"); ok && v.Kind == tomlx.KindBool {
		cfg.RequireTOTP = v.Bool
	}
	if v, ok := tbl.Entries.Get("default_deny"); ok && v.Kind == tomlx.KindBool {
		cfg.DefaultDeny = v.Bool
	}
	if v, ok := tbl.Entries.Get("audit_log_path"); ok && v.Kind == tomlx.KindString {
		cfg.AuditLogPath = v.Str
	}
	if v, ok := tbl.Entries.Get("rate_capacity"); ok && v.Kind == tomlx.KindInt && v.Int > 0 {
		cfg.RateCapacity = v.Int
	}
	if v, ok := tbl.Entries.Get("rate_per_sec"); ok {
		if v.Kind == tomlx.KindFloat {
			cfg.RatePerSec = v.Float
		} else if v.Kind == tomlx.KindInt {
			cfg.RatePerSec = float64(v.Int)
		}
	}

	if keysVal, ok := tbl.Entries.Get("keys"); ok && keysVal.Kind == tomlx.KindArrayOfTables {
		for _, kt := range keysVal.TableArr {
			ke := &KeyEntry{Active: true}
			if v, ok := kt.Entries.Get("kid"); ok && v.Kind == tomlx.KindString {
				ke.Kid = v.Str
			}
			if v, ok := kt.Entries.Get("alg"); ok && v.Kind == tomlx.KindString {
				ke.PinnedAlg = v.Str
			}
			if v, ok := kt.Entries.Get("active"); ok && v.Kind == tomlx.KindBool {
				ke.Active = v.Bool
			}
			if v, ok := kt.Entries.Get("revoked"); ok && v.Kind == tomlx.KindBool {
				ke.Revoked = v.Bool
			}
			if v, ok := kt.Entries.Get("seed_hex"); ok && v.Kind == tomlx.KindString && v.Str != "" {
				b, err := binx.HexDecode(v.Str, true)
				if err != nil || len(b) != 32 {
					return nil, fmt.Errorf("authgwx: invalid seed_hex for kid %q", ke.Kid)
				}
				copy(ke.Seed[:], b)
				ke.HasSeed = true
				kp := DeriveEd25519Keypair(ke.Seed)
				ke.PubKey = kp.PubKey
			}
			if v, ok := kt.Entries.Get("pubkey_hex"); ok && v.Kind == tomlx.KindString && v.Str != "" {
				b, err := binx.HexDecode(v.Str, true)
				if err != nil || len(b) != 32 {
					return nil, fmt.Errorf("authgwx: invalid pubkey_hex for kid %q", ke.Kid)
				}
				copy(ke.PubKey[:], b)
			}
			if v, ok := kt.Entries.Get("secret_hex"); ok && v.Kind == tomlx.KindString && v.Str != "" {
				b, err := binx.HexDecode(v.Str, true)
				if err != nil {
					return nil, fmt.Errorf("authgwx: invalid secret_hex for kid %q", ke.Kid)
				}
				ke.Secret = b
			} else if v, ok := kt.Entries.Get("secret"); ok && v.Kind == tomlx.KindString {
				ke.Secret = []byte(v.Str)
			}
			if ke.Kid != "" && ke.PinnedAlg != "" {
				cfg.InitialKeys = append(cfg.InitialKeys, ke)
			}
		}
	}

	if usersVal, ok := tbl.Entries.Get("users"); ok && usersVal.Kind == tomlx.KindArrayOfTables {
		for _, ut := range usersVal.TableArr {
			uc := &UserConfig{}
			if v, ok := ut.Entries.Get("username"); ok && v.Kind == tomlx.KindString {
				uc.Username = v.Str
			} else if v, ok := ut.Entries.Get("sub"); ok && v.Kind == tomlx.KindString {
				uc.Username = v.Str
			}
			if v, ok := ut.Entries.Get("dept"); ok && v.Kind == tomlx.KindString {
				uc.Dept = v.Str
			}
			if v, ok := ut.Entries.Get("roles"); ok && v.Kind == tomlx.KindArray {
				for _, el := range v.Arr {
					if el.Kind == tomlx.KindString {
						uc.Roles = append(uc.Roles, el.Str)
					}
				}
			}
			if v, ok := ut.Entries.Get("totp_secret_base32"); ok && v.Kind == tomlx.KindString && v.Str != "" {
				b, err := binx.Base32Decode([]byte(strings.ToUpper(v.Str)), false, true, true)
				if err != nil {
					return nil, fmt.Errorf("authgwx: invalid totp_secret_base32 for %q", uc.Username)
				}
				uc.TOTPSecret = b
			} else if v, ok := ut.Entries.Get("totp_secret_hex"); ok && v.Kind == tomlx.KindString && v.Str != "" {
				b, err := binx.HexDecode(v.Str, true)
				if err != nil {
					return nil, fmt.Errorf("authgwx: invalid totp_secret_hex for %q", uc.Username)
				}
				uc.TOTPSecret = b
			} else if v, ok := ut.Entries.Get("totp_secret"); ok && v.Kind == tomlx.KindString && v.Str != "" {
				uc.TOTPSecret = []byte(v.Str)
			}
			if uc.Username != "" {
				cfg.Users = append(cfg.Users, uc)
			}
		}
	}

	parseRoutes := func(arr []*tomlx.TableNode) {
		for _, rt := range arr {
			rr := &RouteRule{}
			if v, ok := rt.Entries.Get("prefix"); ok && v.Kind == tomlx.KindString {
				rr.Prefix = v.Str
			} else if v, ok := rt.Entries.Get("path"); ok && v.Kind == tomlx.KindString {
				rr.Prefix = v.Str
			}
			if v, ok := rt.Entries.Get("public"); ok && v.Kind == tomlx.KindBool {
				rr.Public = v.Bool
			} else if v, ok := rt.Entries.Get("allow_anonymous"); ok && v.Kind == tomlx.KindBool {
				rr.Public = v.Bool
			}
			if v, ok := rt.Entries.Get("required_scope"); ok && v.Kind == tomlx.KindString {
				rr.RequiredScope = v.Str
			}
			if v, ok := rt.Entries.Get("required_dept"); ok && v.Kind == tomlx.KindString {
				rr.RequiredDept = v.Str
			}
			if v, ok := rt.Entries.Get("upstream"); ok && v.Kind == tomlx.KindString {
				rr.Upstream = v.Str
			}
			if v, ok := rt.Entries.Get("roles"); ok && v.Kind == tomlx.KindArray {
				for _, el := range v.Arr {
					if el.Kind == tomlx.KindString {
						rr.Roles = append(rr.Roles, el.Str)
					}
				}
			}
			if v, ok := rt.Entries.Get("methods"); ok && v.Kind == tomlx.KindArray {
				for _, el := range v.Arr {
					if el.Kind == tomlx.KindString {
						rr.Methods = append(rr.Methods, strings.ToUpper(el.Str))
					}
				}
			}
			if rr.Prefix != "" {
				cfg.Routes = append(cfg.Routes, rr)
			}
		}
	}
	if rv, ok := tbl.Entries.Get("routes"); ok && rv.Kind == tomlx.KindArrayOfTables {
		parseRoutes(rv.TableArr)
	}
	if rv, ok := tbl.Entries.Get("rules"); ok && rv.Kind == tomlx.KindArrayOfTables {
		parseRoutes(rv.TableArr)
	}
	return cfg, nil
}

// AuditRecord represents one tamper-evident hash-chained audit entry.
type AuditRecord struct {
	Seq        int64  `json:"seq"`
	TsUnix     int64  `json:"ts_unix"`
	Event      string `json:"event"`
	Subject    string `json:"subject"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	PrevSHA256 string `json:"prev_sha256"`
	EntryHash  string `json:"entry_sha256"`
}

// ComputeAuditEntryHash computes the deterministic SHA-256 link hash for an AuditRecord.
func ComputeAuditEntryHash(rec AuditRecord) string {
	canonical := fmt.Sprintf("%s|%d|%d|%s|%s|%s|%d",
		rec.PrevSHA256, rec.Seq, rec.TsUnix, rec.Event, rec.Subject, rec.Path, rec.Status)
	sum := cryptox.SHA256Sum([]byte(canonical))
	return binx.HexEncodeLower(sum[:])
}

// VerifyAuditChain checks hash-chain integrity across an ordered slice of AuditRecord.
func VerifyAuditChain(records []AuditRecord) bool {
	prev := strings.Repeat("0", 64)
	for i, r := range records {
		if r.Seq != int64(i) || r.PrevSHA256 != prev {
			return false
		}
		if r.EntryHash != ComputeAuditEntryHash(r) {
			return false
		}
		prev = r.EntryHash
	}
	return true
}

// AuditLog maintains an append-only hash-chained audit log.
type AuditLog struct {
	mu      sync.Mutex
	records []AuditRecord
	last    string
}

// NewAuditLog initializes an AuditLog with genesis hash.
func NewAuditLog() *AuditLog {
	return &AuditLog{
		last: strings.Repeat("0", 64),
	}
}

// Append appends an event to the hash-chained audit log.
func (al *AuditLog) Append(tsUnix int64, event, subject, path string, status int) AuditRecord {
	al.mu.Lock()
	defer al.mu.Unlock()
	rec := AuditRecord{
		Seq:        int64(len(al.records)),
		TsUnix:     tsUnix,
		Event:      event,
		Subject:    subject,
		Path:       path,
		Status:     status,
		PrevSHA256: al.last,
	}
	rec.EntryHash = ComputeAuditEntryHash(rec)
	al.last = rec.EntryHash
	al.records = append(al.records, rec)
	return rec
}

// Snapshot returns a copy of all audit records.
func (al *AuditLog) Snapshot() []AuditRecord {
	al.mu.Lock()
	defer al.mu.Unlock()
	out := make([]AuditRecord, len(al.records))
	copy(out, al.records)
	return out
}

// FlushFile writes the JSON audit log cleanly to path if non-empty.
func (al *AuditLog) FlushFile(path string) error {
	if path == "" {
		return nil
	}
	recs := al.Snapshot()
	arr := make([]*jsonx.Value, len(recs))
	for i, r := range recs {
		obj := jsonx.ObjectVal()
		obj.ObjSet("seq", jsonx.IntVal(r.Seq))
		obj.ObjSet("ts_unix", jsonx.IntVal(r.TsUnix))
		obj.ObjSet("event", jsonx.StringVal(r.Event))
		obj.ObjSet("subject", jsonx.StringVal(r.Subject))
		obj.ObjSet("path", jsonx.StringVal(r.Path))
		obj.ObjSet("status", jsonx.IntVal(int64(r.Status)))
		obj.ObjSet("prev_sha256", jsonx.StringVal(r.PrevSHA256))
		obj.ObjSet("entry_sha256", jsonx.StringVal(r.EntryHash))
		arr[i] = obj
	}
	root := jsonx.ObjectVal()
	root.ObjSet("records", jsonx.ArrayVal(arr))
	return os.WriteFile(path, mustJSONCompact(root), 0o600)
}

type authCodeEntry struct {
	Code          string
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	Method        string
	Scope         string
	User          string
	Roles         []string
	Dept          string
	ExpiresAt     int64
	Used          bool
}

// Gateway implements the Zero-Trust Auth & RBAC/ABAC API Gateway.
type Gateway struct {
	cfg         *PolicyConfig
	keyring     *Keyring
	users       *mapx.Map[string, *UserConfig]
	codesMu     sync.Mutex
	codes       *mapx.Map[string, *authCodeEntry]
	totpGuard   *TOTPReplayGuard
	audit       *AuditLog
	clock       resilx.Clock
	virtualClk  *resilx.VirtualClock
	rateMu      sync.Mutex
	rateBucket  *resilx.TokenBucket
	client      *httpclientx.Client
	server      *http1x.Server
	stderr      io.Writer
	mu          sync.Mutex
	nextKidSeq  int
}

// NewGateway constructs a Zero-Trust Gateway from cfg.
func NewGateway(cfg *PolicyConfig, virtualClock bool, stderr io.Writer) *Gateway {
	if cfg == nil {
		cfg = &PolicyConfig{Issuer: "plforge-auth", Audience: "plforge-api", TokenTTL: 3600, TOTPPeriod: 30, TOTPDigits: 6, TOTPAlg: "SHA1", TOTPSkewSteps: 1, DefaultDeny: true}
	}
	var clk resilx.Clock
	var vclk *resilx.VirtualClock
	if virtualClock {
		vclk = resilx.NewVirtualClock()
		// Initialize virtual clock to a realistic unix timestamp (~2025-01-01) so exp/nbf/TOTP work deterministically.
		vclk.Advance(1735689600 * 1000)
		clk = vclk
	} else {
		clk = resilx.NewRealClock()
	}
	kr := NewKeyring()
	for _, k := range cfg.InitialKeys {
		kr.AddKey(k)
	}
	if _, ok := kr.ActiveKey(); !ok {
		_, _ = kr.RotateEdDSA("k1", [32]byte{}, false, false)
	}
	users := mapx.NewStringMap[*UserConfig]()
	for _, u := range cfg.Users {
		users.Put(u.Username, u)
	}
	var tb *resilx.TokenBucket
	if cfg.RateCapacity > 0 && cfg.RatePerSec > 0 {
		tb = resilx.NewTokenBucket(cfg.RateCapacity, cfg.RatePerSec, clk.NowMs())
	}
	if stderr == nil {
		stderr = io.Discard
	}
	gw := &Gateway{
		cfg:        cfg,
		keyring:    kr,
		users:      users,
		codes:      mapx.NewStringMap[*authCodeEntry](),
		totpGuard:  NewTOTPReplayGuard(),
		audit:      NewAuditLog(),
		clock:      clk,
		virtualClk: vclk,
		rateBucket: tb,
		client:     httpclientx.NewClient(httpclientx.ClientOpts{Timeout: 10 * time.Second, MaxRedirects: 0}),
		stderr:     stderr,
	}
	gw.server = http1x.NewServer(gw, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		MaxBodyBytes:   16 * 1024 * 1024,
		ReadTimeout:    30 * time.Second,
	})
	return gw
}

// NowUnix returns the current gateway Unix timestamp in seconds.
func (g *Gateway) NowUnix() int64 {
	if g.virtualClk != nil {
		return g.virtualClk.NowMs() / 1000
	}
	return time.Now().Unix()
}

// Keyring exposes the gateway keyring.
func (g *Gateway) Keyring() *Keyring {
	return g.keyring
}

// Audit returns the gateway audit log.
func (g *Gateway) Audit() *AuditLog {
	return g.audit
}

// Serve serves HTTP/1.1 requests on ln.
func (g *Gateway) Serve(ln net.Listener) error {
	return g.server.Serve(ln)
}

// Close gracefully drains active connections and flushes the audit log.
func (g *Gateway) Close(grace time.Duration) {
	g.server.Shutdown(grace)
	if g.cfg.AuditLogPath != "" {
		_ = g.audit.FlushFile(g.cfg.AuditLogPath)
	}
}

func writeJSONError(w *http1x.ResponseWriter, status int, codeStr string) {
	// Rule 9: sanitized static error JSON with zero secrets, keys, stack traces, or upstream addrs.
	w.SetHeader("Content-Type", "application/json")
	obj := jsonx.ObjectVal()
	obj.ObjSet("error", jsonx.StringVal(codeStr))
	obj.ObjSet("status", jsonx.IntVal(int64(status)))
	_ = w.WriteSimple(status, mustJSONCompact(obj))
}

func writeJSON(w *http1x.ResponseWriter, status int, v *jsonx.Value) {
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(status, mustJSONCompact(v))
}

// ServeHTTP handles control endpoints, OAuth2/PKCE/TOTP issuance, and zero-trust reverse proxying.
func (g *Gateway) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	normPath, err := NormalizeRequestPath(r.Target)
	if err != nil {
		g.audit.Append(g.NowUnix(), "bad_path", "", r.Path, 400)
		writeJSONError(w, 400, "bad_request")
		return
	}

	switch {
	case normPath == "/_clock/advance" && r.Method == "POST":
		g.handleClockAdvance(w, r)
		return
	case normPath == "/oauth/authorize" && r.Method == "GET":
		g.handleOAuthAuthorize(w, r)
		return
	case normPath == "/oauth/token" && r.Method == "POST":
		g.handleOAuthToken(w, r)
		return
	case normPath == "/_admin/rotate-key" && r.Method == "POST":
		g.handleRotateKey(w, r)
		return
	case normPath == "/audit/log" && r.Method == "GET":
		g.handleAuditLog(w, r)
		return
	}

	// Proxy & RBAC/ABAC flow using AuthMiddleware around upstream forwarder.
	h := g.AuthMiddleware(http1x.HandlerFunc(func(rw *http1x.ResponseWriter, req *http1x.Request) {
		g.forwardUpstream(rw, req, normPath)
	}))
	h.ServeHTTP(w, r)
}

func (g *Gateway) handleClockAdvance(w *http1x.ResponseWriter, r *http1x.Request) {
	if g.virtualClk == nil {
		writeJSONError(w, 404, "not_found")
		return
	}
	v, err := jsonx.Parse(r.Body, 16)
	if err != nil || v.Kind != jsonx.KindObject {
		writeJSONError(w, 400, "invalid_json")
		return
	}
	var deltaMs int64
	if mv, ok := v.ObjGet("ms"); ok && mv.Kind == jsonx.KindNumber {
		n, err := strconv.ParseInt(mv.NumRaw, 10, 64)
		if err != nil {
			writeJSONError(w, 400, "invalid_ms")
			return
		}
		deltaMs = n
	} else if sv, ok := v.ObjGet("seconds"); ok && sv.Kind == jsonx.KindNumber {
		n, err := strconv.ParseInt(sv.NumRaw, 10, 64)
		if err != nil {
			writeJSONError(w, 400, "invalid_seconds")
			return
		}
		deltaMs = n * 1000
	} else {
		writeJSONError(w, 400, "missing_delta")
		return
	}
	if deltaMs < 0 {
		writeJSONError(w, 400, "negative_delta")
		return
	}
	_, _ = g.virtualClk.Advance(deltaMs)
	nowMs := g.virtualClk.NowMs()
	resp := jsonx.ObjectVal()
	resp.ObjSet("now_ms", jsonx.IntVal(nowMs))
	resp.ObjSet("now_unix", jsonx.IntVal(nowMs/1000))
	writeJSON(w, 200, resp)
}

func queryMap(raw string) *mapx.Map[string, string] {
	m := mapx.NewStringMap[string]()
	params, err := pathurl.ParseQuery(raw)
	if err != nil {
		return m
	}
	for _, qp := range params {
		m.Put(qp.Key, qp.Value)
	}
	return m
}

func (g *Gateway) handleOAuthAuthorize(w *http1x.ResponseWriter, r *http1x.Request) {
	q := queryMap(r.RawQuery)
	clientID, _ := q.Get("client_id")
	redirectURI, _ := q.Get("redirect_uri")
	challenge, _ := q.Get("code_challenge")
	method, _ := q.Get("code_challenge_method")
	scope, _ := q.Get("scope")
	user, _ := q.Get("user")
	state, _ := q.Get("state")
	rolesStr, _ := q.Get("roles")
	dept, _ := q.Get("dept")

	if challenge == "" || method != "S256" {
		g.audit.Append(g.NowUnix(), "oauth_authorize_rejected", user, "/oauth/authorize", 400)
		writeJSONError(w, 400, "invalid_request")
		return
	}
	if user == "" {
		user = "anonymous"
	}
	var roles []string
	if rolesStr != "" {
		for _, part := range strings.Split(rolesStr, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				roles = append(roles, p)
			}
		}
	}
	if uc, ok := g.users.Get(user); ok {
		if len(roles) == 0 && len(uc.Roles) > 0 {
			roles = append(roles, uc.Roles...)
		}
		if dept == "" {
			dept = uc.Dept
		}
	}

	code := randomHexToken(16)
	entry := &authCodeEntry{
		Code:          code,
		ClientID:      clientID,
		RedirectURI:   redirectURI,
		CodeChallenge: challenge,
		Method:        method,
		Scope:         scope,
		User:          user,
		Roles:         roles,
		Dept:          dept,
		ExpiresAt:     g.NowUnix() + 300,
		Used:          false,
	}
	g.codesMu.Lock()
	g.codes.Put(code, entry)
	g.codesMu.Unlock()

	g.audit.Append(g.NowUnix(), "oauth_authorize", user, "/oauth/authorize", 200)
	resp := jsonx.ObjectVal()
	resp.ObjSet("code", jsonx.StringVal(code))
	if state != "" {
		resp.ObjSet("state", jsonx.StringVal(state))
	}
	resp.ObjSet("expires_in", jsonx.IntVal(300))
	writeJSON(w, 200, resp)
}

func parseTokenParams(r *http1x.Request) *mapx.Map[string, string] {
	m := mapx.NewStringMap[string]()
	bodyStr := strings.TrimSpace(string(r.Body))
	if strings.HasPrefix(bodyStr, "{") {
		if v, err := jsonx.Parse(r.Body, 16); err == nil && v.Kind == jsonx.KindObject {
			v.ObjForEach(func(k string, val *jsonx.Value) {
				if val != nil && val.Kind == jsonx.KindString {
					m.Put(k, val.Str)
				}
			})
			return m
		}
	}
	params, err := pathurl.ParseQuery(bodyStr)
	if err == nil {
		for _, qp := range params {
			m.Put(qp.Key, qp.Value)
		}
	}
	return m
}

func (g *Gateway) handleOAuthToken(w *http1x.ResponseWriter, r *http1x.Request) {
	p := parseTokenParams(r)
	code, _ := p.Get("code")
	verifier, _ := p.Get("code_verifier")
	totpCode, _ := p.Get("totp_code")
	reqAlg, _ := p.Get("alg")
	reqKid, _ := p.Get("kid")

	if code == "" || verifier == "" {
		g.audit.Append(g.NowUnix(), "oauth_token_rejected", "", "/oauth/token", 400)
		writeJSONError(w, 400, "invalid_request")
		return
	}

	g.codesMu.Lock()
	entry, ok := g.codes.Get(code)
	if !ok || entry == nil || entry.Used {
		g.codesMu.Unlock()
		g.audit.Append(g.NowUnix(), "oauth_code_replay_or_missing", "", "/oauth/token", 401)
		writeJSONError(w, 401, "invalid_grant")
		return
	}
	// Single-use code: burn immediately upon redemption attempt.
	entry.Used = true
	g.codesMu.Unlock()

	now := g.NowUnix()
	if now >= entry.ExpiresAt {
		g.audit.Append(now, "oauth_code_expired", entry.User, "/oauth/token", 401)
		writeJSONError(w, 401, "invalid_grant")
		return
	}

	if !VerifyPKCE(verifier, entry.CodeChallenge, entry.Method) {
		g.audit.Append(now, "oauth_pkce_failed", entry.User, "/oauth/token", 401)
		writeJSONError(w, 401, "invalid_grant")
		return
	}

	// Enforce TOTP if user has secret or global require_totp is set (or if totp_code provided).
	var totpSecret []byte
	if uc, ok := g.users.Get(entry.User); ok && len(uc.TOTPSecret) > 0 {
		totpSecret = uc.TOTPSecret
	}
	if len(totpSecret) > 0 || g.cfg.RequireTOTP {
		if totpCode == "" || len(totpSecret) == 0 || !VerifyTOTP(totpSecret, totpCode, now, g.cfg.TOTPPeriod, g.cfg.TOTPDigits, g.cfg.TOTPAlg, g.cfg.TOTPSkewSteps, g.totpGuard, entry.User) {
			g.audit.Append(now, "oauth_totp_failed", entry.User, "/oauth/token", 401)
			writeJSONError(w, 401, "invalid_totp")
			return
		}
	}

	var signKey *KeyEntry
	if reqKid != "" {
		if k, ok := g.keyring.LookupActive(reqKid); ok {
			signKey = k
		}
	} else if reqAlg != "" {
		for _, kid := range g.keyring.ActiveKids() {
			if k, ok := g.keyring.LookupActive(kid); ok && k.PinnedAlg == reqAlg {
				signKey = k
				break
			}
		}
	} else {
		signKey, _ = g.keyring.ActiveKey()
	}
	if signKey == nil {
		g.audit.Append(now, "oauth_no_signing_key", entry.User, "/oauth/token", 500)
		writeJSONError(w, 500, "signing_unavailable")
		return
	}

	claims := &Claims{
		Issuer:    g.cfg.Issuer,
		Audience:  g.cfg.Audience,
		Subject:   entry.User,
		Roles:     entry.Roles,
		Scope:     entry.Scope,
		Dept:      entry.Dept,
		IssuedAt:  now,
		NotBefore: now,
		HasNBF:    true,
		ExpiresAt: now + g.cfg.TokenTTL,
		HasExp:    true,
		JTI:       randomHexToken(8),
	}
	tok, err := SignJWT(claims, signKey)
	if err != nil {
		g.audit.Append(now, "oauth_sign_error", entry.User, "/oauth/token", 500)
		writeJSONError(w, 500, "token_issue_failed")
		return
	}

	g.audit.Append(now, "oauth_token_issued", entry.User, "/oauth/token", 200)
	resp := jsonx.ObjectVal()
	resp.ObjSet("access_token", jsonx.StringVal(tok))
	resp.ObjSet("token_type", jsonx.StringVal("Bearer"))
	resp.ObjSet("expires_in", jsonx.IntVal(g.cfg.TokenTTL))
	resp.ObjSet("kid", jsonx.StringVal(signKey.Kid))
	resp.ObjSet("alg", jsonx.StringVal(signKey.PinnedAlg))
	writeJSON(w, 200, resp)
}

func (g *Gateway) handleRotateKey(w *http1x.ResponseWriter, r *http1x.Request) {
	var newKid, alg, seedHex, secret, revokeKid string
	var revokePrev bool

	if len(bytes.TrimSpace(r.Body)) > 0 {
		v, err := jsonx.Parse(r.Body, 16)
		if err != nil || v.Kind != jsonx.KindObject {
			writeJSONError(w, 400, "invalid_json")
			return
		}
		if kv, ok := v.ObjGet("kid"); ok && kv.Kind == jsonx.KindString {
			newKid = kv.Str
		}
		if av, ok := v.ObjGet("alg"); ok && av.Kind == jsonx.KindString {
			alg = av.Str
		}
		if sv, ok := v.ObjGet("seed_hex"); ok && sv.Kind == jsonx.KindString {
			seedHex = sv.Str
		}
		if hv, ok := v.ObjGet("secret"); ok && hv.Kind == jsonx.KindString {
			secret = hv.Str
		}
		if rpv, ok := v.ObjGet("revoke_previous"); ok && rpv.Kind == jsonx.KindBool {
			revokePrev = rpv.Bool
		}
		if rkv, ok := v.ObjGet("revoke_kid"); ok && rkv.Kind == jsonx.KindString {
			revokeKid = rkv.Str
		}
	}

	if revokeKid != "" {
		g.keyring.RevokeKey(revokeKid)
	}
	if newKid == "" {
		g.mu.Lock()
		g.nextKidSeq++
		seq := g.nextKidSeq
		g.mu.Unlock()
		newKid = fmt.Sprintf("rot-%d-%s", seq, randomHexToken(3))
	}
	if alg == "" {
		alg = "EdDSA"
	}

	var rotated *KeyEntry
	switch alg {
	case "EdDSA":
		var seed [32]byte
		hasSeed := false
		if seedHex != "" {
			b, err := binx.HexDecode(seedHex, true)
			if err != nil || len(b) != 32 {
				writeJSONError(w, 400, "invalid_seed_hex")
				return
			}
			copy(seed[:], b)
			hasSeed = true
		}
		entry, err := g.keyring.RotateEdDSA(newKid, seed, hasSeed, revokePrev)
		if err != nil {
			writeJSONError(w, 500, "rotation_failed")
			return
		}
		rotated = entry
	case "HS256":
		if secret == "" {
			secret = randomHexToken(32)
		}
		if revokePrev {
			for _, id := range g.keyring.ActiveKids() {
				g.keyring.RevokeKey(id)
			}
		}
		entry := &KeyEntry{
			Kid:       newKid,
			PinnedAlg: "HS256",
			Secret:    []byte(secret),
			Active:    true,
		}
		g.keyring.AddKey(entry)
		rotated = entry
	default:
		writeJSONError(w, 400, "unsupported_alg")
		return
	}

	g.audit.Append(g.NowUnix(), "key_rotated", rotated.Kid, "/_admin/rotate-key", 200)
	resp := jsonx.ObjectVal()
	resp.ObjSet("kid", jsonx.StringVal(rotated.Kid))
	resp.ObjSet("alg", jsonx.StringVal(rotated.PinnedAlg))
	if rotated.PinnedAlg == "EdDSA" {
		resp.ObjSet("pubkey_hex", jsonx.StringVal(binx.HexEncodeLower(rotated.PubKey[:])))
	}
	kids := g.keyring.ActiveKids()
	arr := make([]*jsonx.Value, len(kids))
	for i, k := range kids {
		arr[i] = jsonx.StringVal(k)
	}
	resp.ObjSet("active_kids", jsonx.ArrayVal(arr))
	writeJSON(w, 200, resp)
}

func (g *Gateway) handleAuditLog(w *http1x.ResponseWriter, r *http1x.Request) {
	recs := g.audit.Snapshot()
	arr := make([]*jsonx.Value, len(recs))
	for i, rec := range recs {
		obj := jsonx.ObjectVal()
		obj.ObjSet("seq", jsonx.IntVal(rec.Seq))
		obj.ObjSet("ts_unix", jsonx.IntVal(rec.TsUnix))
		obj.ObjSet("event", jsonx.StringVal(rec.Event))
		obj.ObjSet("subject", jsonx.StringVal(rec.Subject))
		obj.ObjSet("path", jsonx.StringVal(rec.Path))
		obj.ObjSet("status", jsonx.IntVal(int64(rec.Status)))
		obj.ObjSet("prev_sha256", jsonx.StringVal(rec.PrevSHA256))
		obj.ObjSet("entry_sha256", jsonx.StringVal(rec.EntryHash))
		arr[i] = obj
	}
	resp := jsonx.ObjectVal()
	resp.ObjSet("records", jsonx.ArrayVal(arr))
	resp.ObjSet("valid", jsonx.BoolVal(VerifyAuditChain(recs)))
	writeJSON(w, 200, resp)
}

func (g *Gateway) matchRoute(normPath, method string) *RouteRule {
	var best *RouteRule
	bestLen := -1
	for _, rr := range g.cfg.Routes {
		if !MatchPrefixPath(normPath, rr.Prefix) {
			continue
		}
		if len(rr.Methods) > 0 {
			matched := false
			for _, m := range rr.Methods {
				if m == strings.ToUpper(method) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if len(rr.Prefix) > bestLen {
			best = rr
			bestLen = len(rr.Prefix)
		}
	}
	return best
}

// AuthMiddleware wraps next with pre-auth URL normalization, rate limiting, JWT verification, and RBAC/ABAC checks.
func (g *Gateway) AuthMiddleware(next http1x.Handler) http1x.Handler {
	return http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		normPath, err := NormalizeRequestPath(r.Target)
		if err != nil {
			g.audit.Append(g.NowUnix(), "bad_path", "", r.Path, 400)
			writeJSONError(w, 400, "bad_request")
			return
		}
		if g.rateBucket != nil {
			g.rateMu.Lock()
			allowed := g.rateBucket.Take(g.clock.NowMs())
			g.rateMu.Unlock()
			if !allowed {
				g.audit.Append(g.NowUnix(), "rate_limited", "", normPath, 429)
				writeJSONError(w, 429, "rate_limited")
				return
			}
		}

		rule := g.matchRoute(normPath, r.Method)
		if rule != nil && rule.Public {
			g.audit.Append(g.NowUnix(), "allow_public", "anonymous", normPath, 200)
			next.ServeHTTP(w, r)
			return
		}

		authHdr, ok := r.GetHeader("Authorization")
		if !ok || !strings.HasPrefix(authHdr, "Bearer ") {
			g.audit.Append(g.NowUnix(), "missing_bearer", "", normPath, 401)
			writeJSONError(w, 401, "unauthorized")
			return
		}
		tok := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
		claims, err := VerifyJWT(tok, g.keyring, g.cfg.Issuer, g.cfg.Audience, g.NowUnix(), g.cfg.SkewSeconds)
		if err != nil {
			g.audit.Append(g.NowUnix(), "jwt_rejected", "", normPath, 401)
			writeJSONError(w, 401, "unauthorized")
			return
		}

		if rule == nil {
			if g.cfg.DefaultDeny && len(g.cfg.Routes) > 0 {
				g.audit.Append(g.NowUnix(), "rbac_no_route_deny", claims.Subject, normPath, 403)
				writeJSONError(w, 403, "forbidden")
				return
			}
		} else {
			if len(rule.Roles) > 0 {
				hasRole := false
				for _, reqRole := range rule.Roles {
					if claims.HasRole(reqRole) {
						hasRole = true
						break
					}
				}
				if !hasRole {
					g.audit.Append(g.NowUnix(), "rbac_role_denied", claims.Subject, normPath, 403)
					writeJSONError(w, 403, "forbidden")
					return
				}
			}
			if rule.RequiredScope != "" {
				hasScope := false
				for _, sc := range strings.Fields(claims.Scope) {
					if sc == rule.RequiredScope {
						hasScope = true
						break
					}
				}
				if !hasScope {
					g.audit.Append(g.NowUnix(), "abac_scope_denied", claims.Subject, normPath, 403)
					writeJSONError(w, 403, "forbidden")
					return
				}
			}
			if rule.RequiredDept != "" && claims.Dept != rule.RequiredDept {
				g.audit.Append(g.NowUnix(), "abac_dept_denied", claims.Subject, normPath, 403)
				writeJSONError(w, 403, "forbidden")
				return
			}
		}

		// Attach verified identity headers before forwarding.
		r.Headers = append(r.Headers,
			http1x.Header{Name: "X-Auth-Subject", Value: claims.Subject},
			http1x.Header{Name: "X-Auth-Roles", Value: strings.Join(claims.Roles, ",")},
		)
		g.audit.Append(g.NowUnix(), "allow_authorized", claims.Subject, normPath, 200)
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) forwardUpstream(w *http1x.ResponseWriter, r *http1x.Request, normPath string) {
	upstream := g.cfg.Upstream
	if rule := g.matchRoute(normPath, r.Method); rule != nil && rule.Upstream != "" {
		upstream = rule.Upstream
	}
	if upstream == "" {
		writeJSONError(w, 502, "bad_gateway")
		return
	}
	if !strings.HasPrefix(upstream, "http://") {
		upstream = "http://" + upstream
	}
	upstream = strings.TrimRight(upstream, "/")
	targetURL := upstream + normPath
	if r.RawQuery != "" {
		targetURL += "?" + r.RawQuery
	}
	var outHdrs []http1x.Header
	for _, h := range r.Headers {
		ln := strings.ToLower(h.Name)
		if ln == "host" || ln == "connection" || ln == "content-length" || ln == "transfer-encoding" {
			continue
		}
		outHdrs = append(outHdrs, h)
	}
	resp, err := g.client.Do(&httpclientx.Request{
		Method:  r.Method,
		URL:     targetURL,
		Headers: outHdrs,
		Body:    r.Body,
	})
	if err != nil {
		writeJSONError(w, 502, "bad_gateway")
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		writeJSONError(w, 502, "bad_gateway")
		return
	}
	for _, h := range resp.Headers {
		ln := strings.ToLower(h.Name)
		if ln == "content-length" || ln == "transfer-encoding" || ln == "connection" {
			continue
		}
		w.SetHeader(h.Name, h.Value)
	}
	_ = w.WriteSimple(resp.StatusCode, body)
}
