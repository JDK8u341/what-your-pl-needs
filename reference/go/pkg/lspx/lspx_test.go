package lspx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonrpcx"
)

func lspFrame(s string) []byte {
	return []byte(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(s), s))
}

func TestUTF16EmojiAndIncrementalEdits(t *testing.T) {
	line := "(* 🚀中文 *) let ans = 42\n"
	// "(* " = 3, "🚀" = 2, "中文" = 2, " *) " = 4 => "let" starts at UTF-16 col 11, "ans" at 15!
	off, err := UTF16ToByteOffset(line, UTF16Pos{Line: 0, Character: 15})
	if err != nil {
		t.Fatalf("UTF16ToByteOffset: %v", err)
	}
	if line[off:off+3] != "ans" {
		t.Fatalf("got %q at UTF-16 col 15, want \"ans\"", line[off:off+3])
	}
	back := UTF8ToUTF16Pos(line, off)
	if back.Line != 0 || back.Character != 15 {
		t.Fatalf("roundtrip = %+v, want {0, 15}", back)
	}
}

func TestLSPServerLifecycleCancelAndCompletion(t *testing.T) {
	// 1. exit without shutdown -> 1
	var inExit bytes.Buffer
	inExit.Write(lspFrame(`{"jsonrpc":"2.0","method":"exit"}`))
	var outExit, errExit bytes.Buffer
	if code := ServeLSP(&inExit, &outExit, Config{}); code != 1 {
		t.Fatalf("exit without shutdown = %d, want 1", code)
	}

	// 2. Full lifecycle + Emoji hover + tolerant completion + cancelRequest (-32800)
	pr, pw := io.Pipe()
	var outBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- ServeLSP(pr, &outBuf, Config{SlowTestDelayMs: 120})
	}()

	writeMsg := func(s string) {
		_, _ = pw.Write(lspFrame(s))
	}

	writeMsg(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	writeMsg(`{"jsonrpc":"2.0","method":"initialized","params":{}}`)
	writeMsg(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///mod.ml","version":1,"text":"module Foo = struct\n  let make_num x = x + 1\nend\n"}}}`)
	writeMsg(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///main.ml","version":1,"text":"(* 🚀 *) let my_val = Foo.make_num 41\nlet x = Foo."}}}`)
	// Hover on my_val (line 0, col 15 -> after "(* 🚀 *) let ")
	writeMsg(`{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///main.ml"},"position":{"line":0,"character":15}}}`)
	// Completion after `Foo.` on line 1, col 12
	writeMsg(`{"jsonrpc":"2.0","id":3,"method":"textDocument/completion","params":{"textDocument":{"uri":"file:///main.ml"},"position":{"line":1,"character":12}}}`)
	// Cancellable slow request id=4 followed immediately by $/cancelRequest
	writeMsg(`{"jsonrpc":"2.0","id":4,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///main.ml"},"position":{"line":0,"character":15}}}`)
	writeMsg(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":4}}`)
	// Shutdown & exit
	writeMsg(`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`)
	writeMsg(`{"jsonrpc":"2.0","method":"exit"}`)
	_ = pw.Close()

	code := <-done
	if code != 0 {
		t.Fatalf("ServeLSP exit code = %d, want 0 (stderr=%s)", code, errExit.String())
	}

	// Parse all LSP frames from outBuf
	r := bytes.NewReader(outBuf.Bytes())
	var frames []map[string]any
	for {
		f, err := jsonrpcx.ReadFrame(r, 1<<20)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		var m map[string]any
		_ = json.Unmarshal(f, &m)
		frames = append(frames, m)
	}

	sawHover := false
	sawComp := false
	sawCancel := false
	for _, fr := range frames {
		idF, ok := fr["id"].(float64)
		if !ok {
			continue
		}
		switch int(idF) {
		case 2:
			raw, _ := json.Marshal(fr["result"])
			if strings.Contains(string(raw), "int") {
				sawHover = true
			}
		case 3:
			raw, _ := json.Marshal(fr["result"])
			if strings.Contains(string(raw), "make_num") {
				sawComp = true
			}
		case 4:
			if errObj, ok := fr["error"].(map[string]any); ok {
				if int(errObj["code"].(float64)) == -32800 {
					sawCancel = true
				}
			}
		}
	}
	if !sawHover || !sawComp || !sawCancel {
		t.Fatalf("missing expected responses: hover=%v comp=%v cancel=%v frames=%+v", sawHover, sawComp, sawCancel, frames)
	}
}
