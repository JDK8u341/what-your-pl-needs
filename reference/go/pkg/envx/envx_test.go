package envx

import (
	"bytes"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func runExpand(t *testing.T, tmpl string, base []string, overrides []EnvEntry, strict bool) (string, error) {
	t.Helper()
	ov := OverlayEnv(base, overrides)
	var out bytes.Buffer
	err := ExpandTemplate(coreio.NewBufReader(strings.NewReader(tmpl)), coreio.NewBufWriter(&out), ov.Lookup, strict)
	return out.String(), err
}

func TestExpandMatrixAndEscapes(t *testing.T) {
	base := []string{"HOST=db.local", "EMPTY=", "INJ=${OTHER}", "OTHER=secret", "UTF8=汉字🚀"}
	overrides := []EnvEntry{
		{Key: "DSN", Value: "a=b=c"},
		{Key: "HOST", Value: "override.local"},
	}

	cases := []struct {
		tmpl   string
		strict bool
		want   string
	}{
		{"host=${HOST}:${PORT:-5432}", false, "host=override.local:5432"},
		{"a=${EMPTY:-def},b=${EMPTY-def}", false, "a=def,b="},
		{"u1=${UNSET:-def},u2=${UNSET-def},u3=${UNSET}", false, "u1=def,u2=def,u3="},
		{"price=$50 $${HOST} $$$$ $$$ $", false, "price=$50 ${HOST} $$ $$ $"},
		{"dsn=${DSN} inj=${INJ} utf8=${UTF8}", false, "dsn=a=b=c inj=${OTHER} utf8=汉字🚀"},
		{"${EMPTY?must exist}", false, ""},
		{"${EMPTY:-}", false, ""},
	}
	for _, tc := range cases {
		got, err := runExpand(t, tc.tmpl, base, overrides, tc.strict)
		if err != nil {
			t.Fatalf("tmpl %q: unexpected error: %v", tc.tmpl, err)
		}
		if got != tc.want {
			t.Fatalf("tmpl %q: got %q, want %q", tc.tmpl, got, tc.want)
		}
	}
}

func TestExpandErrors(t *testing.T) {
	base := []string{"EMPTY="}
	errCases := []struct {
		tmpl    string
		strict  bool
		wantSub string
	}{
		{"${UNSET}", true, "UNSET"},
		{"${EMPTY:?must set EMPTY}", false, "must set EMPTY"},
		{"${UNSET?missing var}", false, "UNSET"},
		{"${UNCLOSED", false, "unclosed"},
		{"${}", false, "invalid"},
		{"${1BAD}", false, "invalid"},
		{"${A+B}", false, "unsupported"},
	}
	for _, tc := range errCases {
		_, err := runExpand(t, tc.tmpl, base, nil, tc.strict)
		if err == nil {
			t.Fatalf("tmpl %q: expected error containing %q", tc.tmpl, tc.wantSub)
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("tmpl %q: err=%q does not contain %q", tc.tmpl, err.Error(), tc.wantSub)
		}
	}
}
