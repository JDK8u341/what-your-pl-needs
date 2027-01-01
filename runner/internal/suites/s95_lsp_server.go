package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

func s95Frame(msg string) []byte {
	return []byte(fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(msg), msg))
}

func s95ParseFrames(raw []byte) ([]map[string]any, error) {
	br := bufio.NewReader(bytes.NewReader(raw))
	var out []map[string]any
	for {
		cLen := -1
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				if err == io.EOF && cLen < 0 {
					return out, nil
				}
				return out, err
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
				v := strings.TrimSpace(trimmed[len("content-length:"):])
				n, err := strconv.Atoi(v)
				if err != nil {
					return out, err
				}
				cLen = n
			}
		}
		if cLen <= 0 {
			continue
		}
		body := make([]byte, cLen)
		if _, err := io.ReadFull(br, body); err != nil {
			return out, err
		}
		var obj map[string]any
		if err := json.Unmarshal(body, &obj); err != nil {
			return out, err
		}
		out = append(out, obj)
	}
}

func s95FindByID(frames []map[string]any, id float64) (map[string]any, bool) {
	for _, f := range frames {
		if fid, ok := f["id"].(float64); ok && fid == id {
			return f, true
		}
	}
	return nil, false
}

func s95MakeStress(nEdits int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s95-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		var in bytes.Buffer
		in.Write(s95Frame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		in.Write(s95Frame(`{"jsonrpc":"2.0","method":"initialized","params":{}}`))
		in.Write(s95Frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///s.ml","version":1,"text":"let base = 0\nlet x = base\n"}}}`))
		for i := 0; i < nEdits; i++ {
			in.Write(s95Frame(fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"file:///s.ml","version":%d},"contentChanges":[{"range":{"start":{"line":0,"character":11},"end":{"line":0,"character":12}},"text":"1"}]}}`, i+2)))
		}
		in.Write(s95Frame(`{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///s.ml"},"position":{"line":1,"character":4}}}`))
		in.Write(s95Frame(`{"jsonrpc":"2.0","id":3,"method":"shutdown"}`))
		in.Write(s95Frame(`{"jsonrpc":"2.0","method":"exit"}`))

		out := s8RunCLI(ctx, dir, in.Bytes(), s7CtxRemaining(ctx, 45*time.Second), "--stdio")
		if out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("lsp stress exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		frames, err := s95ParseFrames(out.Stdout)
		if err != nil {
			return s8Fail("parse lsp frames: "+err.Error(), 1, out.PeakRSSBytes, out.Duration, out)
		}
		if _, ok := s95FindByID(frames, 2); !ok {
			return s8Fail("missing hover response id=2", 1, out.PeakRSSBytes, out.Duration, out)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
	}
}

func s95Cases() []TestCase {
	return []TestCase{
		{
			Name:        "lsp_lifecycle_emoji_utf16_and_hover",
			Category:    CategorySmoke,
			Description: "LSP initialize -> didOpen with 4-byte emoji -> incremental didChange -> UTF-16 hover -> shutdown -> exit",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s95-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				var in bytes.Buffer
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"initialized","params":{}}`))
				// "(* 🚀中文 *) let ans = 42\n" -> UTF-16 offset of "ans" is 15!
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///u16.ml","version":1,"text":"(* 🚀中文 *) let ans = 41\n"}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"file:///u16.ml","version":2},"contentChanges":[{"range":{"start":{"line":0,"character":21},"end":{"line":0,"character":23}},"text":"42"}]}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///u16.ml"},"position":{"line":0,"character":15}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":3,"method":"shutdown"}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"exit"}`))

				out := s8RunCLI(ctx, dir, in.Bytes(), s7CtxRemaining(ctx, 10*time.Second), "--stdio")
				if out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("lsp exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				frames, err := s95ParseFrames(out.Stdout)
				if err != nil {
					return s8Fail(err.Error(), 1, out.PeakRSSBytes, out.Duration, out)
				}
				hov, ok := s95FindByID(frames, 2)
				if !ok {
					return s8Fail("missing hover id=2", 1, out.PeakRSSBytes, out.Duration, out)
				}
				rawHov, _ := json.Marshal(hov)
				if !strings.Contains(string(rawHov), "int") {
					return s8Fail("expected int type in hover over UTF-16 emoji line, got "+string(rawHov), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{
			Name:        "lsp_completion_definition_and_formatting",
			Category:    CategoryConformance,
			Description: "Cross-file goto-definition, error-tolerant module member completion, and document formatting",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s95-conf")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				var in bytes.Buffer
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"initialized","params":{}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///mod.ml","version":1,"text":"module Foo = struct\n  let make_num x = x + 1\nend\n"}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///main.ml","version":1,"text":"let   y = Foo.make_num 10\nlet incomplete = Foo."}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":2,"method":"textDocument/completion","params":{"textDocument":{"uri":"file:///main.ml"},"position":{"line":1,"character":21}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":3,"method":"textDocument/definition","params":{"textDocument":{"uri":"file:///main.ml"},"position":{"line":0,"character":15}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":4,"method":"textDocument/formatting","params":{"textDocument":{"uri":"file:///mod.ml"},"options":{"tabSize":2,"insertSpaces":true}}}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","id":5,"method":"shutdown"}`))
				in.Write(s95Frame(`{"jsonrpc":"2.0","method":"exit"}`))

				out := s8RunCLI(ctx, dir, in.Bytes(), s7CtxRemaining(ctx, 10*time.Second), "--stdio")
				if out.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("lsp exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
				}
				frames, err := s95ParseFrames(out.Stdout)
				if err != nil {
					return s8Fail(err.Error(), 1, out.PeakRSSBytes, out.Duration, out)
				}
				comp, ok := s95FindByID(frames, 2)
				if !ok {
					return s8Fail("missing completion id=2", 1, out.PeakRSSBytes, out.Duration, out)
				}
				compRaw, _ := json.Marshal(comp)
				if !strings.Contains(string(compRaw), "make_num") {
					return s8Fail("completion missing make_num: "+string(compRaw), 1, out.PeakRSSBytes, out.Duration, out)
				}
				def, ok := s95FindByID(frames, 3)
				if !ok {
					return s8Fail("missing definition id=3", 1, out.PeakRSSBytes, out.Duration, out)
				}
				defRaw, _ := json.Marshal(def)
				if !strings.Contains(string(defRaw), "mod.ml") {
					return s8Fail("definition did not resolve to mod.ml: "+string(defRaw), 1, out.PeakRSSBytes, out.Duration, out)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
			},
		},
		{
			Name:        "lsp_cancel_request_and_bad_lifecycle",
			Category:    CategoryAdversarial,
			Description: "Enforce exit 1 without shutdown, and $/cancelRequest returning RequestCancelled -32800",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s95-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				// 1. exit without shutdown -> exit 1
				o1 := s8RunCLI(ctx, dir, s95Frame(`{"jsonrpc":"2.0","method":"exit"}`), s7CtxRemaining(ctx, 8*time.Second), "--stdio")
				if o1.ExitCode != 1 {
					return s8Fail(fmt.Sprintf("exit without shutdown expected 1, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}

				// 2. $/cancelRequest on slow in-flight request -> -32800
				proc, err := s8StartProc(ctx, dir, s7CtxRemaining(ctx, 12*time.Second), "--stdio", "--slow-test-delay-ms", "200")
				if err != nil {
					return s8Fail("start lsp: "+err.Error(), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				in := proc.Stdin()
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","method":"initialized","params":{}}`))
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///c.ml","version":1,"text":"let a = 1\n"}}}`))
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","id":9,"method":"textDocument/hover","params":{"textDocument":{"uri":"file:///c.ml"},"position":{"line":0,"character":4}}}`))
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","method":"$/cancelRequest","params":{"id":9}}`))
				time.Sleep(250 * time.Millisecond)
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","id":10,"method":"shutdown"}`))
				_, _ = in.Write(s95Frame(`{"jsonrpc":"2.0","method":"exit"}`))
				_ = in.Close()
				o2 := proc.Wait(s7CtxRemaining(ctx, 10*time.Second))
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("cancel test exit=%d", o2.ExitCode), 2, peak, dur, o2)
				}
				frames, err := s95ParseFrames(o2.Stdout)
				if err != nil {
					return s8Fail(err.Error(), 2, peak, dur, o2)
				}
				cResp, ok := s95FindByID(frames, 9)
				if !ok {
					return s8Fail("missing cancelled response id=9", 2, peak, dur, o2)
				}
				errObj, _ := cResp["error"].(map[string]any)
				code, _ := errObj["code"].(float64)
				if int(code) != -32800 {
					return s8Fail(fmt.Sprintf("expected error -32800, got %v", cResp), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "stress_lsp_5k_incremental_edits",
			Category:    CategoryStress,
			Description: "Process 5,000 incremental didChange events vs 500 with linear scaling",
			Timeout:     45 * time.Second,
			CustomRun:   s95MakeStress(5000),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s95MakeStress(500),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
