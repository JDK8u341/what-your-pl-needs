package lspx

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonrpcx"
)

func TestChallengerLSPEmojiUTF16IncrementalAndTolerantComplete(t *testing.T) {
	ws := NewWorkspace("")
	ws.OpenDoc("file:///mod.ml", "module Math = struct\n  let add1 x = x + 1\n  let mul2 x = x * 2\nend\n", 1)
	ws.OpenDoc("file:///main.ml", "(* 🚀 *) let val1 = 10\nlet partial = Math.", 1)

	// Incremental edit replacing "10" (UTF-16 cols 20..22 on line 0: "(* "=3, "🚀"=2, " *) let val1 = "=15) with "Math.add1 41"
	diags, err := ws.ApplyIncrementalChange("file:///main.ml", 2, []ContentChange{{
		HasRange: true,
		Range:    UTF16Range{Start: UTF16Pos{0, 20}, End: UTF16Pos{0, 22}},
		Text:     "Math.add1 41",
	}})
	if err != nil {
		t.Fatalf("ApplyIncrementalChange: %v", err)
	}
	_ = diags
	txt, _ := ws.DocText("file:///main.ml")
	if !strings.HasPrefix(txt, "(* 🚀 *) let val1 = Math.add1 41\n") {
		t.Fatalf("unexpected edited text: %q", txt)
	}

	// Surrogate split must error cleanly
	if _, err := UTF16ToByteOffset("🚀a", UTF16Pos{0, 1}); err == nil {
		t.Fatal("expected error when UTF-16 column splits surrogate pair")
	}

	// Tolerant completion on incomplete `let partial = Math.`
	items := ws.Complete("file:///main.ml", UTF16Pos{1, 19})
	hasAdd1 := false
	for _, it := range items {
		if it.Label == "add1" {
			hasAdd1 = true
		}
	}
	if !hasAdd1 {
		t.Fatalf("expected tolerant completion to include add1, got %+v", items)
	}

	// Hover on val1 after 🚀 (line 0, col 14 -> inside "val1", after "(* 🚀 *) let ")
	md, ok := ws.Hover("file:///main.ml", UTF16Pos{0, 14})
	if !ok || !strings.Contains(md, "int") {
		t.Fatalf("hover after Emoji failed: ok=%v md=%q", ok, md)
	}
}

func TestChallengerLSPConcurrentCancelAndDripFraming(t *testing.T) {
	pr, pw := io.Pipe()
	var outBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- ServeLSP(pr, &outBuf, Config{SlowTestDelayMs: 80})
	}()

	// Send 1-byte dripped initialize
	initFrame := lspFrame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	for i := 0; i < len(initFrame); i++ {
		_, _ = pw.Write(initFrame[i : i+1])
	}

	_, _ = pw.Write(lspFrame(`{"jsonrpc":"2.0","method":"initialized","params":{}}`))
	_, _ = pw.Write(lspFrame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///a.ml","version":1,"text":"let a = 1\n"}}}`))

	// Fire multiple slow requests and cancel half of them concurrently
	var wg sync.WaitGroup
	var wmu sync.Mutex
	writeSafe := func(b []byte) {
		wmu.Lock()
		_, _ = pw.Write(b)
		wmu.Unlock()
	}
	for id := 10; id < 18; id++ {
		wg.Add(1)
		go func(rid int) {
			defer wg.Done()
			req := lspFrame(`{"jsonrpc":"2.0","id":` + string(rune('0'+rid/10)) + string(rune('0'+rid%10)) + `,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///a.ml"},"position":{"line":0,"character":4}}}`)
			writeSafe(req)
			if rid%2 == 0 {
				time.Sleep(5 * time.Millisecond)
				writeSafe(lspFrame(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":` + string(rune('0'+rid/10)) + string(rune('0'+rid%10)) + `}}`))
			}
		}(id)
	}
	wg.Wait()
	time.Sleep(150 * time.Millisecond)

	_, _ = pw.Write(lspFrame(`{"jsonrpc":"2.0","id":99,"method":"shutdown"}`))
	_, _ = pw.Write(lspFrame(`{"jsonrpc":"2.0","method":"exit"}`))
	_ = pw.Close()

	if code := <-done; code != 0 {
		t.Fatalf("ServeLSP exit code = %d, want 0", code)
	}

	r := bytes.NewReader(outBuf.Bytes())
	cancelled := 0
	succeeded := 0
	for {
		fr, err := jsonrpcx.ReadFrame(r, 1<<20)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		var m map[string]any
		_ = json.Unmarshal(fr, &m)
		if idf, ok := m["id"].(float64); ok && int(idf) >= 10 && int(idf) < 18 {
			if errObj, okE := m["error"].(map[string]any); okE {
				if int(errObj["code"].(float64)) == CodeRequestCancelled {
					cancelled++
				}
			} else if _, okR := m["result"]; okR {
				succeeded++
			}
		}
	}
	if cancelled == 0 || succeeded == 0 {
		t.Fatalf("expected both cancelled (-32800) and succeeded responses, got cancelled=%d succeeded=%d", cancelled, succeeded)
	}
}
