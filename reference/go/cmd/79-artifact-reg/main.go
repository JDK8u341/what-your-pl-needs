package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regx"
)

func fatalUsage(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}

func main() {
	args := os.Args[1:]
	listenAddr := ""
	dataDir := ""
	secretHex := ""
	graceMs := int64(30000)
	clockMode := "real"

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			if i+1 >= len(args) {
				fatalUsage("missing --listen value")
			}
			listenAddr = args[i+1]
			i++
		case "--data-dir":
			if i+1 >= len(args) {
				fatalUsage("missing --data-dir value")
			}
			dataDir = args[i+1]
			i++
		case "--hmac-secret":
			if i+1 >= len(args) {
				fatalUsage("missing --hmac-secret value")
			}
			secretHex = args[i+1]
			i++
		case "--upload-grace-ms":
			if i+1 >= len(args) {
				fatalUsage("missing --upload-grace-ms value")
			}
			v, ok := coreio.ParseInt64(args[i+1])
			if !ok || v <= 0 {
				fatalUsage("invalid --upload-grace-ms")
			}
			graceMs = v
			i++
		case "--clock-mode":
			if i+1 >= len(args) {
				fatalUsage("missing --clock-mode value")
			}
			clockMode = args[i+1]
			if clockMode != "real" && clockMode != "virtual" {
				fatalUsage("invalid --clock-mode")
			}
			i++
		default:
			fatalUsage("unknown flag: " + args[i])
		}
	}

	if listenAddr == "" || dataDir == "" {
		fatalUsage("usage: 79-artifact-reg --listen <addr> --data-dir <dir> [--hmac-secret <hex>] [--upload-grace-ms 30000] [--clock-mode real|virtual]")
	}

	var secret []byte
	if secretHex != "" {
		b, err := binx.HexDecode(secretHex, false)
		if err != nil {
			fatalUsage("invalid --hmac-secret hex: " + err.Error())
		}
		secret = b
	}

	reg, err := regx.OpenRegistry(regx.Config{
		DataDir:       dataDir,
		HMACSecret:    secret,
		UploadGraceMs: graceMs,
		ClockMode:     clockMode,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}

	srv := http1x.NewServer(reg, http1x.ServerConfig{
		StreamBody:   true,
		MaxBodyBytes: 1 << 30,
		ReadTimeout:  60 * time.Second,
	})

	fmt.Printf("READY %s\n", ln.Addr().String())
	_ = os.Stdout.Sync()

	stopCh := make(chan struct{}, 1)
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		select {
		case stopCh <- struct{}{}:
		default:
		}
	}()
	go func() {
		var buf [64]byte
		for {
			_, rerr := os.Stdin.Read(buf[:])
			if rerr != nil {
				if rerr == io.EOF || rerr != nil {
					select {
					case stopCh <- struct{}{}:
					default:
					}
					return
				}
			}
		}
	}()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	select {
	case <-stopCh:
		srv.Shutdown(3 * time.Second)
		_ = reg.SyncAndClose()
		os.Exit(0)
	case err := <-serveErr:
		_ = reg.SyncAndClose()
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
	}
}
