package refe2e_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildBin(t *testing.T, dir, name string) string {
	t.Helper()
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	outPath := filepath.Join(dir, name+exe)
	cmd := exec.Command("go", "build", "-o", outPath, "./cmd/"+name)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build ./cmd/%s failed: %v\n%s", name, err, string(out))
	}
	return outPath
}

func runBinDir(t *testing.T, dir, bin string, stdin []byte, env []string, args ...string) (stdout, stderr []byte, code int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if env != nil {
		cmd.Env = env
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %s failed unexpectedly: %v", bin, err)
		}
	}
	return outBuf.Bytes(), errBuf.Bytes(), code
}

func runBin(t *testing.T, bin string, stdin []byte, env []string, args ...string) (stdout, stderr []byte, code int) {
	return runBinDir(t, "", bin, stdin, env, args...)
}

func TestStage1CLIsEndToEnd(t *testing.T) {
	binDir := t.TempDir()
	workDir := t.TempDir()

	// #01 mininl
	t.Run("01-mininl", func(t *testing.T) {
		bin := buildBin(t, binDir, "01-mininl")
		out, errOut, code := runBin(t, bin, nil, nil)
		if code != 0 || len(out) != 0 || len(errOut) != 0 {
			t.Fatalf("empty: code=%d out=%q err=%q", code, out, errOut)
		}
		in := []byte("win\r\nunix\n\x00last")
		out, errOut, code = runBin(t, bin, in, nil)
		want := []byte("     1\twin\r\n     2\tunix\n     3\t\x00last")
		if code != 0 || !bytes.Equal(out, want) || len(errOut) != 0 {
			t.Fatalf("got code=%d out=%q want=%q", code, out, want)
		}
	})

	// #02 utf8check
	t.Run("02-utf8check", func(t *testing.T) {
		bin := buildBin(t, binDir, "02-utf8check")
		in := []byte("ok\x00é汉字🚀\n")
		out, errOut, code := runBin(t, bin, in, nil)
		if code != 0 || !bytes.Equal(out, in) || string(errOut) != "bytes=16 chars=8 lines=1 invalid=0\n" {
			t.Fatalf("valid: code=%d out=%q err=%q", code, out, errOut)
		}
		bad := []byte{0xF0, 0x90, 0x80, 'A'}
		out, errOut, code = runBin(t, bin, bad, nil)
		if code != 1 || string(out) != "\uFFFDA" || string(errOut) != "bytes=4 chars=2 lines=0 invalid=1\n" {
			t.Fatalf("invalid: code=%d out=%q err=%q", code, out, errOut)
		}
	})

	// #03 envsubst
	t.Run("03-envsubst", func(t *testing.T) {
		bin := buildBin(t, binDir, "03-envsubst")
		env := append(os.Environ(), "HOST=db.local", "EMPTY=")
		out, _, code := runBin(t, bin, []byte("h=${HOST}:${PORT:-5432} $${HOST} ${EMPTY-x} ${EMPTY:-y}"), env, "-e", "HOST=cli.local")
		if code != 0 || string(out) != "h=cli.local:5432 ${HOST}  y" {
			t.Fatalf("code=%d out=%q", code, out)
		}
		_, errOut, code := runBin(t, bin, []byte("${NO_SUCH_VAR_123}"), env, "--strict")
		if code != 1 || !strings.Contains(string(errOut), "NO_SUCH_VAR_123") {
			t.Fatalf("strict: code=%d err=%q", code, errOut)
		}
		_, _, code = runBin(t, bin, nil, env, "-e", "BADARG")
		if code != 2 {
			t.Fatalf("bad flag code=%d, want 2", code)
		}
	})

	// #04 headtail (including multi-file missing middle + 1200 sequential files FD check)
	t.Run("04-headtail", func(t *testing.T) {
		bin := buildBin(t, binDir, "04-headtail")
		aPath := filepath.Join(workDir, "a.txt")
		bPath := filepath.Join(workDir, "b.txt")
		mPath := filepath.Join(workDir, "missing.txt")
		_ = os.WriteFile(aPath, []byte("a1\na2\n"), 0o644)
		_ = os.WriteFile(bPath, []byte("b1\nb2\n"), 0o644)

		out, errOut, code := runBin(t, bin, nil, nil, "head", "-n", "1", aPath, mPath, bPath)
		want := fmt.Sprintf("==> %s <==\na1\n\n==> %s <==\nb1\n", aPath, bPath)
		if code != 1 || string(out) != want || !strings.Contains(string(errOut), "missing.txt") {
			t.Fatalf("multi-file: code=%d out=%q want=%q err=%q", code, out, want, errOut)
		}

		// 1,200 files FD leak check (DP-07) using relative sandbox filenames.
		fdDir := t.TempDir()
		args := make([]string, 0, 1203)
		args = append(args, "head", "-n", "1")
		for i := 0; i < 1200; i++ {
			relName := fmt.Sprintf("f%04d.txt", i)
			_ = os.WriteFile(filepath.Join(fdDir, relName), []byte("ok\n"), 0o644)
			args = append(args, relName)
		}
		out, errOut, code = runBinDir(t, fdDir, bin, nil, nil, args...)
		if code != 0 || len(errOut) != 0 || strings.Count(string(out), "==> ") != 1200 {
			t.Fatalf("1200 files: code=%d headers=%d err=%q", code, strings.Count(string(out), "==> "), errOut)
		}
	})

	// #05 freqcount
	t.Run("05-freqcount", func(t *testing.T) {
		bin := buildBin(t, binDir, "05-freqcount")
		in := "1,Error,a\n2,warn,b\n3,ERROR,c\n4,info,d\n5,WARN,e\n6,debug,f\n"
		out, _, code := runBin(t, bin, []byte(in), nil, "-d", ",", "-f", "2", "-i", "--top", "3")
		want := "2\terror\n2\twarn\n1\tdebug\n"
		if code != 0 || string(out) != want {
			t.Fatalf("code=%d out=%q want=%q", code, out, want)
		}
		_, _, code = runBin(t, bin, nil, nil, "-d", "")
		if code != 2 {
			t.Fatalf("empty delim code=%d, want 2", code)
		}
	})

	// #06 multisort
	t.Run("06-multisort", func(t *testing.T) {
		bin := buildBin(t, binDir, "06-multisort")
		in := "b,10,first\na,2,only\nb,10,second\nc,10,third\n"
		out, _, code := runBin(t, bin, []byte(in), nil, "-t", ",", "-k", "2n", "-k", "1r")
		want := "a,2,only\nc,10,third\nb,10,first\nb,10,second\n"
		if code != 0 || string(out) != want {
			t.Fatalf("code=%d out=%q want=%q", code, out, want)
		}
		out, _, code = runBin(t, bin, []byte(in), nil, "-t", ",", "-k", "2n", "-k", "1r", "-u")
		wantU := "a,2,only\nc,10,third\nb,10,first\n"
		if code != 0 || string(out) != wantU {
			t.Fatalf("uniq: code=%d out=%q want=%q", code, out, wantU)
		}
		_, errOut, code := runBin(t, bin, []byte("a\na\n"), nil, "-c", "-u")
		if code != 1 || !strings.Contains(string(errOut), "2") {
			t.Fatalf("-c -u dup: code=%d err=%q", code, errOut)
		}
	})

	// #07 pathutil
	t.Run("07-pathutil", func(t *testing.T) {
		bin := buildBin(t, binDir, "07-pathutil")
		out, _, code := runBin(t, bin, nil, nil, "url-resolve", "http://a/b/c/d;p?q", "g;x=1/../y")
		if code != 0 || string(out) != "http://a/b/c/y\n" {
			t.Fatalf("url-resolve: code=%d out=%q", code, out)
		}
		_, _, code = runBin(t, bin, nil, nil, "jail", "/srv/www", "../www2/x")
		if code != 1 {
			t.Fatalf("jail prefix trap: code=%d, want 1", code)
		}
	})

	// #08 csvkit
	t.Run("08-csvkit", func(t *testing.T) {
		bin := buildBin(t, binDir, "08-csvkit")
		in := "a,b,c\n1,\"x\ny\",3\n4,5,6\n"
		out, _, code := runBin(t, bin, []byte(in), nil, "validate", "--strict-cols")
		if code != 0 || string(out) != "rows=3 cols=3\n" {
			t.Fatalf("validate: code=%d out=%q", code, out)
		}
		out, _, code = runBin(t, bin, []byte(in), nil, "select", "--cols", "c,a")
		if code != 0 || string(out) != "c,a\n3,1\n6,4\n" {
			t.Fatalf("select: code=%d out=%q", code, out)
		}
	})

	// #09 statcalc
	t.Run("09-statcalc", func(t *testing.T) {
		bin := buildBin(t, binDir, "09-statcalc")
		out, _, code := runBin(t, bin, []byte("0.30\n"), nil, "ledger", "--scale", "2", "--rate-bps", "500")
		want := "count=1\ntotal=0.30\ntax=0.02\ngrand_total=0.32\n"
		if code != 0 || string(out) != want {
			t.Fatalf("ledger: code=%d out=%q want=%q", code, out, want)
		}
		out, _, code = runBin(t, bin, []byte("val\n10\nNaN\n20\n"), nil, "stats", "--csv", "--col", "val", "--skip-nan")
		if code != 0 || !strings.Contains(string(out), "count=2\nskipped=1\n") || !strings.Contains(string(out), "mean=15\n") {
			t.Fatalf("stats: code=%d out=%q", code, out)
		}
	})

	// #10 tap-check
	t.Run("10-tap-check", func(t *testing.T) {
		bin := buildBin(t, binDir, "10-tap-check")
		tap := "TAP version 14\n1..2\nok 1 - a\nnot ok 2 - b # TODO later\n"
		out, _, code := runBin(t, bin, []byte(tap), nil, "--format", "json")
		want := "{\"files\":1,\"total\":2,\"passed\":1,\"failed\":0,\"skipped\":0,\"todo_fail\":1,\"todo_pass\":0,\"subtests\":0,\"plan_ok\":true,\"bailed_out\":false,\"status\":\"PASS\"}\n"
		if code != 0 || string(out) != want {
			t.Fatalf("tap-check json: code=%d out=%q want=%q", code, out, want)
		}
	})
}

