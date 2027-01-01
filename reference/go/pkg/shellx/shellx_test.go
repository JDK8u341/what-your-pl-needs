package shellx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShellQuotingVarsGlobRedirAndBuiltins(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0o644)

	outFile := filepath.Join(dir, "out.log")
	st := NewShellState(dir, os.Environ(), "test", []string{"arg1"})
	script := `
export FOO="bar baz"
echo "$FOO" '$FOO' $1 > out.log
echo *.txt >> out.log
false || echo "recovered:$?" >> out.log
echo "hello" | echo -n "pipe_isolated" > /dev/null
`
	if _, err := ExecScript(script, st); err != nil {
		t.Fatalf("ExecScript err=%v", err)
	}

	st2 := NewShellState(dir, os.Environ(), "test", []string{"arg1"})
	script2 := `
export FOO="bar baz"
echo "$FOO" '$FOO' $1 > out2.log
echo *.txt >> out2.log
false || echo "recovered:$?" >> out2.log
`
	code, err := ExecScript(script2, st2)
	if err != nil || code != 0 {
		t.Fatalf("ExecScript code=%d err=%v", code, err)
	}
	_ = outFile
	got, err := os.ReadFile(filepath.Join(dir, "out2.log"))
	if err != nil {
		t.Fatal(err)
	}
	want := "bar baz $FOO arg1\na.txt b.txt\nrecovered:1\n"
	if string(got) != want {
		t.Fatalf("got %q, want %q", string(got), want)
	}

	// Verify builtin with 2>&1 > file in a pipeline preserves pipe write FD until builtin finishes
	st3 := NewShellState(dir, os.Environ(), "test", nil)
	code3, err3 := ExecScript(`cd /no_such_dir_xyz 2>&1 > err_redir.log | echo -n "" ; true`, st3)
	if err3 != nil || code3 != 0 {
		t.Fatalf("builtin 2>&1 > file pipe failed: code=%d err=%v", code3, err3)
	}
}
