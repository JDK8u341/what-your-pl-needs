package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("envsubst: " + msg + "\n"))
	os.Exit(2)
}

func main() {
	strict := false
	var overrides []envx.EnvEntry

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--strict":
			strict = true
		case "-e":
			if i+1 >= len(args) {
				usageError("missing KEY=VAL argument after -e")
			}
			i++
			kv := args[i]
			eq := coreio.IndexByteString(kv, '=')
			if eq <= 0 {
				usageError("invalid -e argument (expected KEY=VAL): " + kv)
			}
			overrides = append(overrides, envx.EnvEntry{
				Key:   kv[:eq],
				Value: kv[eq+1:],
			})
		default:
			usageError("unexpected argument: " + arg)
		}
	}

	env := envx.OverlayEnv(os.Environ(), overrides)
	r := coreio.NewBufReader(os.Stdin)
	w := coreio.NewBufWriter(os.Stdout)

	if err := envx.ExpandTemplate(r, w, env.Lookup, strict); err != nil {
		_, _ = os.Stderr.Write([]byte("envsubst: " + err.Error() + "\n"))
		os.Exit(1)
	}
}
