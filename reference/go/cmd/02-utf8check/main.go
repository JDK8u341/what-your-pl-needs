package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

func formatStatsLine(st utf8x.Stats) []byte {
	buf := make([]byte, 0, 96)
	buf = append(buf, "bytes="...)
	buf = coreio.AppendUintDecimal(buf, st.Bytes)
	buf = append(buf, " chars="...)
	buf = coreio.AppendUintDecimal(buf, st.Chars)
	buf = append(buf, " lines="...)
	buf = coreio.AppendUintDecimal(buf, st.Lines)
	buf = append(buf, " invalid="...)
	buf = coreio.AppendUintDecimal(buf, st.Invalid)
	buf = append(buf, '\n')
	return buf
}

func main() {
	r := coreio.NewBufReader(os.Stdin)
	w := coreio.NewBufWriter(os.Stdout)
	san := utf8x.NewStreamSanitizer()
	var chunk [coreio.DefaultBufSize]byte

	for {
		n, err := r.ReadChunk(chunk[:])
		if n > 0 {
			if ferr := san.FeedChunk(chunk[:n], w); ferr != nil {
				_, _ = os.Stderr.Write([]byte("utf8check: " + ferr.Error() + "\n"))
				os.Exit(1)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			_, _ = os.Stderr.Write([]byte("utf8check: " + err.Error() + "\n"))
			os.Exit(1)
		}
	}
	if err := san.Finish(w); err != nil {
		_, _ = os.Stderr.Write([]byte("utf8check: " + err.Error() + "\n"))
		os.Exit(1)
	}
	if err := w.Flush(); err != nil {
		_, _ = os.Stderr.Write([]byte("utf8check: " + err.Error() + "\n"))
		os.Exit(1)
	}

	st := san.Stats()
	_, _ = os.Stderr.Write(formatStatsLine(st))
	if st.Invalid > 0 {
		os.Exit(1)
	}
}
