package shellx

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShellxHelperProcess(t *testing.T) {
	mode := os.Getenv("SHELLX_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "drain-stdin-to-file":
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(os.Stdin)
		outPath := os.Getenv("SHELLX_HELPER_OUT")
		if outPath != "" {
			_ = os.WriteFile(outPath, buf.Bytes(), 0o644)
		}
		_, _ = os.Stdout.Write(buf.Bytes())
	case "flood":
		chunk := bytes.Repeat([]byte("ABCDEFGH\n"), 4096) // ~36KB per write
		for i := 0; i < 200; i++ {
			if _, err := os.Stdout.Write(chunk); err != nil {
				os.Exit(0)
			}
		}
	case "head5":
		var buf [4096]byte
		lines := 0
		for lines < 5 {
			n, err := os.Stdin.Read(buf[:])
			if n > 0 {
				for i := 0; i < n; i++ {
					_, _ = os.Stdout.Write([]byte{buf[i]})
					if buf[i] == '\n' {
						lines++
						if lines >= 5 {
							break
						}
					}
				}
			}
			if err != nil {
				break
			}
		}
	}
	os.Exit(0)
}

// Probe 1: Builtin in pipeline with `2>&1 > file` (pipe write-end ownership / early close).
func TestChallengerBuiltinPipelineStderrToPipeStdoutToFile(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pipeOutFile := filepath.Join(dir, "piped_err.txt")
	cmdOutFile := filepath.Join(dir, "builtin_stdout.txt")

	st := NewShellState(dir, os.Environ(), "test", nil)
	st.Env.Put("SHELLX_HELPER_MODE", "drain-stdin-to-file")
	st.Env.Put("SHELLX_HELPER_OUT", pipeOutFile)

	var outBuf, errBuf bytes.Buffer
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	st.Stdout = outW
	st.Stderr = errW

	// Stage 0 is a builtin (`cd /definitely_missing_dir_xyz`) with `2>&1 > builtin_stdout.txt`:
	// `2>&1` duplicates stdout (the pipe write end) onto stderr BEFORE `> builtin_stdout.txt`
	// redirects stdout to the file. Therefore stderr of `cd` MUST travel through the pipe to stage 1!
	script := `cd /definitely_missing_dir_xyz 2>&1 > ` + filepath.ToSlash(cmdOutFile) + ` | "` + filepath.ToSlash(exe) + `" -test.run=^TestShellxHelperProcess$`
	code, execErr := ExecScript(script, st)
	_ = outW.Close()
	_ = errW.Close()
	_, _ = outBuf.ReadFrom(outR)
	_, _ = errBuf.ReadFrom(errR)
	_ = outR.Close()
	_ = errR.Close()

	if execErr != nil {
		t.Fatalf("ExecScript error: %v", execErr)
	}
	if code != 0 {
		t.Fatalf("expected pipeline exit 0 from downstream helper, got %d (stderr=%q)", code, errBuf.String())
	}

	gotPiped, err := os.ReadFile(pipeOutFile)
	if err != nil {
		t.Fatalf("read pipeOutFile: %v", err)
	}
	if !strings.Contains(string(gotPiped), "no such directory") {
		t.Fatalf("expected cd error on pipe stdin via 2>&1 > file, got %q (parent stderr=%q)", string(gotPiped), errBuf.String())
	}
}

// Probe 1b: Builtin export error `2>&1 > file` in pipeline + broken pipe early exit + quote/expansion edge cases.
func TestChallengerBrokenPipeAndExpansionBoundaries(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outFile := filepath.Join(dir, "out.txt")

	// Broken pipe with high-volume producer piped into early-exit head5 helper
	st := NewShellState(dir, os.Environ(), "test", nil)
	st.Env.Put("SHELLX_HELPER_MODE", "flood")
	st2 := NewShellState(dir, os.Environ(), "test", nil)
	_ = st2
	// Use distinct wrapper via script env: flood sets SHELLX_HELPER_MODE=flood globally in env,
	// so use true as early-exit builtin consumer (closes pipe read-end immediately).
	script := `"` + filepath.ToSlash(exe) + `" -test.run=^TestShellxHelperProcess$ | true`
	code, execErr := ExecScript(script, st)
	if execErr != nil || code != 0 {
		t.Fatalf("flood | true failed: code=%d err=%v", code, execErr)
	}

	// Unquoted empty expansion elision vs quoted empty expansion preservation + escaped glob
	_ = os.WriteFile(filepath.Join(dir, "alpha.txt"), []byte("x"), 0o644)
	st3 := NewShellState(dir, os.Environ(), "test", nil)
	script3 := `echo $UNSET_VAR "" \* > ` + filepath.ToSlash(outFile)
	code, execErr = ExecScript(script3, st3)
	if execErr != nil || code != 0 {
		t.Fatalf("expansion script failed: code=%d err=%v", code, execErr)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != " *\n" {
		t.Fatalf("expected %q, got %q", " *\n", string(got))
	}
}
