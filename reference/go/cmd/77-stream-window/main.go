package main

import (
	"io"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/streamx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 || args[0] != "run" {
		writeErr("usage: stream-window run --input <PATH> --window tumbling|sliding|session [FLAGS]")
		os.Exit(2)
	}

	var inputPath, winStr, ckptDir, outPath, lateOutPath string
	var cfg streamx.Config
	hasSize, hasSlide, hasGap := false, false, false

	for i := 1; i < len(args); i++ {
		flag := args[i]
		if flag == "--resume" {
			cfg.Resume = true
			continue
		}
		if !strings.HasPrefix(flag, "--") || i+1 >= len(args) {
			writeErr("invalid flag: " + flag)
			os.Exit(2)
		}
		v := args[i+1]
		i++
		switch flag {
		case "--input":
			inputPath = v
		case "--window":
			winStr = v
		case "--size-ms":
			n, ok := coreio.ParseInt64(v)
			if !ok || n <= 0 {
				writeErr("--size-ms must be > 0")
				os.Exit(2)
			}
			cfg.SizeMs = n
			hasSize = true
		case "--slide-ms":
			n, ok := coreio.ParseInt64(v)
			if !ok || n <= 0 {
				writeErr("--slide-ms must be > 0")
				os.Exit(2)
			}
			cfg.SlideMs = n
			hasSlide = true
		case "--gap-ms":
			n, ok := coreio.ParseInt64(v)
			if !ok || n <= 0 {
				writeErr("--gap-ms must be > 0")
				os.Exit(2)
			}
			cfg.GapMs = n
			hasGap = true
		case "--max-ooo-ms":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 0 {
				writeErr("--max-ooo-ms must be >= 0")
				os.Exit(2)
			}
			cfg.MaxOOOMs = n
		case "--allowed-lateness-ms":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 0 {
				writeErr("--allowed-lateness-ms must be >= 0")
				os.Exit(2)
			}
			cfg.AllowedLatenessMs = n
		case "--checkpoint-dir":
			ckptDir = v
		case "--checkpoint-every":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 0 {
				writeErr("--checkpoint-every must be >= 0")
				os.Exit(2)
			}
			cfg.CheckpointEvery = n
		case "--stop-after":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 0 {
				writeErr("--stop-after must be >= 0")
				os.Exit(2)
			}
			cfg.StopAfter = n
		case "--out":
			outPath = v
		case "--late-out":
			lateOutPath = v
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	if inputPath == "" || winStr == "" {
		writeErr("--input and --window are required")
		os.Exit(2)
	}
	wk, err := streamx.ParseWindowKind(winStr)
	if err != nil {
		writeErr(err.Error())
		os.Exit(2)
	}
	cfg.WindowKind = wk
	cfg.CheckpointDir = ckptDir

	switch wk {
	case streamx.WindowTumbling:
		if !hasSize {
			writeErr("tumbling window requires --size-ms")
			os.Exit(2)
		}
	case streamx.WindowSliding:
		if !hasSize || !hasSlide {
			writeErr("sliding window requires --size-ms and --slide-ms")
			os.Exit(2)
		}
	case streamx.WindowSession:
		if !hasGap {
			writeErr("session window requires --gap-ms")
			os.Exit(2)
		}
	}

	var outW io.Writer = os.Stdout
	var outFile *os.File
	if outPath != "" {
		flags := os.O_CREATE | os.O_RDWR
		if !cfg.Resume {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(outPath, flags, 0o644)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer f.Close()
		outFile = f
		outW = f
	}

	var lateW io.Writer
	var lateFile *os.File
	if lateOutPath != "" {
		flags := os.O_CREATE | os.O_RDWR
		if !cfg.Resume {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(lateOutPath, flags, 0o644)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer f.Close()
		lateFile = f
		lateW = f
	}

	proc := streamx.NewProcessor(cfg, outW, lateW, outFile, lateFile)
	if cfg.Resume {
		if err := proc.LoadCheckpoint(); err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
	}

	if strings.HasPrefix(inputPath, "commitlog://") {
		if err := proc.RunCommitLogStream(inputPath); err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		return
	}

	if inputPath == "-" {
		if err := proc.RunFileStream(os.Stdin, false); err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		return
	}

	inf, err := os.Open(inputPath)
	if err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}
	defer inf.Close()
	if err := proc.RunFileStream(inf, true); err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}
}
