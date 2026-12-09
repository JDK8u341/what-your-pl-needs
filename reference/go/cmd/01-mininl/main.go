package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func formatPrefix(dst []byte, lineNum uint64) []byte {
	var digits [20]byte
	d := coreio.AppendUintDecimal(digits[:0], lineNum)
	dst = dst[:0]
	for pad := 6 - len(d); pad > 0; pad-- {
		dst = append(dst, ' ')
	}
	dst = append(dst, d...)
	dst = append(dst, '\t')
	return dst
}

func run(r *coreio.BufReader, w *coreio.BufWriter) error {
	var chunk [coreio.DefaultBufSize]byte
	var prefixBuf [32]byte
	lineNum := uint64(1)
	atLineStart := true

	for {
		n, err := r.ReadChunk(chunk[:])
		if n > 0 {
			pos := 0
			for pos < n {
				if atLineStart {
					prefix := formatPrefix(prefixBuf[:0], lineNum)
					if werr := w.WriteBytes(prefix); werr != nil {
						return werr
					}
					lineNum++
					atLineStart = false
				}
				nlRel := coreio.IndexByte(chunk[pos:n], '\n')
				if nlRel >= 0 {
					end := pos + nlRel + 1
					if werr := w.WriteBytes(chunk[pos:end]); werr != nil {
						return werr
					}
					pos = end
					atLineStart = true
				} else {
					if werr := w.WriteBytes(chunk[pos:n]); werr != nil {
						return werr
					}
					pos = n
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	return w.Flush()
}

func main() {
	r := coreio.NewBufReader(os.Stdin)
	w := coreio.NewBufWriter(os.Stdout)
	if err := run(r, w); err != nil {
		_, _ = os.Stderr.Write([]byte("mininl: " + err.Error() + "\n"))
		os.Exit(1)
	}
}
