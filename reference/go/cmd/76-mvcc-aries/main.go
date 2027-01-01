package main

import (
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mvccx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	args := os.Args[1:]
	var listenAddr, dataDir string
	faultPoint := "none"

	for i := 0; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "--") || i+1 >= len(args) {
			writeErr("invalid flag: " + flag)
			os.Exit(2)
		}
		v := args[i+1]
		i++
		switch flag {
		case "--listen":
			listenAddr = v
		case "--data-dir":
			dataDir = v
		case "--fault-point":
			if v != "none" && v != "after_table_before_index" {
				writeErr("invalid --fault-point: " + v)
				os.Exit(2)
			}
			faultPoint = v
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	if listenAddr == "" || dataDir == "" {
		writeErr("usage: mvcc-aries --listen 127.0.0.1:0 --data-dir <DIR> [--fault-point none|after_table_before_index]")
		os.Exit(2)
	}

	txm, err := mvccx.OpenTxManager(dataDir, faultPoint)
	if err != nil {
		writeErr("init failed: " + err.Error())
		os.Exit(1)
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		_ = txm.Close()
		writeErr("listen failed: " + err.Error())
		os.Exit(1)
	}

	srv := mvccx.NewServer(txm)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	eofCh := make(chan struct{})
	go func() {
		var buf [64]byte
		for {
			_, rerr := os.Stdin.Read(buf[:])
			if rerr != nil {
				if rerr == io.EOF || rerr != nil {
					close(eofCh)
					return
				}
			}
		}
	}()

	_, _ = os.Stdout.WriteString("READY " + ln.Addr().String() + "\n")
	_ = os.Stdout.Sync()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()

	select {
	case <-sigCh:
	case <-eofCh:
	case <-serveDone:
	}

	srv.Shutdown(2 * time.Second)
	os.Exit(0)
}
