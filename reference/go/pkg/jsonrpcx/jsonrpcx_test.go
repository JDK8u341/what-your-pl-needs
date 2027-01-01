package jsonrpcx

import (
	"bytes"
	"io"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

type oneByteReader struct {
	data []byte
	pos  int
}

func (o *oneByteReader) Read(p []byte) (int, error) {
	if o.pos >= len(o.data) {
		return 0, io.EOF
	}
	p[0] = o.data[o.pos]
	o.pos++
	return 1, nil
}

func encodeFrameBytes(payload string) []byte {
	return []byte("Content-Length: " + coreio.FormatIntDecimal(int64(len(payload))) + "\r\n\r\n" + payload)
}

func TestJSONRPCDripUTF8BatchNotificationsAndWAL(t *testing.T) {
	dbDir := t.TempDir()
	db, err := walx.Open(dbDir, walx.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	srv := NewServer(1024 * 1024)
	RegisterWALHandlers(srv, db)

	var in bytes.Buffer
	// 1. Multi-byte UTF-8 echo
	in.Write(encodeFrameBytes(`{"jsonrpc":"2.0","method":"rpc.echo","params":{"msg":"café🚀"},"id":1}`))
	// 2. Notification (silent!)
	in.Write(encodeFrameBytes(`{"jsonrpc":"2.0","method":"kv.put","params":{"key":"k1","value":"v1"}}`))
	// 3. Coalesced positional + named batch with error + notification
	in.Write(encodeFrameBytes(`[{"jsonrpc":"2.0","method":"kv.get","params":["k1"],"id":2},{"jsonrpc":"2.0","method":"rpc.echo","params":{"n":1}},{"jsonrpc":"2.0","method":"nope","id":3}]`))
	// 4. Empty batch -> -32600
	in.Write(encodeFrameBytes(`[]`))
	// 5. Malformed JSON -> -32700
	in.Write(encodeFrameBytes(`{bad`))

	var out bytes.Buffer
	if err := srv.Serve(&oneByteReader{data: in.Bytes()}, &out); err != nil {
		t.Fatalf("Serve failed under 1-byte drip: %v", err)
	}

	// Read back 4 framed responses (notification produced 0 frames!)
	r := bytes.NewReader(out.Bytes())
	var frames []string
	for {
		fr, ferr := ReadFrame(r, DefaultMaxFrameBytes)
		if ferr == io.EOF {
			break
		}
		if ferr != nil {
			t.Fatalf("ReadFrame error: %v", ferr)
		}
		frames = append(frames, string(fr))
	}
	if len(frames) != 4 {
		t.Fatalf("expected 4 response frames, got %d: %v", len(frames), frames)
	}

	// Truncated body must fail
	if _, err := ReadFrame(bytes.NewReader([]byte("Content-Length: 10\r\n\r\nabc")), 1024); err == nil {
		t.Fatalf("expected error on truncated body")
	}
}
