package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bigintx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("bigint-mod: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("bigint-mod: " + msg + "\n"))
	os.Exit(1)
}

func splitFields(s string) []string {
	var out []string
	i := 0
	n := len(s)
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		out = append(out, s[start:i])
	}
	return out
}

func formatInt(v *bigintx.BigInt, hex bool) string {
	if hex {
		return v.HexString()
	}
	return v.String()
}

func evalLine(line string, hex bool) (string, bool) {
	fields := splitFields(line)
	if len(fields) == 0 || fields[0][0] == '#' {
		return "", false
	}
	op := fields[0]
	switch op {
	case "add", "sub", "mul", "divmod", "tdivmod", "gcd", "egcd", "modinv":
		if len(fields) != 3 {
			runError(op + " expects exactly 2 arguments")
		}
		a, err := bigintx.Parse(fields[1])
		if err != nil {
			runError(err.Error())
		}
		b, err := bigintx.Parse(fields[2])
		if err != nil {
			runError(err.Error())
		}
		switch op {
		case "add":
			return formatInt(bigintx.Add(a, b), hex), true
		case "sub":
			return formatInt(bigintx.Sub(a, b), hex), true
		case "mul":
			return formatInt(bigintx.Mul(a, b), hex), true
		case "divmod":
			q, r, derr := bigintx.DivMod(a, b)
			if derr != nil {
				runError(derr.Error())
			}
			return formatInt(q, hex) + " " + formatInt(r, hex), true
		case "tdivmod":
			q, r, derr := bigintx.TDivMod(a, b)
			if derr != nil {
				runError(derr.Error())
			}
			return formatInt(q, hex) + " " + formatInt(r, hex), true
		case "gcd":
			return formatInt(bigintx.GCD(a, b), hex), true
		case "egcd":
			g, x, y := bigintx.ExtGCD(a, b)
			return formatInt(g, hex) + " " + formatInt(x, hex) + " " + formatInt(y, hex), true
		case "modinv":
			inv, ierr := bigintx.ModInv(a, b)
			if ierr != nil {
				runError(ierr.Error())
			}
			return formatInt(inv, hex), true
		}

	case "powmod":
		if len(fields) != 4 {
			runError("powmod expects exactly 3 arguments")
		}
		a, err := bigintx.Parse(fields[1])
		if err != nil {
			runError(err.Error())
		}
		e, err := bigintx.Parse(fields[2])
		if err != nil {
			runError(err.Error())
		}
		m, err := bigintx.Parse(fields[3])
		if err != nil {
			runError(err.Error())
		}
		res, perr := bigintx.PowMod(a, e, m)
		if perr != nil {
			runError(perr.Error())
		}
		return formatInt(res, hex), true

	case "rat":
		if len(fields) != 4 {
			runError("rat expects <add|sub|mul|div> <R1> <R2>")
		}
		r1, err := bigintx.ParseRat(fields[2])
		if err != nil {
			runError(err.Error())
		}
		r2, err := bigintx.ParseRat(fields[3])
		if err != nil {
			runError(err.Error())
		}
		var out *bigintx.Rat
		switch fields[1] {
		case "add":
			out, err = bigintx.RatAdd(r1, r2)
		case "sub":
			out, err = bigintx.RatSub(r1, r2)
		case "mul":
			out, err = bigintx.RatMul(r1, r2)
		case "div":
			out, err = bigintx.RatDiv(r1, r2)
		default:
			runError("unknown rat op: " + fields[1])
		}
		if err != nil {
			runError(err.Error())
		}
		return out.Format(hex), true

	default:
		runError("unknown command: " + op)
	}
	return "", false
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (eval)")
	}
	if args[0] != "eval" {
		usageError("unknown subcommand: " + args[0])
	}

	hexOut := false
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch arg {
			case "--hex":
				hexOut = true
			default:
				usageError("unknown flag for eval: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	var f *os.File
	if !hasFile || filePath == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(filePath)
		if err != nil {
			runError(filePath + ": " + err.Error())
		}
		defer opened.Close()
		f = opened
	}

	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	var lineBuf []byte
	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = raw
		stripped := coreio.StripEOLString(string(raw))
		if res, emitted := evalLine(stripped, hexOut); emitted {
			if err := bw.WriteString(res); err != nil {
				runError(err.Error())
			}
			if err := bw.WriteByte('\n'); err != nil {
				runError(err.Error())
			}
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}
