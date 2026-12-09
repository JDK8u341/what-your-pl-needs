package pathurl

import (
	"strings"
	"testing"
)

func TestNormRelJail(t *testing.T) {
	normCases := [][2]string{
		{"/a/b/../c//./", "/a/c"},
		{"/../../a", "/a"},
		{"a/b/../../..", ".."},
		{"", "."},
		{".", "."},
		{"/", "/"},
		{"/.", "/"},
		{"../a/../b", "../b"},
	}
	for _, tc := range normCases {
		got, err := NormPosix(tc[0])
		if err != nil || got != tc[1] {
			t.Fatalf("NormPosix(%q) = (%q, %v), want (%q, nil)", tc[0], got, err, tc[1])
		}
	}
	if _, err := NormPosix("a\x00b"); err == nil {
		t.Fatalf("expected NUL rejection")
	}

	relCases := [][3]string{
		{"/a/b/c", "/a/d/e", "../../d/e"},
		{"/a/b", "/a/b", "."},
		{"a/b", "a/b/c/d", "c/d"},
		{"/", "/a/b", "a/b"},
		{"/a/b", "/", "../.."},
		{".", "x/y", "x/y"},
		{"x/y", ".", "../.."},
	}
	for _, tc := range relCases {
		got, err := RelPosix(tc[0], tc[1])
		if err != nil || got != tc[2] {
			t.Fatalf("RelPosix(%q, %q) = (%q, %v), want (%q, nil)", tc[0], tc[1], got, err, tc[2])
		}
	}
	if _, err := RelPosix("/a", "b"); err == nil {
		t.Fatalf("expected mixed abs/rel rejection")
	}

	if got, err := JailResolve("/srv/www", "sub/../ok.txt"); err != nil || got != "/srv/www/ok.txt" {
		t.Fatalf("JailResolve ok case = (%q, %v)", got, err)
	}
	badJails := [][2]string{
		{"/srv/www", "../etc/passwd"},
		{"/srv/www", "../www2/x"},
		{"/srv/www", "sub/../../www/x"},
		{"/srv/www", "/abs"},
		{"/srv/www", `a\..\b`},
		{"relative/root", "a"},
	}
	for _, tc := range badJails {
		if got, err := JailResolve(tc[0], tc[1]); err == nil {
			t.Fatalf("JailResolve(%q, %q) unexpectedly succeeded with %q", tc[0], tc[1], got)
		}
	}
}

func TestRFC3986All42ResolutionVectors(t *testing.T) {
	base, err := ParseURL("http://a/b/c/d;p?q")
	if err != nil {
		t.Fatal(err)
	}
	vectors := [][2]string{
		// §5.4.1 Normal Examples (23)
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
		// §5.4.2 Abnormal Examples (19)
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

	for _, tc := range vectors {
		ref, rerr := ParseURL(tc[0])
		if rerr != nil {
			t.Fatalf("ParseURL(%q) error: %v", tc[0], rerr)
		}
		gotU, err := ResolveURL(base, ref)
		if err != nil {
			t.Fatalf("ResolveURL(%q) error: %v", tc[0], err)
		}
		got := FormatURL(gotU)
		if got != tc[1] {
			t.Fatalf("ResolveURL(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestParseURLAndQueryAndDeepStress(t *testing.T) {
	u, err := ParseURL("HTTPS://User:Pass@[2001:DB8::1]:8443/Path/Sub?a=1#Frag")
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Userinfo != "User:Pass" || u.Host != "[2001:db8::1]" ||
		u.Port != "8443" || u.Path != "/Path/Sub" || u.Query != "a=1" || u.Fragment != "Frag" {
		t.Fatalf("unexpected ParseURL result: %+v", u)
	}

	badURLs := []string{
		"http://example.com:70000/",
		"http://[::1/a",
		"1http://a",
		"http://a b/c",
		"http://a/%ZZ",
		"http://a/%2",
	}
	for _, raw := range badURLs {
		if _, err := ParseURL(raw); err == nil {
			t.Fatalf("expected ParseURL(%q) to fail", raw)
		}
	}

	params, err := ParseQuery("?a=hello+world&&b=%E6%B1%89%E5%AD%97&flag&a=2")
	if err != nil {
		t.Fatal(err)
	}
	wantP := []QueryParam{
		{Key: "a", Value: "hello world"},
		{Key: "b", Value: "汉字"},
		{Key: "flag", Value: ""},
		{Key: "a", Value: "2"},
	}
	if len(params) != len(wantP) {
		t.Fatalf("ParseQuery len = %d, want %d", len(params), len(wantP))
	}
	for i := range wantP {
		if params[i] != wantP[i] {
			t.Fatalf("param[%d] = %+v, want %+v", i, params[i], wantP[i])
		}
	}

	// Gate 2 O(n) check: 20,000 alternating dir/../ segments.
	deep := "/" + strings.Repeat("dir/../", 20000) + "leaf"
	if got, err := NormPosix(deep); err != nil || got != "/leaf" {
		t.Fatalf("deep NormPosix = (%q, %v)", got, err)
	}
	if got := RemoveDotSegments(deep); got != "/leaf" {
		t.Fatalf("deep RemoveDotSegments = %q, want /leaf", got)
	}
}
