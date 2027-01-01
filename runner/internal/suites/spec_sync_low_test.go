package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func syncCase(t *testing.T, cases []TestCase, name string) TestCase {
	t.Helper()
	for _, tc := range cases {
		if tc.Name == name {
			return tc
		}
	}
	t.Fatalf("missing case %s", name)
	return TestCase{}
}

func TestExactUTF8MetricWireLine(t *testing.T) {
	o := utf8MetricsOracle(2, 2, 0, 0, 0)
	for _, tc := range []struct {
		s  string
		ok bool
	}{
		{"bytes=2 chars=2 lines=0 invalid=0\n", true},
		{"chars=2 bytes=2 lines=0 invalid=0\n", false},
		{"bytes=2 chars=2 lines=0 invalid=0", false},
		{"bytes=2 chars=2 lines=0 invalid=0 trailing\n", false},
	} {
		if got := o.Verify(oracle.Actual{Stderr: []byte(tc.s)}).Passed; got != tc.ok {
			t.Errorf("%q: %v", tc.s, got)
		}
	}
}

func TestHighCardinalityFixtureMatchesPublishedCounts(t *testing.T) {
	tc := syncCase(t, buildCases05FreqCount(), "stress_100k_keys")
	var b bytes.Buffer
	if err := tc.StdinGen(&b); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	lines := 0
	for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
		seen[line] = true
		lines++
	}
	prefixes := 0
	for k := range seen {
		if strings.HasPrefix(k, "user_") {
			prefixes++
		}
	}
	if lines != 400000 || len(seen) != 100000 || prefixes != 50000 {
		t.Fatalf("lines=%d distinct=%d prefixes=%d", lines, len(seen), prefixes)
	}
}

func TestFullPatchResultNotJustBoundaryKeys(t *testing.T) {
	o := syncCase(t, buildCases14JSONPatch(), "stress_scaling_ops").Stress.Scaling.SmallOracle
	obj := map[string]int{"base": 0}
	for i := 0; i < 500; i++ {
		obj[fmt.Sprintf("k%05d", i)] = min(i+1, 499)
	}
	check := func(want bool) {
		t.Helper()
		b, e := json.Marshal(obj)
		if e != nil {
			t.Fatal(e)
		}
		r := o.Verify(oracle.Actual{Stdout: b})
		if r.Passed != want {
			t.Fatalf("passed=%t: %s", r.Passed, r.Message)
		}
	}
	check(true)
	obj["k00257"] = -1
	check(false)
}

func TestFixtureMerkleRootUsesCanonicalTreeAndActualBytes(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(dir, "a")
	if err := os.WriteFile(a, []byte("abc"), 0644); err != nil {
		t.Fatal(err)
	}
	// Independently fixed vector: tree(F:a = blob(3, SHA256("abc")), D:sub = empty tree).
	const known = "d844f1d8e2c0d977b1d1bf606af95552e7342b65ae813589af67e21d11dd52c6"
	root, err := fixtureTreeRoot(dir)
	if err != nil || root != known {
		t.Fatalf("root %s, err=%v", root, err)
	}
	if err := os.WriteFile(a, []byte("abd"), 0644); err != nil {
		t.Fatal(err)
	}
	root, err = fixtureTreeRoot(dir)
	if err != nil || root == known {
		t.Fatalf("content change not reflected: %s %v", root, err)
	}
}

func TestRPCOracleSemanticLayoutIDsPayloadsAndOrder(t *testing.T) {
	wants := []rpcWant{rpcOK(rpcN(257), rpcGetVal("café🚀")), rpcErr("err", -32601)}
	good := []byte("{ \"id\":257, \"result\":{\"value\":\"caf\\u00e9\\ud83d\\ude80\",\"found\":true}, \"jsonrpc\":\"2.0\" }")
	errFrame := []byte(`{"id":"err","jsonrpc":"2.0","error":{"code":-32601,"message":"no method"}}`)
	if e := verifyRPCReplies([][]byte{errFrame, good}, wants); e != nil {
		t.Fatalf("valid alternative JSON representation: %v", e)
	}
	for _, bad := range [][]byte{bytes.Replace(good, []byte("257"), []byte("1"), 1), bytes.Replace(good, []byte("true"), []byte("false"), 1), errFrame} {
		if e := verifyRPCReplies([][]byte{errFrame, bad}, wants); e == nil {
			t.Fatalf("accepted wrong ID / value / duplicate reply: %s", bad)
		}
	}
	if e := verifyRPCReplies([][]byte{good, []byte(`{"id":"err","jsonrpc":"2.0","error":{"code":-32600,"message":"bad"}}`)}, wants); e == nil {
		t.Fatal("accepted wrong error code")
	}
}

func TestInvalidReportsFailWithoutUncheckedAssertions(t *testing.T) {
	if validCompaction([]byte(`{"after_bytes":0}`), 300, .45) {
		t.Fatal("missing compaction measurements accepted")
	}
	if validBuildPlan([]byte(`{"ok":true}`), nil, nil) {
		t.Fatal("missing build plan lists accepted")
	}
	if e := verifyBenchSuiteReports([]byte(`{"total":1}`), []byte(`<testsuite tests="1"/>`), map[string]string{"a": "passed"}); e == nil {
		t.Fatal("unrelated summary accepted")
	}
}
