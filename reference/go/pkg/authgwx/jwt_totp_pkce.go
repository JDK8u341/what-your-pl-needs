package authgwx

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
)

// KV holds a string attribute pair without using built-in Go maps.
type KV struct {
	Key   string
	Value string
}

// KeyEntry defines an authentication key with strict algorithm pinning.
type KeyEntry struct {
	Kid       string
	PinnedAlg string // "EdDSA" or "HS256"
	Seed      [32]byte
	HasSeed   bool
	PubKey    [32]byte
	Secret    []byte
	Active    bool
	Revoked   bool
}

// Keyring stores keys keyed by kid using mapx (zero Go built-in maps).
type Keyring struct {
	mu         sync.RWMutex
	keys       *mapx.Map[string, *KeyEntry]
	order      []string
	defaultKid string
}

// NewKeyring constructs an empty Keyring.
func NewKeyring() *Keyring {
	return &Keyring{
		keys: mapx.NewStringMap[*KeyEntry](),
	}
}

// AddKey registers or replaces a KeyEntry in the keyring.
func (kr *Keyring) AddKey(entry *KeyEntry) {
	if entry == nil || entry.Kid == "" {
		return
	}
	kr.mu.Lock()
	defer kr.mu.Unlock()
	if _, exists := kr.keys.Get(entry.Kid); !exists {
		kr.order = append(kr.order, entry.Kid)
	}
	cp := *entry
	if len(entry.Secret) > 0 {
		cp.Secret = append([]byte(nil), entry.Secret...)
	}
	kr.keys.Put(entry.Kid, &cp)
	if cp.Active && !cp.Revoked {
		kr.defaultKid = cp.Kid
	}
}

// LookupActive returns an active, non-revoked key by kid.
func (kr *Keyring) LookupActive(kid string) (*KeyEntry, bool) {
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	k, ok := kr.keys.Get(kid)
	if !ok || k == nil || !k.Active || k.Revoked {
		return nil, false
	}
	cp := *k
	if len(k.Secret) > 0 {
		cp.Secret = append([]byte(nil), k.Secret...)
	}
	return &cp, true
}

// ActiveKey returns the current default signing key.
func (kr *Keyring) ActiveKey() (*KeyEntry, bool) {
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	if kr.defaultKid != "" {
		if k, ok := kr.keys.Get(kr.defaultKid); ok && k.Active && !k.Revoked {
			cp := *k
			if len(k.Secret) > 0 {
				cp.Secret = append([]byte(nil), k.Secret...)
			}
			return &cp, true
		}
	}
	for i := len(kr.order) - 1; i >= 0; i-- {
		if k, ok := kr.keys.Get(kr.order[i]); ok && k.Active && !k.Revoked {
			cp := *k
			if len(k.Secret) > 0 {
				cp.Secret = append([]byte(nil), k.Secret...)
			}
			return &cp, true
		}
	}
	return nil, false
}

// RevokeKey marks a key as revoked.
func (kr *Keyring) RevokeKey(kid string) bool {
	kr.mu.Lock()
	defer kr.mu.Unlock()
	k, ok := kr.keys.Get(kid)
	if !ok {
		return false
	}
	k.Revoked = true
	k.Active = false
	if kr.defaultKid == kid {
		kr.defaultKid = ""
	}
	return true
}

// RotateEdDSA adds a new EdDSA key (generating a random seed if zero) and optionally revokes previous keys.
func (kr *Keyring) RotateEdDSA(newKid string, seed [32]byte, hasSeed bool, revokePrevious bool) (*KeyEntry, error) {
	if !hasSeed {
		if err := (logx.SystemEntropy{}).ReadBytes(seed[:]); err != nil {
			return nil, err
		}
	}
	kp := DeriveEd25519Keypair(seed)
	kr.mu.Lock()
	if revokePrevious {
		for _, id := range kr.order {
			if k, ok := kr.keys.Get(id); ok {
				k.Revoked = true
				k.Active = false
			}
		}
	}
	kr.mu.Unlock()
	entry := &KeyEntry{
		Kid:       newKid,
		PinnedAlg: "EdDSA",
		Seed:      seed,
		HasSeed:   true,
		PubKey:    kp.PubKey,
		Active:    true,
		Revoked:   false,
	}
	kr.AddKey(entry)
	return entry, nil
}

