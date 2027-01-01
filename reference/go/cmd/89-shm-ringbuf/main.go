package main

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/shmipcx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "shm-ringbuf",
		Description: "Shared-memory / file-backed SPSC ring buffer IPC",
		Flags: []clispec.FlagSpec{
			{Name: "ring-file", Type: "string", Required: true},
			{Name: "mode", Type: "enum", Enum: []string{"produce", "consume"}, Required: true},
			{Name: "sync-mode", Type: "enum", Enum: []string{"mmap-atomic", "file-lock"}, HasDefault: true, Default: jsonx.StringVal("mmap-atomic")},
			{Name: "count", Type: "int", Required: true},
			{Name: "seed", Type: "int", HasDefault: true, Default: jsonx.IntVal(1)},
			{Name: "out-sha", Type: "string", HasDefault: true, Default: jsonx.StringVal("")},
			{Name: "peer-timeout-ms", Type: "int", HasDefault: true, Default: jsonx.IntVal(5000)},
		},
	}
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "shm-ringbuf: %s\n", e.Message)
		}
		return 2
	}

	ringV, _ := out.Flags.Get("ring-file")
	modeV, _ := out.Flags.Get("mode")
	syncV, _ := out.Flags.Get("sync-mode")
	countV, _ := out.Flags.Get("count")
	seedV, _ := out.Flags.Get("seed")
	outShaV, _ := out.Flags.Get("out-sha")
	toV, _ := out.Flags.Get("peer-timeout-ms")

	count, err := strconv.ParseInt(countV.NumRaw, 10, 64)
	if err != nil || count < 0 {
		fmt.Fprintf(os.Stderr, "shm-ringbuf: invalid --count %q\n", countV.NumRaw)
		return 2
	}
	seed, err := strconv.ParseUint(seedV.NumRaw, 10, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "shm-ringbuf: invalid --seed %q\n", seedV.NumRaw)
		return 2
	}
	timeoutMs, err := strconv.ParseInt(toV.NumRaw, 10, 64)
	if err != nil || timeoutMs < 1 {
		fmt.Fprintf(os.Stderr, "shm-ringbuf: invalid --peer-timeout-ms %q\n", toV.NumRaw)
		return 2
	}
	syncMode, ok := shmipcx.ParseSyncMode(syncV.Str)
	if !ok {
		fmt.Fprintf(os.Stderr, "shm-ringbuf: invalid --sync-mode %q\n", syncV.Str)
		return 2
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond

	var shaHex string
	if modeV.Str == "produce" {
		shaHex, err = shmipcx.ProduceSeeded(ringV.Str, syncMode, uint64(count), seed, timeout)
	} else {
		shaHex, err = shmipcx.ConsumeAndVerify(ringV.Str, syncMode, uint64(count), timeout)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "shm-ringbuf: %v\n", err)
		return 1
	}

	line := shaHex + "\n"
	if outShaV.Str != "" {
		if err := os.WriteFile(outShaV.Str, []byte(line), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "shm-ringbuf: write --out-sha %q: %v\n", outShaV.Str, err)
			return 1
		}
	} else {
		_, _ = os.Stdout.WriteString(line)
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:]))
}
