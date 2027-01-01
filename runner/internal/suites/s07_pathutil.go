package suites

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite07PathUtil() ChallengeSuite {
	return ChallengeSuite{
		ID:              7,
		Slug:            "pathutil",
		Title:           "Semantic Path Normalizer & RFC 3986 URL Parser",
		Stage:           1,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-02", "DP-04"},
		Reuses:          []int{1, 2, 5},
		Cases:           buildCases07PathUtil,
	}
}

func buildCases07PathUtil() []TestCase {
	const rfcBase = "http://a/b/c/d;p?q"

	// All 23 official RFC 3986 Section 5.4.1 Normal Examples.
	rfc541 := []struct {
		ref  string
		want string
	}{
		{"g:h", "g:h"},
		{"g", "http://a/b/c/g"},
		{"./g", "http://a/b/c/g"},
		{"g/", "http://a/b/c/g/"},
		{"/g", "http://a/g"},
		{"//g", "http://g"},
		{"?y", "http://a/b/c/d;p?y"},
		{"g?y", "http://a/b/c/g?y"},
		{"#s", "http://a/b/c/d;p?q#s"},
		{"g#s", "http://a/b/c/g#s"},
		{"g?y#s", "http://a/b/c/g?y#s"},
		{";x", "http://a/b/c/;x"},
		{"g;x", "http://a/b/c/g;x"},
		{"g;x?y#s", "http://a/b/c/g;x?y#s"},
		{"", "http://a/b/c/d;p?q"},
		{".", "http://a/b/c/"},
		{"./", "http://a/b/c/"},
		{"..", "http://a/b/"},
		{"../", "http://a/b/"},
		{"../g", "http://a/b/g"},
		{"../..", "http://a/"},
		{"../../", "http://a/"},
		{"../../g", "http://a/g"},
	}

	// All 19 official RFC 3986 Section 5.4.2 Abnormal Examples (strict parser).
	rfc542 := []struct {
		ref  string
		want string
	}{
		{"../../../g", "http://a/g"},
		{"../../../../g", "http://a/g"},
		{"/./g", "http://a/g"},
		{"/../g", "http://a/g"},
		{"g.", "http://a/b/c/g."},
		{".g", "http://a/b/c/.g"},
		{"g..", "http://a/b/c/g.."},
		{"..g", "http://a/b/c/..g"},
		{"./../g", "http://a/b/g"},
		{"./g/.", "http://a/b/c/g/"},
		{"g/./h", "http://a/b/c/g/h"},
		{"g/../h", "http://a/b/c/h"},
		{"g;x=1/./y", "http://a/b/c/g;x=1/y"},
		{"g;x=1/../y", "http://a/b/c/y"},
		{"g?y/./x", "http://a/b/c/g?y/./x"},
		{"g?y/../x", "http://a/b/c/g?y/../x"},
		{"g#s/./x", "http://a/b/c/g#s/./x"},
		{"g#s/../x", "http://a/b/c/g#s/../x"},
		{"http:g", "http:g"},
	}

	cases := []TestCase{
		// Smoke: norm & rel
		{
			Name:        "norm_abs_collapse",
			Category:    CategorySmoke,
			Description: "norm collapses repeated slashes, '.', '..', and trailing slash",
			Argv:        []string{"norm", "/a/b/../c//./"},
			Oracle:      oracle.ExactBytes{Expected: []byte("/a/c\n"), WantExit: 0},
		},
		{
			Name:        "norm_root_clamp",
			Category:    CategorySmoke,
			Description: "norm clamps leading '..' above '/' to '/'",
			Argv:        []string{"norm", "/../../a"},
			Oracle:      oracle.ExactBytes{Expected: []byte("/a\n"), WantExit: 0},
		},
		{
			Name:        "norm_rel_parent_and_empty",
			Category:    CategorySmoke,
			Description: "norm preserves leading '..' in relative paths",
			Argv:        []string{"norm", "a/b/../../.."},
			Oracle:      oracle.ExactBytes{Expected: []byte("..\n"), WantExit: 0},
		},
		{
			Name:        "norm_empty_to_dot",
			Category:    CategorySmoke,
			Description: "norm maps empty string to '.'",
			Argv:        []string{"norm", ""},
			Oracle:      oracle.ExactBytes{Expected: []byte(".\n"), WantExit: 0},
		},
		{
			Name:        "rel_sibling_dirs",
			Category:    CategorySmoke,
			Description: "rel computes shortest relative path across sibling subtrees",
			Argv:        []string{"rel", "/a/b/c", "/a/d/e"},
			Oracle:      oracle.ExactBytes{Expected: []byte("../../d/e\n"), WantExit: 0},
		},
		{
			Name:        "rel_equal_paths",
			Category:    CategorySmoke,
			Description: "rel returns '.' for identical normalized paths",
			Argv:        []string{"rel", "/a/b/", "/a/./b"},
			Oracle:      oracle.ExactBytes{Expected: []byte(".\n"), WantExit: 0},
		},
		{
			Name:        "rel_relative_child",
			Category:    CategorySmoke,
			Description: "rel works on two relative paths",
			Argv:        []string{"rel", "a/b", "a/b/c/d"},
			Oracle:      oracle.ExactBytes{Expected: []byte("c/d\n"), WantExit: 0},
		},
		{
			Name:        "url_parse_full",
			Category:    CategorySmoke,
			Description: "url-parse extracts all 7 components and lowercases scheme & IPv6 host",
			Argv:        []string{"url-parse", "HTTPS://user:pass@[2001:DB8::1]:8443/a/b?k=v#frag"},
			Oracle: oracle.ExactBytes{
				Expected: []byte(
					"scheme=https\n" +
						"userinfo=user:pass\n" +
						"host=[2001:db8::1]\n" +
						"port=8443\n" +
						"path=/a/b\n" +
						"query=k=v\n" +
						"fragment=frag\n",
				),
				WantExit: 0,
			},
		},
		{
			Name:        "url_parse_relative_ref",
			Category:    CategorySmoke,
			Description: "url-parse handles relative reference with empty scheme/authority",
			Argv:        []string{"url-parse", "/docs/index.html?lang=en#top"},
			Oracle: oracle.ExactBytes{
				Expected: []byte(
					"scheme=\n" +
						"userinfo=\n" +
						"host=\n" +
						"port=\n" +
						"path=/docs/index.html\n" +
						"query=lang=en\n" +
						"fragment=top\n",
				),
				WantExit: 0,
			},
		},
	}

	// Conformance: all 23 RFC 3986 §5.4.1 normal vectors.
	for i, v := range rfc541 {
		cases = append(cases, TestCase{
			Name:        fmt.Sprintf("rfc3986_541_%02d", i+1),
			Category:    CategoryConformance,
			Description: fmt.Sprintf("RFC 3986 §5.4.1 normal vector %q -> %q", v.ref, v.want),
			Argv:        []string{"url-resolve", rfcBase, v.ref},
			Oracle:      oracle.ExactBytes{Expected: []byte(v.want + "\n"), WantExit: 0},
		})
	}

	// Conformance: all 19 RFC 3986 §5.4.2 abnormal vectors.
	for i, v := range rfc542 {
		cases = append(cases, TestCase{
			Name:        fmt.Sprintf("rfc3986_542_%02d", i+1),
			Category:    CategoryConformance,
			Description: fmt.Sprintf("RFC 3986 §5.4.2 abnormal vector %q -> %q", v.ref, v.want),
			Argv:        []string{"url-resolve", rfcBase, v.ref},
			Oracle:      oracle.ExactBytes{Expected: []byte(v.want + "\n"), WantExit: 0},
		})
	}

	// Conformance: query-parse codec.
	cases = append(cases,
		TestCase{
			Name:        "query_parse_codec",
			Category:    CategoryConformance,
			Description: "query-parse decodes '+' space, UTF-8 %XX, empty pairs, bare flags, and duplicate keys",
			Argv:        []string{"query-parse", "?a=hello+world&b=%E6%B1%89%E5%AD%97&&flag&a=2=3"},
			Oracle: oracle.ExactBytes{
				Expected: []byte("a\thello world\nb\t汉字\nflag\t\na\t2=3\n"),
				WantExit: 0,
			},
		},
		TestCase{
			Name:        "query_parse_empty",
			Category:    CategoryConformance,
			Description: "query-parse on empty query or bare '?' emits 0 bytes",
			Argv:        []string{"query-parse", "?"},
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
	)

	// Adversarial: jail escapes, mixed rel, malformed URLs, bad percent escapes, CLI errors.
	cases = append(cases,
		TestCase{
			Name:        "jail_safe_internal_dotdot",
			Category:    CategoryAdversarial,
			Description: "jail allows internal '..' that never climbs above root",
			Argv:        []string{"jail", "/srv/www", "sub/../ok.txt"},
			Oracle:      oracle.ExactBytes{Expected: []byte("/srv/www/ok.txt\n"), WantExit: 0},
		},
		TestCase{
			Name:        "jail_escape_parent",
			Category:    CategoryAdversarial,
			Description: "jail rejects ../etc/passwd",
			Argv:        []string{"jail", "/srv/www", "../etc/passwd"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "jail_escape_prefix_trap",
			Category:    CategoryAdversarial,
			Description: "jail catches classic /srv/www vs /srv/www2 prefix bypass",
			Argv:        []string{"jail", "/srv/www", "../www2/x"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "jail_escape_reenter",
			Category:    CategoryAdversarial,
			Description: "jail rejects climbing above root even when re-entering root (sub/../../www/x)",
			Argv:        []string{"jail", "/srv/www", "sub/../../www/x"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "jail_escape_absolute_rel",
			Category:    CategoryAdversarial,
			Description: "jail rejects absolute <REL> argument",
			Argv:        []string{"jail", "/srv/www", "/etc/passwd"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "jail_escape_backslash",
			Category:    CategoryAdversarial,
			Description: "jail rejects backslash traversal on all platforms",
			Argv:        []string{"jail", "/srv/www", `a\..\b`},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "rel_mixed_abs_and_rel",
			Category:    CategoryAdversarial,
			Description: "rel rejects mixing absolute and relative paths",
			Argv:        []string{"rel", "/a/b", "c/d"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "url_bad_port",
			Category:    CategoryAdversarial,
			Description: "url-parse rejects port > 65535",
			Argv:        []string{"url-parse", "http://example.com:70000/a"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "url_unclosed_ipv6",
			Category:    CategoryAdversarial,
			Description: "url-parse rejects unclosed IPv6 literal",
			Argv:        []string{"url-parse", "http://[::1/a"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "url_bad_scheme",
			Category:    CategoryAdversarial,
			Description: "url-parse rejects scheme starting with digit",
			Argv:        []string{"url-parse", "1http://example.com"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "url_raw_space",
			Category:    CategoryAdversarial,
			Description: "url-parse rejects raw ASCII space",
			Argv:        []string{"url-parse", "http://example.com/a b"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "url_bad_percent",
			Category:    CategoryAdversarial,
			Description: "url-parse rejects non-hex %ZZ escape",
			Argv:        []string{"url-parse", "http://example.com/%ZZ"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "query_bad_percent",
			Category:    CategoryAdversarial,
			Description: "query-parse rejects truncated % escape",
			Argv:        []string{"query-parse", "a=%2"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		TestCase{
			Name:        "bad_cli_subcmd",
			Category:    CategoryAdversarial,
			Description: "Unknown subcommand exits 2",
			Argv:        []string{"bogus-subcmd", "x"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
	)

	// A full 100,006-byte operand fits POSIX hosts; CreateProcessW limits
	// the entire Windows command line to 32,767 UTF-16 code units.
	pairs := 20_000
	if runtime.GOOS == "windows" {
		pairs = 4_000
	}
	deepDots := "/" + strings.Repeat("d/../", pairs) + "leaf"
	cases = append(cases,
		TestCase{
			Name:        "stress_deep_dot_segments_norm",
			Category:    CategoryStress,
			Description: "norm over deep alternating d/../ segments without O(n^2) slowdown",
			Argv:        []string{"norm", deepDots},
			Oracle:      oracle.ExactBytes{Expected: []byte("/leaf\n"), WantExit: 0},
			Timeout:     10 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		TestCase{
			Name:        "stress_deep_dot_segments_resolve",
			Category:    CategoryStress,
			Description: "url-resolve remove_dot_segments over deep alternating d/../ segments",
			Argv:        []string{"url-resolve", "http://example.com/base/dir", deepDots},
			Oracle:      oracle.ExactBytes{Expected: []byte("http://example.com/leaf\n"), WantExit: 0},
			Timeout:     10 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
	)

	return cases
}