// ActiveKids returns all active kid identifiers in insertion order.
func (kr *Keyring) ActiveKids() []string {
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	var out []string
	for _, id := range kr.order {
		if k, ok := kr.keys.Get(id); ok && k.Active && !k.Revoked {
			out = append(out, id)
		}
	}
	return out
}

// Claims represents validated JWT claims.
type Claims struct {
	Issuer    string
	Audience  string
	Subject   string
	Roles     []string
	Scope     string
	Dept      string
	IssuedAt  int64
	NotBefore int64
	HasNBF    bool
	ExpiresAt int64
	HasExp    bool
	JTI       string
	Extra     []KV
}

// HasRole checks whether the subject possesses the named role.
func (c *Claims) HasRole(role string) bool {
	for _, r := range c.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// ExtraAttr retrieves a custom string claim.
func (c *Claims) ExtraAttr(k string) (string, bool) {
	for _, kv := range c.Extra {
		if kv.Key == k {
			return kv.Value, true
		}
	}
	return "", false
}

func decodeB64URLFlexible(s string) ([]byte, error) {
	if s == "" {
		return nil, errors.New("empty base64url segment")
	}
	trimmed := strings.TrimRight(s, "=")
	return binx.Base64Decode([]byte(trimmed), true, true, false)
}

// SignJWT signs claims into a compact JWS using the key's PinnedAlg ("EdDSA" or "HS256").
func SignJWT(claims *Claims, key *KeyEntry) (string, error) {
	if claims == nil || key == nil {
		return "", errors.New("authgwx: nil claims or key")
	}
	if key.PinnedAlg != "EdDSA" && key.PinnedAlg != "HS256" {
		return "", fmt.Errorf("authgwx: unsupported pinned alg %q", key.PinnedAlg)
	}

	hdr := jsonx.ObjectVal()
	hdr.ObjSet("alg", jsonx.StringVal(key.PinnedAlg))
	hdr.ObjSet("typ", jsonx.StringVal("JWT"))
	if key.Kid != "" {
		hdr.ObjSet("kid", jsonx.StringVal(key.Kid))
	}
	hdrB64 := binx.Base64Encode(mustJSONCompact(hdr), true, true)

	pay := jsonx.ObjectVal()
	if claims.Issuer != "" {
		pay.ObjSet("iss", jsonx.StringVal(claims.Issuer))
	}
	if claims.Audience != "" {
		pay.ObjSet("aud", jsonx.StringVal(claims.Audience))
	}
	if claims.Subject != "" {
		pay.ObjSet("sub", jsonx.StringVal(claims.Subject))
	}
	if len(claims.Roles) > 0 {
		arr := make([]*jsonx.Value, len(claims.Roles))
		for i, r := range claims.Roles {
			arr[i] = jsonx.StringVal(r)
		}
		pay.ObjSet("roles", jsonx.ArrayVal(arr))
	}
	if claims.Scope != "" {
		pay.ObjSet("scope", jsonx.StringVal(claims.Scope))
	}
	if claims.Dept != "" {
		pay.ObjSet("dept", jsonx.StringVal(claims.Dept))
	}
	if claims.IssuedAt != 0 {
		pay.ObjSet("iat", jsonx.IntVal(claims.IssuedAt))
	}
	if claims.HasNBF || claims.NotBefore != 0 {
		pay.ObjSet("nbf", jsonx.IntVal(claims.NotBefore))
	}
	if claims.HasExp || claims.ExpiresAt != 0 {
		pay.ObjSet("exp", jsonx.IntVal(claims.ExpiresAt))
	}
	if claims.JTI != "" {
		pay.ObjSet("jti", jsonx.StringVal(claims.JTI))
	}
	for _, kv := range claims.Extra {
		pay.ObjSet(kv.Key, jsonx.StringVal(kv.Value))
	}
	payB64 := binx.Base64Encode(mustJSONCompact(pay), true, true)

	signingInput := hdrB64 + "." + payB64
	var sigBytes []byte
	switch key.PinnedAlg {
	case "EdDSA":
		if !key.HasSeed {
			return "", errors.New("authgwx: EdDSA signing key lacks private seed")
		}
		sig := Ed25519Sign(key.Seed, []byte(signingInput))
		sigBytes = sig[:]
	case "HS256":
		if len(key.Secret) == 0 {
			return "", errors.New("authgwx: HS256 signing key lacks secret")
		}
		mac := cryptox.HMACSHA256(key.Secret, []byte(signingInput))
		sigBytes = mac[:]
	}
	sigB64 := binx.Base64Encode(sigBytes, true, true)
	return signingInput + "." + sigB64, nil
}

// VerifyJWT strictly validates a JWT against a keyring with alg pinning, exp/nbf, and iss/aud checks.
func VerifyJWT(token string, kr *Keyring, expectedIss, expectedAud string, nowUnix int64, skewSec int64) (*Claims, error) {
	if kr == nil {
		return nil, errors.New("401: missing keyring")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("401: malformed jwt")
	}
	hdrB64, payB64, sigB64 := parts[0], parts[1], parts[2]
	if hdrB64 == "" || payB64 == "" || sigB64 == "" {
		return nil, errors.New("401: empty jwt segment")
	}

	hdrRaw, err := decodeB64URLFlexible(hdrB64)
	if err != nil {
		return nil, errors.New("401: invalid header encoding")
	}
	hdrVal, err := jsonx.Parse(hdrRaw, 16)
	if err != nil || hdrVal.Kind != jsonx.KindObject {
		return nil, errors.New("401: invalid header json")
	}

	algVal, ok := hdrVal.ObjGet("alg")
	if !ok || algVal.Kind != jsonx.KindString {
		return nil, errors.New("401: missing alg")
	}
	alg := algVal.Str
	// Rule 1: defeat alg:none
	if alg == "" || strings.EqualFold(alg, "none") {
		return nil, errors.New("401: alg none forbidden")
	}

	kidVal, ok := hdrVal.ObjGet("kid")
	if !ok || kidVal.Kind != jsonx.KindString || kidVal.Str == "" {
		return nil, errors.New("401: missing kid")
	}
	kid := kidVal.Str

	key, ok := kr.LookupActive(kid)
	if !ok {
		return nil, errors.New("401: unknown or revoked kid")
	}
	// Rule 2: strict algorithm pinning defeats EdDSA -> HS256 key confusion!
	if alg != key.PinnedAlg {
		return nil, errors.New("401: algorithm confusion rejected")
	}

	sigBytes, err := decodeB64URLFlexible(sigB64)
	if err != nil {
		return nil, errors.New("401: invalid signature encoding")
	}
	signingInput := hdrB64 + "." + payB64
	switch key.PinnedAlg {
	case "EdDSA":
		if len(sigBytes) != 64 {
			return nil, errors.New("401: invalid ed25519 signature length")
		}
		var sig64 [64]byte
		copy(sig64[:], sigBytes)
		if !Ed25519Verify(key.PubKey, []byte(signingInput), sig64) {
			return nil, errors.New("401: invalid signature")
		}
	case "HS256":
		if len(key.Secret) == 0 || len(sigBytes) != 32 {
			return nil, errors.New("401: invalid hmac signature")
		}
		expected := cryptox.HMACSHA256(key.Secret, []byte(signingInput))
		if !cryptox.ConstantTimeEqual(expected[:], sigBytes) {
			return nil, errors.New("401: invalid signature")
		}
	default:
		return nil, errors.New("401: unsupported pinned algorithm")
	}

	payRaw, err := decodeB64URLFlexible(payB64)
	if err != nil {
		return nil, errors.New("401: invalid payload encoding")
	}
	payVal, err := jsonx.Parse(payRaw, 32)
	if err != nil || payVal.Kind != jsonx.KindObject {
		return nil, errors.New("401: invalid payload json")
	}

	claims := &Claims{}
	if v, ok := payVal.ObjGet("iss"); ok && v.Kind == jsonx.KindString {
		claims.Issuer = v.Str
	}
	if v, ok := payVal.ObjGet("aud"); ok {
		switch v.Kind {
		case jsonx.KindString:
			claims.Audience = v.Str
		case jsonx.KindArray:
			for _, el := range v.Arr {
				if el.Kind == jsonx.KindString && el.Str == expectedAud {
					claims.Audience = el.Str
					break
				}
			}
			if claims.Audience == "" && len(v.Arr) > 0 && v.Arr[0].Kind == jsonx.KindString {
				claims.Audience = v.Arr[0].Str
			}
		}
	}
	if v, ok := payVal.ObjGet("sub"); ok && v.Kind == jsonx.KindString {
		claims.Subject = v.Str
	}
	if v, ok := payVal.ObjGet("scope"); ok && v.Kind == jsonx.KindString {
		claims.Scope = v.Str
	}
	if v, ok := payVal.ObjGet("dept"); ok && v.Kind == jsonx.KindString {
		claims.Dept = v.Str
	}
	if v, ok := payVal.ObjGet("jti"); ok && v.Kind == jsonx.KindString {
		claims.JTI = v.Str
	}
	if v, ok := payVal.ObjGet("roles"); ok && v.Kind == jsonx.KindArray {
		for _, r := range v.Arr {
			if r.Kind == jsonx.KindString {
				claims.Roles = append(claims.Roles, r.Str)
			}
		}
	}
	if v, ok := payVal.ObjGet("role"); ok && v.Kind == jsonx.KindString {
		claims.Roles = append(claims.Roles, v.Str)
	}
	if v, ok := payVal.ObjGet("iat"); ok && v.Kind == jsonx.KindNumber {
		if n, err := strconv.ParseInt(v.NumRaw, 10, 64); err == nil {
			claims.IssuedAt = n
		}
	}
	if v, ok := payVal.ObjGet("nbf"); ok {
		if v.Kind != jsonx.KindNumber {
			return nil, errors.New("401: invalid nbf")
		}
		n, err := strconv.ParseInt(v.NumRaw, 10, 64)
		if err != nil {
			return nil, errors.New("401: invalid nbf")
		}
		claims.NotBefore = n
		claims.HasNBF = true
	}
	if v, ok := payVal.ObjGet("exp"); ok {
		if v.Kind != jsonx.KindNumber {
			return nil, errors.New("401: invalid exp")
		}
		n, err := strconv.ParseInt(v.NumRaw, 10, 64)
		if err != nil {
			return nil, errors.New("401: invalid exp")
		}
		claims.ExpiresAt = n
		claims.HasExp = true
	}
	payVal.ObjForEach(func(k string, v *jsonx.Value) {
		switch k {
		case "iss", "aud", "sub", "roles", "role", "scope", "dept", "iat", "nbf", "exp", "jti":
			return
		default:
			if v != nil && v.Kind == jsonx.KindString {
				claims.Extra = append(claims.Extra, KV{Key: k, Value: v.Str})
			}
		}
	})

	// Rule 4: exp / nbf enforcement
	if !claims.HasExp {
		return nil, errors.New("401: missing exp")
	}
	if nowUnix >= claims.ExpiresAt+skewSec {
		return nil, errors.New("401: token expired")
	}
	if claims.HasNBF && nowUnix+skewSec < claims.NotBefore {
		return nil, errors.New("401: token not yet active")
	}
	// Rule 5: iss / aud enforcement
	if expectedIss != "" && claims.Issuer != expectedIss {
		return nil, errors.New("401: issuer mismatch")
	}
	if expectedAud != "" && claims.Audience != expectedAud {
		return nil, errors.New("401: audience mismatch")
	}
	return claims, nil
}

func hmacSHA512(key, msg []byte) [64]byte {
	var k [128]byte
	if len(key) > 128 {
		sum := SHA512Sum(key)
		copy(k[:], sum[:])
	} else {
		copy(k[:], key)
	}
	var ipad, opad [128]byte
	for i := 0; i < 128; i++ {
		ipad[i] = k[i] ^ 0x36
		opad[i] = k[i] ^ 0x5c
	}
	inner := make([]byte, 128+len(msg))
	copy(inner[:128], ipad[:])
	copy(inner[128:], msg)
	ih := SHA512Sum(inner)
	outer := make([]byte, 128+64)
	copy(outer[:128], opad[:])
	copy(outer[128:], ih[:])
	return SHA512Sum(outer)
}

// ComputeTOTP computes an RFC 6238 TOTP code for the given step counter / unix timestamp.
func ComputeTOTP(secret []byte, unixSec int64, periodSec int64, digits int, alg string) (string, error) {
	if periodSec <= 0 {
		periodSec = 30
	}
	if digits <= 0 {
		digits = 6
	}
	if digits > 10 {
		return "", errors.New("authgwx: invalid totp digits")
	}
	step := uint64(unixSec / periodSec)
	var msg [8]byte
	for i := 7; i >= 0; i-- {
		msg[i] = byte(step)
		step >>= 8
	}

	var digest []byte
	switch strings.ToUpper(alg) {
	case "", "SHA1", "HMAC-SHA1":
		s := hmacSHA1(secret, msg[:])
		digest = s[:]
	case "SHA256", "HMAC-SHA256":
		s := cryptox.HMACSHA256(secret, msg[:])
		digest = s[:]
	case "SHA512", "HMAC-SHA512":
		s := hmacSHA512(secret, msg[:])
		digest = s[:]
	default:
		return "", fmt.Errorf("authgwx: unsupported TOTP alg %q", alg)
	}

	offset := int(digest[len(digest)-1] & 0x0f)
	binCode := (uint32(digest[offset]&0x7f) << 24) |
		(uint32(digest[offset+1]) << 16) |
		(uint32(digest[offset+2]) << 8) |
		uint32(digest[offset+3])

	mod := uint32(1)
	for i := 0; i < digits; i++ {
		mod *= 10
	}
	code := binCode % mod
	s := strconv.FormatUint(uint64(code), 10)
	for len(s) < digits {
		s = "0" + s
	}
	return s, nil
}

// TOTPReplayGuard tracks last accepted step per subject to defeat same-step TOTP replay.
type TOTPReplayGuard struct {
	mu       sync.Mutex
	lastStep *mapx.Map[string, int64]
}

// NewTOTPReplayGuard creates a TOTPReplayGuard.
func NewTOTPReplayGuard() *TOTPReplayGuard {
	return &TOTPReplayGuard{
		lastStep: mapx.NewStringMap[int64](),
	}
}

// VerifyTOTP validates an RFC 6238 TOTP code with optional time-step skew and anti-replay tracking.
func VerifyTOTP(secret []byte, code string, unixSec int64, periodSec int64, digits int, alg string, skewSteps int64, guard *TOTPReplayGuard, subject string) bool {
	if periodSec <= 0 {
		periodSec = 30
	}
	if digits <= 0 {
		digits = 6
	}
	if len(code) != digits {
		return false
	}
	curStep := unixSec / periodSec
	if skewSteps < 0 {
		skewSteps = 0
	}
	if guard != nil {
		guard.mu.Lock()
		defer guard.mu.Unlock()
	}
	lastUsed := int64(-1)
	hasLast := false
	if guard != nil && subject != "" {
		lastUsed, hasLast = guard.lastStep.Get(subject)
	}
	for delta := -skewSteps; delta <= skewSteps; delta++ {
		candStep := curStep + delta
		if candStep < 0 {
			continue
		}
		candUnix := candStep * periodSec
		expected, err := ComputeTOTP(secret, candUnix, periodSec, digits, alg)
		if err != nil {
			continue
		}
		if cryptox.ConstantTimeEqual([]byte(expected), []byte(code)) {
			if guard != nil && subject != "" {
				if hasLast && candStep <= lastUsed {
					return false
				}
				guard.lastStep.Put(subject, candStep)
			}
			return true
		}
	}
	return false
}

// VerifyPKCE validates OAuth2 PKCE S256 (BASE64URL_NOPAD(SHA256(verifier)) == challenge).
func VerifyPKCE(codeVerifier, codeChallenge, method string) bool {
	if codeVerifier == "" || codeChallenge == "" {
		return false
	}
	if method != "S256" {
		return false
	}
	sum := cryptox.SHA256Sum([]byte(codeVerifier))
	computed := binx.Base64Encode(sum[:], true, true)
	return cryptox.ConstantTimeEqual([]byte(computed), []byte(codeChallenge))
}

// NormalizeRequestPath decodes percent-escapes, rejects smuggling/NULs, and resolves dot segments via pathurl
// BEFORE RBAC/ABAC matching so traversal payloads like /public/../admin/users or /%2e%2e/admin/users resolve cleanly.
func NormalizeRequestPath(rawTarget string) (string, error) {
	p := rawTarget
	if idx := strings.IndexByte(p, '#'); idx >= 0 {
		p = p[:idx]
	}
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if strings.ContainsRune(p, '\x00') {
		return "", errors.New("400: null byte in path")
	}
	// Decode up to 2 passes if nested percent encoding is attempted, rejecting malformed escapes.
	decoded, err := pathurl.PercentDecode(p, false)
	if err != nil {
		return "", errors.New("400: malformed percent escape")
	}
	if strings.Contains(decoded, "%") {
		decoded2, err2 := pathurl.PercentDecode(decoded, false)
		if err2 != nil {
			return "", errors.New("400: malformed nested percent escape")
		}
		decoded = decoded2
	}
	if strings.ContainsRune(decoded, '\x00') || strings.ContainsRune(decoded, '\\') {
		return "", errors.New("400: illegal character in path")
	}
	cleaned := pathurl.RemoveDotSegments(decoded)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	// Collapse multiple slashes.
	var sb strings.Builder
	prevSlash := false
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if c == '/' {
			if !prevSlash {
				sb.WriteByte('/')
				prevSlash = true
			}
		} else {
			sb.WriteByte(c)
			prevSlash = false
		}
	}
	res := sb.String()
	if res == "" {
		res = "/"
	}
	// Trailing slash normalization (keep root "/").
	if len(res) > 1 && strings.HasSuffix(res, "/") {
		res = strings.TrimRight(res, "/")
		if res == "" {
			res = "/"
		}
	}
	return res, nil
}

// MatchPrefixPath matches normPath against a route prefix cleanly on segment boundaries.
func MatchPrefixPath(normPath, prefix string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	if len(prefix) > 1 && strings.HasSuffix(prefix, "/") {
		prefix = strings.TrimRight(prefix, "/")
	}
	if normPath == prefix {
		return true
	}
	return strings.HasPrefix(normPath, prefix+"/")
}

func randomHexToken(nBytes int) string {
	b := make([]byte, nBytes)
	_ = (logx.SystemEntropy{}).ReadBytes(b)
	return binx.HexEncodeLower(b)
}

func mustJSONCompact(v *jsonx.Value) []byte {
	b, _ := jsonx.EncodeCompact(v)
	return b
}

var _ = bytes.Equal