func TestStage2CLIsEndToEnd(t *testing.T) {
	binDir := t.TempDir()
	workDir := t.TempDir()

	// #11 jsoncodec
	t.Run("11-jsoncodec", func(t *testing.T) {
		bin := buildBin(t, binDir, "11-jsoncodec")
		out, _, code := runBin(t, bin, []byte(`{"\uFB33":1,"😀":2,"b":-0.0}`), nil, "canonical")
		want := "{\"b\":0,\"😀\":2,\"\uFB33\":1}\n"
		if code != 0 || string(out) != want {
			t.Fatalf("canonical: code=%d out=%q want=%q", code, out, want)
		}
	})

	// #12 cli-spec
	t.Run("12-cli-spec", func(t *testing.T) {
		bin := buildBin(t, binDir, "12-cli-spec")
		schemaPath := filepath.Join(workDir, "cli.json")
		_ = os.WriteFile(schemaPath, []byte(`{"name":"demo","flags":[{"name":"count","short":"n","type":"int"}],"positionals":[{"name":"file","required":true}]}`), 0o644)
		out, _, code := runBin(t, bin, nil, nil, "parse", "--schema", schemaPath, "--", "-n42", "in.txt")
		if code != 0 || !strings.Contains(string(out), `"count":42`) || !strings.Contains(string(out), `"file":"in.txt"`) {
			t.Fatalf("cli-spec: code=%d out=%q", code, out)
		}
	})

	// #13 toml-cfg
	t.Run("13-toml-cfg", func(t *testing.T) {
		bin := buildBin(t, binDir, "13-toml-cfg")
		out, _, code := runBin(t, bin, []byte("a = 1\nb = \"hi\"\n"), nil, "decode")
		want := "{\"a\":{\"type\":\"integer\",\"value\":\"1\"},\"b\":{\"type\":\"string\",\"value\":\"hi\"}}\n"
		if code != 0 || string(out) != want {
			t.Fatalf("toml decode: code=%d out=%q want=%q", code, out, want)
		}
	})

	// #14 json-patch
	t.Run("14-json-patch", func(t *testing.T) {
		bin := buildBin(t, binDir, "14-json-patch")
		docPath := filepath.Join(workDir, "doc.json")
		patchPath := filepath.Join(workDir, "patch.json")
		orig := `{"a":1}`
		_ = os.WriteFile(docPath, []byte(orig), 0o644)
		_ = os.WriteFile(patchPath, []byte(`[{"op":"replace","path":"/a","value":2},{"op":"test","path":"/a","value":999}]`), 0o644)
		out, errOut, code := runBin(t, bin, nil, nil, "apply", "--patch", patchPath, "--in-place", docPath)
		after, _ := os.ReadFile(docPath)
		if code != 1 || len(out) != 0 || len(errOut) == 0 || string(after) != orig {
			t.Fatalf("atomic rollback failed: code=%d out=%q after=%q", code, out, string(after))
		}
	})

	// #15 json-schema
	t.Run("15-json-schema", func(t *testing.T) {
		bin := buildBin(t, binDir, "15-json-schema")
		schemaPath := filepath.Join(workDir, "schema.json")
		_ = os.WriteFile(schemaPath, []byte(`{"type":"object","required":["x"],"properties":{"x":{"type":"integer","minimum":1}}}`), 0o644)
		out, _, code := runBin(t, bin, []byte(`{"x":2.0}`), nil, "--schema", schemaPath)
		if code != 0 || !strings.Contains(string(out), `"valid":true`) {
			t.Fatalf("json-schema valid: code=%d out=%q", code, out)
		}
	})

	// #16 mustache
	t.Run("16-mustache", func(t *testing.T) {
		bin := buildBin(t, binDir, "16-mustache")
		tmplPath := filepath.Join(workDir, "t.mustache")
		dataPath := filepath.Join(workDir, "d.json")
		_ = os.WriteFile(tmplPath, []byte("Hi {{name}}!"), 0o644)
		_ = os.WriteFile(dataPath, []byte(`{"name":"<PL>"}`), 0o644)
		out, _, code := runBin(t, bin, nil, nil, "--template", tmplPath, "--data", dataPath)
		if code != 0 || string(out) != "Hi &lt;PL&gt;!" {
			t.Fatalf("mustache: code=%d out=%q", code, out)
		}
	})

	// #17 xml-stream
	t.Run("17-xml-stream", func(t *testing.T) {
		bin := buildBin(t, binDir, "17-xml-stream")
		out, _, code := runBin(t, bin, []byte(`<root xmlns="urn:x"><a/></root>`), nil, "validate")
		if code != 0 || string(out) != "elements=2 max_depth=2 namespaces=1\n" {
			t.Fatalf("xml validate: code=%d out=%q", code, out)
		}
	})

	// #18 grapheme-fmt
	t.Run("18-grapheme-fmt", func(t *testing.T) {
		bin := buildBin(t, binDir, "18-grapheme-fmt")
		out, _, code := runBin(t, bin, []byte("中文👨‍👩‍👧‍👦\n"), nil, "width")
		if code != 0 || string(out) != "6\t3\t9\t31\n" {
			t.Fatalf("grapheme width: code=%d out=%q", code, out)
		}
	})

	// #19 errdiag
	t.Run("19-errdiag", func(t *testing.T) {
		bin := buildBin(t, binDir, "19-errdiag")
		srcPath := filepath.Join(workDir, "ex.ml")
		diagPath := filepath.Join(workDir, "diag.json")
		_ = os.WriteFile(srcPath, []byte("\tlet 变量 = \"hi\""), 0o644)
		_ = os.WriteFile(diagPath, []byte(`{"file":"ex.ml","diagnostics":[{"severity":"error","code":"E1","message":"bad","spans":[{"start":14,"end":18,"label":"here","primary":true}]}]}`), 0o644)
		out, _, code := runBin(t, bin, nil, nil, "--source", srcPath, "--diag", diagPath, "--color", "never")
		if code != 0 || !strings.Contains(string(out), "               ^^^^ here\n") {
			t.Fatalf("errdiag: code=%d out=%q", code, out)
		}
	})

	// #20 structlog
	t.Run("20-structlog", func(t *testing.T) {
		bin := buildBin(t, binDir, "20-structlog")
		out, _, code := runBin(t, bin, nil, nil, "uuidv7", "--now-ms", "1645557742000", "--rand-hex", "0cc318c4dc0c0c07398f")
		if code != 0 || string(out) != "017f22e2-79b0-7cc3-98c4-dc0c0c07398f\n" {
			t.Fatalf("uuidv7: code=%d out=%q", code, out)
		}
	})
}
