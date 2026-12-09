package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pathurl"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("pathutil: " + msg + "\n"))
	os.Exit(2)
}

func runError(err error) {
	_, _ = os.Stderr.Write([]byte("pathutil: " + err.Error() + "\n"))
	os.Exit(1)
}

func main() {
	_ = mapx.HashString64("")
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand")
	}
	w := coreio.NewBufWriter(os.Stdout)

	switch args[0] {
	case "norm":
		if len(args) != 2 {
			usageError("usage: pathutil norm <PATH>")
		}
		res, err := pathurl.NormPosix(args[1])
		if err != nil {
			runError(err)
		}
		_ = w.WriteString(res)
		_ = w.WriteByte('\n')

	case "rel":
		if len(args) != 3 {
			usageError("usage: pathutil rel <BASE> <TARGET>")
		}
		res, err := pathurl.RelPosix(args[1], args[2])
		if err != nil {
			runError(err)
		}
		_ = w.WriteString(res)
		_ = w.WriteByte('\n')

	case "jail":
		if len(args) != 3 {
			usageError("usage: pathutil jail <ROOT> <REL>")
		}
		res, err := pathurl.JailResolve(args[1], args[2])
		if err != nil {
			runError(err)
		}
		_ = w.WriteString(res)
		_ = w.WriteByte('\n')

	case "url-parse":
		if len(args) != 2 {
			usageError("usage: pathutil url-parse <URL>")
		}
		u, err := pathurl.ParseURL(args[1])
		if err != nil {
			runError(err)
		}
		_ = w.WriteString("scheme=" + u.Scheme + "\n")
		_ = w.WriteString("userinfo=" + u.Userinfo + "\n")
		_ = w.WriteString("host=" + u.Host + "\n")
		_ = w.WriteString("port=" + u.Port + "\n")
		_ = w.WriteString("path=" + u.Path + "\n")
		_ = w.WriteString("query=" + u.Query + "\n")
		_ = w.WriteString("fragment=" + u.Fragment + "\n")

	case "url-resolve":
		if len(args) != 3 {
			usageError("usage: pathutil url-resolve <BASE_URL> <REF_URL>")
		}
		base, err := pathurl.ParseURL(args[1])
		if err != nil {
			runError(err)
		}
		ref, err := pathurl.ParseURL(args[2])
		if err != nil {
			runError(err)
		}
		res, err := pathurl.ResolveURL(base, ref)
		if err != nil {
			runError(err)
		}
		_ = w.WriteString(pathurl.FormatURL(res))
		_ = w.WriteByte('\n')

	case "query-parse":
		if len(args) != 2 {
			usageError("usage: pathutil query-parse <QUERY>")
		}
		params, err := pathurl.ParseQuery(args[1])
		if err != nil {
			runError(err)
		}
		for _, p := range params {
			_ = w.WriteString(p.Key)
			_ = w.WriteByte('\t')
			_ = w.WriteString(p.Value)
			_ = w.WriteByte('\n')
		}

	default:
		usageError("unknown subcommand: " + args[0])
	}

	if err := w.Flush(); err != nil {
		runError(err)
	}
}
