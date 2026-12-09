package pathurl

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// URL represents the RFC 3986 decomposed components of a URI or relative reference.
type URL struct {
	Scheme       string
	HasAuthority bool
	Userinfo     string
	Host         string
	Port         string
	Path         string
	HasQuery     bool
	Query        string
	HasFragment  bool
	Fragment     string
}

// QueryParam is a single decoded key-value pair from application/x-www-form-urlencoded.
type QueryParam struct {
	Key   string
	Value string
}

func containsByte(s string, target byte) bool {
	return coreio.IndexByteString(s, target) >= 0
}

func joinSlash(segs []string, leadingSlash bool) string {
	if len(segs) == 0 {
		if leadingSlash {
			return "/"
		}
		return "."
	}
	total := len(segs) - 1
	if leadingSlash {
		total++
	}
	for i := 0; i < len(segs); i++ {
		total += len(segs[i])
	}
	buf := make([]byte, 0, total)
	if leadingSlash {
		buf = append(buf, '/')
	}
	for i := 0; i < len(segs); i++ {
		if i > 0 {
			buf = append(buf, '/')
		}
		buf = append(buf, segs[i]...)
	}
	return string(buf)
}

func splitNonEmptySlash(p string) []string {
	var segs []string
	i := 0
	n := len(p)
	for i < n {
		for i < n && p[i] == '/' {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && p[i] != '/' {
			i++
		}
		segs = append(segs, p[start:i])
	}
	return segs
}

// NormPosix lexically normalizes a POSIX path in O(n) time without touching the OS filesystem.
func NormPosix(p string) (string, error) {
	if containsByte(p, 0x00) {
		return "", errors.New("path contains NUL byte")
	}
	isAbs := len(p) > 0 && p[0] == '/'
	var stack []string

	i := 0
	n := len(p)
	for i < n {
		for i < n && p[i] == '/' {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && p[i] != '/' {
			i++
		}
		seg := p[start:i]
		if seg == "." {
			continue
		}
		if seg == ".." {
			if len(stack) > 0 && stack[len(stack)-1] != ".." {
				stack = stack[:len(stack)-1]
			} else if !isAbs {
				stack = append(stack, "..")
			}
			continue
		}
		stack = append(stack, seg)
	}

	return joinSlash(stack, isAbs), nil
}

// RelPosix computes the shortest lexical relative POSIX path from base to target.
func RelPosix(base, target string) (string, error) {
	nb, err := NormPosix(base)
	if err != nil {
		return "", err
	}
	nt, err := NormPosix(target)
	if err != nil {
		return "", err
	}
	bAbs := nb[0] == '/'
	tAbs := nt[0] == '/'
	if bAbs != tAbs {
		return "", errors.New("cannot compute relative path between absolute and relative paths")
	}
	if nb == nt {
		return ".", nil
	}

	var bSegs, tSegs []string
	if nb != "/" && nb != "." {
		bSegs = splitNonEmptySlash(nb)
	}
	if nt != "/" && nt != "." {
		tSegs = splitNonEmptySlash(nt)
	}

	common := 0
	for common < len(bSegs) && common < len(tSegs) && bSegs[common] == tSegs[common] {
		common++
	}
	if common < len(bSegs) && bSegs[common] == ".." {
		return "", errors.New("cannot compute relative path escaping unknown parent")
	}

	ups := len(bSegs) - common
	out := make([]string, 0, ups+(len(tSegs)-common))
	for i := 0; i < ups; i++ {
		out = append(out, "..")
	}
	out = append(out, tSegs[common:]...)
	if len(out) == 0 {
		return ".", nil
	}
	return joinSlash(out, false), nil
}

// JailResolve safely resolves rel strictly inside absolute POSIX directory root,
// rejecting any traversal that ever climbs above root (including prefix-trap escapes).
func JailResolve(root, rel string) (string, error) {
	if len(root) == 0 || root[0] != '/' || containsByte(root, 0x00) {
		return "", errors.New("jail root must be an absolute POSIX path without NUL")
	}
	if containsByte(rel, 0x00) || containsByte(rel, '\\') || (len(rel) > 0 && rel[0] == '/') {
		return "", errors.New("relative path escapes jail")
	}
	normRoot, err := NormPosix(root)
	if err != nil {
		return "", err
	}
	baseSegs := splitNonEmptySlash(normRoot)

	var relStack []string
	i := 0
	n := len(rel)
	for i < n {
		for i < n && rel[i] == '/' {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && rel[i] != '/' {
			i++
		}
		seg := rel[start:i]
		if seg == "." {
			continue
		}
		if seg == ".." {
			if len(relStack) == 0 {
				return "", errors.New("path traversal above jail root")
			}
			relStack = relStack[:len(relStack)-1]
			continue
		}
		relStack = append(relStack, seg)
	}

	all := make([]string, 0, len(baseSegs)+len(relStack))
	all = append(all, baseSegs...)
	all = append(all, relStack...)
	return joinSlash(all, true), nil
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func isValidScheme(s string) bool {
	if len(s) == 0 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '+' || c == '-' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

// ParseURL strictly parses a URI or relative reference according to RFC 3986 §3.
func ParseURL(raw string) (URL, error) {
	// Validate raw characters and percent-escapes across the full input.
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b <= 0x20 || b == 0x7F {
			return URL{}, errors.New("URL contains disallowed control character or space")
		}
		if b == '%' {
			if i+2 >= len(raw) {
				return URL{}, errors.New("truncated percent-encoding in URL")
			}
			if _, ok := hexVal(raw[i+1]); !ok {
				return URL{}, errors.New("invalid percent-encoding hex digit")
			}
			if _, ok := hexVal(raw[i+2]); !ok {
				return URL{}, errors.New("invalid percent-encoding hex digit")
			}
			i += 2
		}
	}

	var u URL
	rest := raw

	// 1. Fragment
	if hash := coreio.IndexByteString(rest, '#'); hash >= 0 {
		u.HasFragment = true
		u.Fragment = rest[hash+1:]
		rest = rest[:hash]
	}

	// 2. Query
	if qm := coreio.IndexByteString(rest, '?'); qm >= 0 {
		u.HasQuery = true
		u.Query = rest[qm+1:]
		rest = rest[:qm]
	}

	// 3. Scheme (any ':' appearing before the first '/' MUST terminate a valid scheme per RFC 3986 §3.1/§4.2)
	colon := coreio.IndexByteString(rest, ':')
	slash := coreio.IndexByteString(rest, '/')
	if colon >= 0 && (slash < 0 || colon < slash) {
		cand := rest[:colon]
		if !isValidScheme(cand) {
			return URL{}, errors.New("invalid URL scheme: " + cand)
		}
		u.Scheme = coreio.ToLowerASCII(cand)
		rest = rest[colon+1:]
	}

	// 4. Authority
	if len(rest) >= 2 && rest[0] == '/' && rest[1] == '/' {
		u.HasAuthority = true
		rest = rest[2:]
		authEnd := coreio.IndexByteString(rest, '/')
		var auth string
		if authEnd >= 0 {
			auth = rest[:authEnd]
			u.Path = rest[authEnd:]
		} else {
			auth = rest
			u.Path = ""
		}

		hostport := auth
		if at := coreio.IndexByteString(auth, '@'); at >= 0 {
			u.Userinfo = auth[:at]
			hostport = auth[at+1:]
			if coreio.IndexByteString(hostport, '@') >= 0 {
				return URL{}, errors.New("unexpected '@' in host")
			}
		}

		if len(hostport) > 0 && hostport[0] == '[' {
			closeIdx := coreio.IndexByteString(hostport, ']')
			if closeIdx < 0 {
				return URL{}, errors.New("unclosed IPv6 literal in host")
			}
			inner := hostport[1:closeIdx]
			if len(inner) == 0 || coreio.IndexByteString(inner, '[') >= 0 {
				return URL{}, errors.New("malformed IPv6 literal in host")
			}
			u.Host = coreio.ToLowerASCII(hostport[:closeIdx+1])
			after := hostport[closeIdx+1:]
			if len(after) > 0 {
				if after[0] != ':' {
					return URL{}, errors.New("unexpected character after IPv6 literal")
				}
				portStr := after[1:]
				if err := validatePort(portStr); err != nil {
					return URL{}, err
				}
				u.Port = portStr
			}
		} else {
			if coreio.IndexByteString(hostport, '[') >= 0 || coreio.IndexByteString(hostport, ']') >= 0 {
				return URL{}, errors.New("unexpected bracket in host")
			}
			if c := coreio.IndexByteString(hostport, ':'); c >= 0 {
				u.Host = coreio.ToLowerASCII(hostport[:c])
				portStr := hostport[c+1:]
				if err := validatePort(portStr); err != nil {
					return URL{}, err
				}
				u.Port = portStr
			} else {
				u.Host = coreio.ToLowerASCII(hostport)
			}
		}
	} else {
		u.Path = rest
	}

	return u, nil
}

func validatePort(portStr string) error {
	if len(portStr) == 0 {
		return nil
	}
	v, ok := coreio.ParseUint64(portStr)
	if !ok || v > 65535 {
		return errors.New("invalid port: " + portStr)
	}
	return nil
}

// ResolveURL resolves ref against base strictly according to RFC 3986 §5.2.
func ResolveURL(base, ref URL) (URL, error) {
	if base.Scheme == "" {
		return URL{}, errors.New("base URL must have a non-empty scheme")
	}

	var t URL
	if ref.Scheme != "" {
		t.Scheme = ref.Scheme
		t.HasAuthority = ref.HasAuthority
		t.Userinfo = ref.Userinfo
		t.Host = ref.Host
		t.Port = ref.Port
		t.Path = RemoveDotSegments(ref.Path)
		t.HasQuery = ref.HasQuery
		t.Query = ref.Query
	} else {
		if ref.HasAuthority {
			t.HasAuthority = true
			t.Userinfo = ref.Userinfo
			t.Host = ref.Host
			t.Port = ref.Port
			t.Path = RemoveDotSegments(ref.Path)
			t.HasQuery = ref.HasQuery
			t.Query = ref.Query
		} else {
			if ref.Path == "" {
				t.Path = base.Path
				if ref.HasQuery {
					t.HasQuery = true
					t.Query = ref.Query
				} else {
					t.HasQuery = base.HasQuery
					t.Query = base.Query
				}
			} else {
				if ref.Path[0] == '/' {
					t.Path = RemoveDotSegments(ref.Path)
				} else {
					t.Path = RemoveDotSegments(mergePaths(base, ref.Path))
				}
				t.HasQuery = ref.HasQuery
				t.Query = ref.Query
			}
			t.HasAuthority = base.HasAuthority
			t.Userinfo = base.Userinfo
			t.Host = base.Host
			t.Port = base.Port
		}
		t.Scheme = base.Scheme
	}
	t.HasFragment = ref.HasFragment
	t.Fragment = ref.Fragment
	return t, nil
}

func mergePaths(base URL, refPath string) string {
	if base.HasAuthority && base.Path == "" {
		return "/" + refPath
	}
	lastSlash := -1
	for i := len(base.Path) - 1; i >= 0; i-- {
		if base.Path[i] == '/' {
			lastSlash = i
			break
		}
	}
	if lastSlash < 0 {
		return refPath
	}
	return base.Path[:lastSlash+1] + refPath
}

// RemoveDotSegments implements RFC 3986 §5.2.4 in guaranteed O(n) time and O(n) memory.
func RemoveDotSegments(input string) string {
	n := len(input)
	pos := 0
	virtualSlash := false
	var out []string

	for pos < n || virtualSlash {
		rem := n - pos
		if virtualSlash {
			rem++
		}

		// Rule A: leading "../" or "./" (only possible when !virtualSlash)
		if !virtualSlash {
			if rem >= 3 && input[pos] == '.' && input[pos+1] == '.' && input[pos+2] == '/' {
				pos += 3
				continue
			}
			if rem >= 2 && input[pos] == '.' && input[pos+1] == '/' {
				pos += 2
				continue
			}
		}

		// Helper accessors for logical in_buf[0..]
		at0 := byte('/')
		if !virtualSlash {
			at0 = input[pos]
		}

		if at0 == '/' {
			// Rule B: "/./" or "/."
			if rem == 2 {
				at1 := input[pos]
				if !virtualSlash {
					at1 = input[pos+1]
				}
				if at1 == '.' {
					pos = n
					virtualSlash = true
					continue
				}
			} else if rem >= 3 {
				var at1, at2 byte
				if virtualSlash {
					at1 = input[pos]
					at2 = input[pos+1]
				} else {
					at1 = input[pos+1]
					at2 = input[pos+2]
				}
				if at1 == '.' && at2 == '/' {
					pos += 2
					continue
				}
				// Rule C: "/../" or "/.."
				if rem == 3 && at1 == '.' && at2 == '.' {
					if len(out) > 0 {
						out = out[:len(out)-1]
					}
					pos = n
					virtualSlash = true
					continue
				}
				if rem >= 4 && at1 == '.' && at2 == '.' {
					var at3 byte
					if virtualSlash {
						at3 = input[pos+2]
					} else {
						at3 = input[pos+3]
					}
					if at3 == '/' {
						if len(out) > 0 {
							out = out[:len(out)-1]
						}
						pos += 3
						continue
					}
				}
			}
		}

		// Rule D: input is "." or ".."
		if !virtualSlash {
			if (rem == 1 && input[pos] == '.') || (rem == 2 && input[pos] == '.' && input[pos+1] == '.') {
				pos = n
				continue
			}
		}

		// Rule E: move first path segment (including leading '/' if any) to out.
		if virtualSlash {
			virtualSlash = false
			end := pos
			for end < n && input[end] != '/' {
				end++
			}
			if end == pos {
				out = append(out, "/")
			} else {
				out = append(out, "/"+input[pos:end])
			}
			pos = end
		} else {
			start := pos
			if input[pos] == '/' {
				pos++
			}
			for pos < n && input[pos] != '/' {
				pos++
			}
			out = append(out, input[start:pos])
		}
	}

	total := 0
	for i := 0; i < len(out); i++ {
		total += len(out[i])
	}
	res := make([]byte, 0, total)
	for i := 0; i < len(out); i++ {
		res = append(res, out[i]...)
	}
	return string(res)
}

// FormatURL recomposes a URL according to RFC 3986 §5.3.
func FormatURL(u URL) string {
	est := len(u.Scheme) + len(u.Userinfo) + len(u.Host) + len(u.Port) + len(u.Path) + len(u.Query) + len(u.Fragment) + 8
	buf := make([]byte, 0, est)
	if u.Scheme != "" {
		buf = append(buf, u.Scheme...)
		buf = append(buf, ':')
	}
	if u.HasAuthority {
		buf = append(buf, '/', '/')
		if u.Userinfo != "" {
			buf = append(buf, u.Userinfo...)
			buf = append(buf, '@')
		}
		buf = append(buf, u.Host...)
		if u.Port != "" {
			buf = append(buf, ':')
			buf = append(buf, u.Port...)
		}
	}
	buf = append(buf, u.Path...)
	if u.HasQuery {
		buf = append(buf, '?')
		buf = append(buf, u.Query...)
	}
	if u.HasFragment {
		buf = append(buf, '#')
		buf = append(buf, u.Fragment...)
	}
	return string(buf)
}

// PercentDecode decodes %XX hex escapes (and '+' -> ' ' when plusAsSpace is true).
func PercentDecode(s string, plusAsSpace bool) (string, error) {
	buf := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '+' && plusAsSpace {
			buf = append(buf, ' ')
			continue
		}
		if c == '%' {
			if i+2 >= len(s) {
				return "", errors.New("truncated percent-encoding")
			}
			hi, ok1 := hexVal(s[i+1])
			lo, ok2 := hexVal(s[i+2])
			if !ok1 || !ok2 {
				return "", errors.New("invalid percent-encoding hex digits")
			}
			buf = append(buf, (hi<<4)|lo)
			i += 2
			continue
		}
		buf = append(buf, c)
	}
	_ = utf8x.Validate(buf)
	return string(buf), nil
}

// ParseQuery parses an application/x-www-form-urlencoded query string in exact input order.
func ParseQuery(q string) ([]QueryParam, error) {
	if len(q) > 0 && q[0] == '?' {
		q = q[1:]
	}
	if len(q) == 0 {
		return nil, nil
	}
	var params []QueryParam
	pos := 0
	for pos <= len(q) {
		rel := coreio.IndexByteString(q[pos:], '&')
		var pair string
		var done bool
		if rel < 0 {
			pair = q[pos:]
			done = true
		} else {
			pair = q[pos : pos+rel]
			pos += rel + 1
		}
		if len(pair) > 0 {
			eq := coreio.IndexByteString(pair, '=')
			var rawKey, rawVal string
			if eq < 0 {
				rawKey = pair
				rawVal = ""
			} else {
				rawKey = pair[:eq]
				rawVal = pair[eq+1:]
			}
			k, err := PercentDecode(rawKey, true)
			if err != nil {
				return nil, err
			}
			v, err := PercentDecode(rawVal, true)
			if err != nil {
				return nil, err
			}
			params = append(params, QueryParam{Key: k, Value: v})
		}
		if done {
			break
		}
	}
	return params, nil
}
