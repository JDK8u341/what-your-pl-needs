package main

import (
	"bufio"
	"bytes"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bptreex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func writeOut(msg string) {
	_, _ = os.Stdout.WriteString(msg)
}

func parseToken(tok string) ([]byte, error) {
	if strings.HasPrefix(tok, "b64:") {
		return binx.Base64Decode([]byte(tok[4:]), false, false, false)
	}
	return []byte(tok), nil
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		writeErr("usage: bptree-store <put|get|delete|scan|batch|verify|stats> --db <FILE> [--pool-pages P]")
		os.Exit(2)
	}
	sub := args[0]
	switch sub {
	case "put", "get", "delete", "scan", "batch", "verify", "stats":
	default:
		writeErr("unknown subcommand: " + sub)
		os.Exit(2)
	}

	var dbPath, keyStr, valStr, startStr, endStr string
	poolPages := 64
	hasKey, hasVal, hasStart, hasEnd := false, false, false, false

	for i := 1; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "--") || i+1 >= len(args) {
			writeErr("invalid flag: " + flag)
			os.Exit(2)
		}
		val := args[i+1]
		i++
		switch flag {
		case "--db":
			dbPath = val
		case "--pool-pages":
			p, ok := coreio.ParseInt64(val)
			if !ok || p < 4 {
				writeErr("--pool-pages must be >= 4")
				os.Exit(2)
			}
			poolPages = int(p)
		case "--key":
			keyStr = val
			hasKey = true
		case "--val":
			valStr = val
			hasVal = true
		case "--start":
			startStr = val
			hasStart = true
		case "--end":
			endStr = val
			hasEnd = true
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	if dbPath == "" {
		writeErr("--db is required")
		os.Exit(2)
	}

	readOnly := sub == "verify" || sub == "stats" || sub == "get" || sub == "scan"
	if readOnly {
		if _, err := os.Stat(dbPath); err != nil {
			writeErr("open db: " + err.Error())
			os.Exit(1)
		}
	}

	db, err := bptreex.Open(dbPath, bptreex.Options{PoolPages: poolPages, ReadOnly: readOnly})
	if err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}

	exitCode := 0
	switch sub {
	case "put":
		if !hasKey || !hasVal {
			_ = db.Close()
			writeErr("put requires --key and --val")
			os.Exit(2)
		}
		if err := db.Put([]byte(keyStr), []byte(valStr)); err != nil {
			_ = db.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
	case "get":
		if !hasKey {
			_ = db.Close()
			writeErr("get requires --key")
			os.Exit(2)
		}
		v, err := db.Get([]byte(keyStr))
		if err != nil {
			_ = db.Close()
			if err == bptreex.ErrNotFound {
				writeErr("NOT_FOUND")
			} else {
				writeErr(err.Error())
			}
			os.Exit(1)
		}
		writeOut(string(v) + "\n")
	case "delete":
		if !hasKey {
			_ = db.Close()
			writeErr("delete requires --key")
			os.Exit(2)
		}
		if err := db.Delete([]byte(keyStr)); err != nil {
			_ = db.Close()
			if err == bptreex.ErrNotFound {
				writeErr("NOT_FOUND")
			} else {
				writeErr(err.Error())
			}
			os.Exit(1)
		}
	case "scan":
		if !hasStart || !hasEnd {
			_ = db.Close()
			writeErr("scan requires --start and --end")
			os.Exit(2)
		}
		entries, err := db.Scan([]byte(startStr), []byte(endStr))
		if err != nil {
			_ = db.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
		bw := coreio.NewBufWriter(os.Stdout)
		for _, e := range entries {
			_ = bw.WriteBytes(e.Key)
			_ = bw.WriteByte('\t')
			_ = bw.WriteBytes(e.Value)
			_ = bw.WriteByte('\n')
		}
		_ = bw.Flush()
	case "batch":
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		bw := coreio.NewBufWriter(os.Stdout)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			parts := strings.Fields(line)
			cmd := strings.ToUpper(parts[0])
			switch cmd {
			case "PUT", "PUT_STR":
				if len(parts) != 3 {
					_ = bw.Flush()
					_ = db.Close()
					writeErr("invalid PUT line")
					os.Exit(1)
				}
				var kb, vb []byte
				var perr error
				if cmd == "PUT" {
					kb, perr = parseToken(parts[1])
					if perr == nil {
						vb, perr = parseToken(parts[2])
					}
				} else {
					kb, vb = []byte(parts[1]), []byte(parts[2])
				}
				if perr != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(perr.Error())
					os.Exit(1)
				}
				if err := db.Put(kb, vb); err != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("OK\n")
			case "GET":
				if len(parts) != 2 {
					_ = bw.Flush()
					_ = db.Close()
					writeErr("invalid GET line")
					os.Exit(1)
				}
				kb, perr := parseToken(parts[1])
				if perr != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(perr.Error())
					os.Exit(1)
				}
				v, err := db.Get(kb)
				if err == bptreex.ErrNotFound {
					_ = bw.WriteString("MISS\n")
				} else if err != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(err.Error())
					os.Exit(1)
				} else {
					_ = bw.WriteString("VAL ")
					_ = bw.WriteBytes(v)
					_ = bw.WriteByte('\n')
				}
			case "DEL":
				if len(parts) != 2 {
					_ = bw.Flush()
					_ = db.Close()
					writeErr("invalid DEL line")
					os.Exit(1)
				}
				kb, perr := parseToken(parts[1])
				if perr != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(perr.Error())
					os.Exit(1)
				}
				err := db.Delete(kb)
				if err == bptreex.ErrNotFound {
					_ = bw.WriteString("MISS\n")
				} else if err != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(err.Error())
					os.Exit(1)
				} else {
					_ = bw.WriteString("OK\n")
				}
			case "SCAN":
				if len(parts) != 3 {
					_ = bw.Flush()
					_ = db.Close()
					writeErr("invalid SCAN line")
					os.Exit(1)
				}
				lo, perr := parseToken(parts[1])
				if perr == nil {
					var hi []byte
					hi, perr = parseToken(parts[2])
					if perr == nil {
						entries, serr := db.Scan(lo, hi)
						if serr != nil {
							_ = bw.Flush()
							_ = db.Close()
							writeErr(serr.Error())
							os.Exit(1)
						}
						_ = bw.WriteString("COUNT " + coreio.FormatIntDecimal(int64(len(entries))) + "\n")
						for _, e := range entries {
							_ = bw.WriteBytes(e.Key)
							_ = bw.WriteByte('\t')
							_ = bw.WriteBytes(e.Value)
							_ = bw.WriteByte('\n')
						}
					}
				}
				if perr != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(perr.Error())
					os.Exit(1)
				}
			case "SYNC":
				if err := db.Sync(); err != nil {
					_ = bw.Flush()
					_ = db.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("OK\n")
			default:
				_ = bw.Flush()
				_ = db.Close()
				writeErr("unknown batch command: " + cmd)
				os.Exit(1)
			}
		}
		if err := sc.Err(); err != nil {
			_ = bw.Flush()
			_ = db.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
		_ = bw.Flush()
	case "verify":
		rep, err := db.Verify()
		if err != nil || !rep.OK {
			_ = db.Close()
			if err != nil {
				writeErr(err.Error())
			} else {
				writeErr("verify failed")
			}
			os.Exit(1)
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("ok", jsonx.BoolVal(true))
		obj.ObjSet("height", jsonx.IntVal(int64(rep.Height)))
		obj.ObjSet("pages", jsonx.IntVal(int64(rep.Pages)))
		obj.ObjSet("free_pages", jsonx.IntVal(int64(rep.FreePages)))
		obj.ObjSet("keys", jsonx.IntVal(int64(rep.Keys)))
		out, _ := jsonx.EncodeCompact(obj)
		writeOut(string(bytes.TrimSpace(out)) + "\n")
	case "stats":
		st, err := db.Stats()
		if err != nil {
			_ = db.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("page_count", jsonx.IntVal(int64(st.PageCount)))
		obj.ObjSet("free_pages", jsonx.IntVal(int64(st.FreePages)))
		obj.ObjSet("height", jsonx.IntVal(int64(st.Height)))
		obj.ObjSet("key_count", jsonx.UintVal(st.KeyCount))
		obj.ObjSet("file_bytes", jsonx.IntVal(st.FileBytes))
		out, _ := jsonx.EncodeCompact(obj)
		writeOut(string(bytes.TrimSpace(out)) + "\n")
	}

	if err := db.Close(); err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}
	os.Exit(exitCode)
}
