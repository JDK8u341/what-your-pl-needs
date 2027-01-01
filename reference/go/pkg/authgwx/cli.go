package authgwx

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

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

// ServeGateway runs the auth gateway HTTP server on listenAddr until stdin EOF or SIGINT/SIGTERM.
func ServeGateway(listenAddr string, cfg *PolicyConfig, virtualClock bool, stdin io.Reader, stdout, stderr io.Writer) int {
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(stderr, "auth-gateway: listen %s: %v\n", listenAddr, err)
		return 1
	}

	gw := NewGateway(cfg, virtualClock, stderr)

	var once sync.Once
	shutdownFn := func() {
		once.Do(func() {
			gw.Close(500 * time.Millisecond)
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

	err = gw.Serve(ln)
	signal.Stop(sigCh)
	shutdownFn()
	if err != nil && !strings.Contains(err.Error(), "closed") {
		fmt.Fprintf(stderr, "auth-gateway: serve error: %v\n", err)
		return 1
	}
	return 0
}

// CLI runs the auth-gateway command-line entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: auth-gateway <serve|crypto-vec> [flags]")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "serve":
		listenAddr := "127.0.0.1:0"
		configPath := ""
		clockMode := "system"
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--listen":
				if i+1 >= len(rest) {
					fmt.Fprintln(stderr, "auth-gateway: --listen requires a value")
					return 2
				}
				i++
				listenAddr = rest[i]
			case "--config":
				if i+1 >= len(rest) {
					fmt.Fprintln(stderr, "auth-gateway: --config requires a value")
					return 2
				}
				i++
				configPath = rest[i]
			case "--clock-mode":
				if i+1 >= len(rest) {
					fmt.Fprintln(stderr, "auth-gateway: --clock-mode requires a value")
					return 2
				}
				i++
				clockMode = rest[i]
			default:
				fmt.Fprintf(stderr, "auth-gateway: unknown serve flag %q\n", rest[i])
				return 2
			}
		}
		if clockMode != "system" && clockMode != "virtual" {
			fmt.Fprintf(stderr, "auth-gateway: invalid --clock-mode %q\n", clockMode)
			return 2
		}
		var cfg *PolicyConfig
		if configPath != "" {
			raw, err := os.ReadFile(configPath)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: read config %q: %v\n", configPath, err)
				return 1
			}
			parsed, err := LoadPolicyConfig(raw)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: parse config %q: %v\n", configPath, err)
				return 2
			}
			cfg = parsed
		}
		return ServeGateway(listenAddr, cfg, clockMode == "virtual", stdin, stdout, stderr)

	case "crypto-vec":
		return runCryptoVec(rest, stdout, stderr)

	default:
		fmt.Fprintf(stderr, "auth-gateway: unknown subcommand %q\n", sub)
		return 2
	}
}

