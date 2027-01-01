package obsx

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

// Serve starts a CollectorServer on listenAddr until stdin EOF or SIGINT/SIGTERM.
func Serve(listenAddr string, cfg ServerConfig, cs *CollectorServer, stdin io.Reader, stdout, stderr io.Writer) int {
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	if cs == nil {
		cfg.Stderr = stderr
		cs = NewCollectorServer(cfg)
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(stderr, "obs-telemetry: listen %s: %v\n", listenAddr, err)
		return 1
	}

	var once sync.Once
	shutdownFn := func() {
		once.Do(func() {
			cs.Close(500 * time.Millisecond)
			_ = ln.Close()
		})
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		shutdownFn()
	}()
	go http1x.WaitGracefulShutdown(stdin, shutdownFn)

	fmt.Fprintf(stdout, "READY %s\n", ln.Addr().String())
	if f, ok := stdout.(interface{ Flush() error }); ok {
		_ = f.Flush()
	}

	err = cs.Serve(ln)
	signal.Stop(sigCh)
	shutdownFn()
	if err != nil && !strings.Contains(err.Error(), "closed") {
		fmt.Fprintf(stderr, "obs-telemetry: serve error: %v\n", err)
		return 1
	}
	return 0
}

func loadConfigFile(path string, cfg *ServerConfig, rulesOut *[]AlertRule) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	tbl, err := tomlx.Parse(raw)
	if err != nil {
		return err
	}
	if v, ok := tbl.Entries.Get("max_series"); ok && v.Kind == tomlx.KindInt && v.Int > 0 {
		cfg.MaxSeries = int(v.Int)
	}
	if v, ok := tbl.Entries.Get("webhook"); ok && v.Kind == tomlx.KindString {
		cfg.DefaultWebhook = v.Str
	}
	if rv, ok := tbl.Entries.Get("alerts"); ok && rv.Kind == tomlx.KindArrayOfTables {
		for _, rt := range rv.TableArr {
			var ar AlertRule
			if v, ok := rt.Entries.Get("name"); ok && v.Kind == tomlx.KindString {
				ar.Name = v.Str
			}
			if v, ok := rt.Entries.Get("expr"); ok && v.Kind == tomlx.KindString {
				ar.Expr = v.Str
			}
			if v, ok := rt.Entries.Get("op"); ok && v.Kind == tomlx.KindString {
				ar.Op = v.Str
			}
			if v, ok := rt.Entries.Get("webhook"); ok && v.Kind == tomlx.KindString {
				ar.Webhook = v.Str
			}
			if v, ok := rt.Entries.Get("threshold"); ok {
				if v.Kind == tomlx.KindFloat {
					ar.Threshold = v.Float
				} else if v.Kind == tomlx.KindInt {
					ar.Threshold = float64(v.Int)
				}
			}
			if v, ok := rt.Entries.Get("for_ms"); ok && v.Kind == tomlx.KindInt {
				ar.ForMs = v.Int
			}
			if ar.Name != "" && ar.Expr != "" {
				*rulesOut = append(*rulesOut, ar)
			}
		}
	}
	return nil
}

// CLI runs the obs-telemetry command-line entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprintln(stderr, "usage: obs-telemetry serve --listen 127.0.0.1:0 [--config <OBS.toml>] [--clock-mode system|virtual] [--max-series <N>] [--webhook <URL>]")
		return 2
	}
	listenAddr := "127.0.0.1:0"
	configPath := ""
	clockMode := "system"
	maxSeries := 4096
	webhook := ""

	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		if i+1 >= len(rest) {
			fmt.Fprintf(stderr, "obs-telemetry: flag %q requires value\n", rest[i])
			return 2
		}
		f := rest[i]
		i++
		v := rest[i]
		switch f {
		case "--listen":
			listenAddr = v
		case "--config":
			configPath = v
		case "--clock-mode":
			clockMode = v
		case "--max-series":
			n, err := strconv.Atoi(v)
			if err != nil {
				fmt.Fprintf(stderr, "obs-telemetry: invalid --max-series %q\n", v)
				return 2
			}
			maxSeries = n
		case "--webhook":
			webhook = v
		default:
			fmt.Fprintf(stderr, "obs-telemetry: unknown flag %q\n", f)
			return 2
		}
	}
	if maxSeries < 1 {
		fmt.Fprintf(stderr, "obs-telemetry: --max-series must be >= 1 (got %d)\n", maxSeries)
		return 2
	}
	if clockMode != "system" && clockMode != "virtual" {
		fmt.Fprintf(stderr, "obs-telemetry: invalid --clock-mode %q\n", clockMode)
		return 2
	}

	cfg := ServerConfig{
		MaxSeries:      maxSeries,
		VirtualClock:   clockMode == "virtual",
		DefaultWebhook: webhook,
		Stderr:         stderr,
	}
	var initRules []AlertRule
	if configPath != "" {
		if err := loadConfigFile(configPath, &cfg, &initRules); err != nil {
			fmt.Fprintf(stderr, "obs-telemetry: config %q: %v\n", configPath, err)
			return 1
		}
		if maxSeries != 4096 {
			cfg.MaxSeries = maxSeries
		}
		if webhook != "" {
			cfg.DefaultWebhook = webhook
		}
	}
	cs := NewCollectorServer(cfg)
	for _, ar := range initRules {
		_ = cs.Alerts.AddRule(ar)
	}
	return Serve(listenAddr, cfg, cs, stdin, stdout, stderr)
}