func runCryptoVec(args []string, stdout, stderr io.Writer) int {
	var mode, seedHex, pubHex, msgHex, msgText, sigHex string
	var secretHex, secretText, secretB32, alg, code, token, kid, iss, aud string
	var timeUnix int64
	periodSec := int64(30)
	digits := 6
	var nowUnix, skewSec int64
	hasNow := false

	for i := 0; i < len(args); i++ {
		if i+1 >= len(args) {
			fmt.Fprintf(stderr, "auth-gateway: flag %q requires value\n", args[i])
			return 2
		}
		f := args[i]
		i++
		v := args[i]
		switch f {
		case "--mode":
			mode = v
		case "--seed":
			seedHex = v
		case "--pubkey":
			pubHex = v
		case "--msg":
			msgHex = v
		case "--msg-text":
			msgText = v
		case "--sig":
			sigHex = v
		case "--secret":
			secretText = v
		case "--secret-hex":
			secretHex = v
		case "--secret-base32":
			secretB32 = v
		case "--alg":
			alg = v
		case "--time":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: invalid --time %q\n", v)
				return 2
			}
			timeUnix = n
		case "--period":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: invalid --period %q\n", v)
				return 2
			}
			periodSec = n
		case "--digits":
			n, err := strconv.Atoi(v)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: invalid --digits %q\n", v)
				return 2
			}
			digits = n
		case "--code":
			code = v
		case "--token":
			token = v
		case "--kid":
			kid = v
		case "--iss":
			iss = v
		case "--aud":
			aud = v
		case "--now":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: invalid --now %q\n", v)
				return 2
			}
			nowUnix = n
			hasNow = true
		case "--skew":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				fmt.Fprintf(stderr, "auth-gateway: invalid --skew %q\n", v)
				return 2
			}
			skewSec = n
		default:
			fmt.Fprintf(stderr, "auth-gateway: unknown crypto-vec flag %q\n", f)
			return 2
		}
	}

	resolveMsg := func() ([]byte, bool) {
		if msgHex != "" {
			b, err := binx.HexDecode(msgHex, true)
			if err != nil {
				return nil, false
			}
			return b, true
		}
		return []byte(msgText), true
	}

	switch mode {
	case "ed25519-sign":
		sb, err := binx.HexDecode(seedHex, true)
		if err != nil || len(sb) != 32 {
			fmt.Fprintln(stderr, "auth-gateway: invalid 32-byte --seed hex")
			return 2
		}
		msg, ok := resolveMsg()
		if !ok {
			fmt.Fprintln(stderr, "auth-gateway: invalid --msg hex")
			return 2
		}
		var seed [32]byte
		copy(seed[:], sb)
		kp := DeriveEd25519Keypair(seed)
		sig := Ed25519Sign(seed, msg)
		out := jsonx.ObjectVal()
		out.ObjSet("pubkey", jsonx.StringVal(binx.HexEncodeLower(kp.PubKey[:])))
		out.ObjSet("sig", jsonx.StringVal(binx.HexEncodeLower(sig[:])))
		fmt.Fprintln(stdout, string(mustJSONCompact(out)))
		return 0

	case "ed25519-verify":
		pb, err := binx.HexDecode(pubHex, true)
		if err != nil || len(pb) != 32 {
			fmt.Fprintln(stderr, "auth-gateway: invalid 32-byte --pubkey hex")
			return 2
		}
		sigb, err := binx.HexDecode(sigHex, true)
		if err != nil || len(sigb) != 64 {
			out := jsonx.ObjectVal()
			out.ObjSet("valid", jsonx.BoolVal(false))
			fmt.Fprintln(stdout, string(mustJSONCompact(out)))
			return 1
		}
		msg, ok := resolveMsg()
		if !ok {
			fmt.Fprintln(stderr, "auth-gateway: invalid --msg hex")
			return 2
		}
		var pub [32]byte
		var sig [64]byte
		copy(pub[:], pb)
		copy(sig[:], sigb)
		valid := Ed25519Verify(pub, msg, sig)
		out := jsonx.ObjectVal()
		out.ObjSet("valid", jsonx.BoolVal(valid))
		fmt.Fprintln(stdout, string(mustJSONCompact(out)))
		if !valid {
			return 1
		}
		return 0

	case "totp":
		var sec []byte
		switch {
		case secretHex != "":
			b, err := binx.HexDecode(secretHex, true)
			if err != nil {
				fmt.Fprintln(stderr, "auth-gateway: invalid --secret-hex")
				return 2
			}
			sec = b
		case secretB32 != "":
			b, err := binx.Base32Decode([]byte(strings.ToUpper(secretB32)), false, true, true)
			if err != nil {
				fmt.Fprintln(stderr, "auth-gateway: invalid --secret-base32")
				return 2
			}
			sec = b
		default:
			sec = []byte(secretText)
		}
		if len(sec) == 0 {
			fmt.Fprintln(stderr, "auth-gateway: totp requires secret")
			return 2
		}
		computed, err := ComputeTOTP(sec, timeUnix, periodSec, digits, alg)
		if err != nil {
			fmt.Fprintf(stderr, "auth-gateway: totp error: %v\n", err)
			return 2
		}
		out := jsonx.ObjectVal()
		out.ObjSet("code", jsonx.StringVal(computed))
		if code != "" {
			valid := computed == code
			out.ObjSet("valid", jsonx.BoolVal(valid))
			fmt.Fprintln(stdout, string(mustJSONCompact(out)))
			if !valid {
				return 1
			}
			return 0
		}
		fmt.Fprintln(stdout, string(mustJSONCompact(out)))
		return 0

	case "jwt-verify":
		if token == "" || alg == "" || kid == "" {
			fmt.Fprintln(stderr, "auth-gateway: jwt-verify requires --token, --alg, and --kid")
			return 2
		}
		kr := NewKeyring()
		ke := &KeyEntry{Kid: kid, PinnedAlg: alg, Active: true}
		switch alg {
		case "EdDSA":
			pb, err := binx.HexDecode(pubHex, true)
			if err != nil || len(pb) != 32 {
				fmt.Fprintln(stderr, "auth-gateway: jwt-verify EdDSA requires 32-byte --pubkey")
				return 2
			}
			copy(ke.PubKey[:], pb)
		case "HS256":
			if secretHex != "" {
				sb, err := binx.HexDecode(secretHex, true)
				if err != nil {
					fmt.Fprintln(stderr, "auth-gateway: invalid --secret-hex")
					return 2
				}
				ke.Secret = sb
			} else {
				ke.Secret = []byte(secretText)
			}
		default:
			fmt.Fprintf(stderr, "auth-gateway: unsupported --alg %q\n", alg)
			return 2
		}
		kr.AddKey(ke)
		if !hasNow {
			nowUnix = time.Now().Unix()
		}
		claims, err := VerifyJWT(token, kr, iss, aud, nowUnix, skewSec)
		out := jsonx.ObjectVal()
		if err != nil {
			out.ObjSet("valid", jsonx.BoolVal(false))
			out.ObjSet("error", jsonx.StringVal("unauthorized"))
			fmt.Fprintln(stdout, string(mustJSONCompact(out)))
			return 1
		}
		out.ObjSet("valid", jsonx.BoolVal(true))
		out.ObjSet("sub", jsonx.StringVal(claims.Subject))
		out.ObjSet("iss", jsonx.StringVal(claims.Issuer))
		out.ObjSet("aud", jsonx.StringVal(claims.Audience))
		fmt.Fprintln(stdout, string(mustJSONCompact(out)))
		return 0

	default:
		fmt.Fprintf(stderr, "auth-gateway: unknown crypto-vec mode %q\n", mode)
		return 2
	}
}
