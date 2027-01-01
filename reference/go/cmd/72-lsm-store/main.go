package main

import (
	"bufio"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/lsmx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func emitStatsJSON(st lsmx.Stats) string {
	obj := jsonx.ObjectVal()
	lvls := jsonx.ObjectVal()
	for i, cnt := range st.Levels {
		if cnt > 0 {
			lvls.ObjSet(coreio.FormatIntDecimal(int64(i)), jsonx.IntVal(int64(cnt)))
		}
	}
	obj.ObjSet("levels", lvls)
	obj.ObjSet("total_disk_bytes", jsonx.IntVal(st.TotalDiskBytes))
	obj.ObjSet("bloom_checks", jsonx.UintVal(st.BloomChecks))
	obj.ObjSet("bloom_false_positives", jsonx.UintVal(st.BloomFalsePositives))
	obj.ObjSet("sstable_data_reads", jsonx.UintVal(st.SSTableDataReads))
	raw, _ := jsonx.EncodeCompact(obj)
	return string(raw)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		writeErr("usage: lsm-store <put|get|delete|scan|compact|batch|stats> --dir <DIR>")
		os.Exit(2)
	}
	sub := args[0]
	switch sub {
	case "put", "get", "delete", "scan", "compact", "batch", "stats":
	default:
		writeErr("unknown subcommand: " + sub)
		os.Exit(2)
	}

	var dirPath, keyStr, valStr, startStr, endStr string
	hasKey, hasVal, hasStart, hasEnd := false, false, false, false
	opts := lsmx.Options{MemTableBytes: 65536, L0Trigger: 4, BloomBitsPerKey: 10}
	compactTargetLevel := -1

	for i := 1; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "--") || i+1 >= len(args) {
			writeErr("invalid flag: " + flag)
			os.Exit(2)
		}
		v := args[i+1]
		i++
		switch flag {
		case "--dir":
			dirPath = v
		case "--memtable-bytes":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 256 {
				writeErr("invalid --memtable-bytes")
				os.Exit(2)
			}
			opts.MemTableBytes = int(n)
		case "--l0-trigger":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 1 {
				writeErr("invalid --l0-trigger")
				os.Exit(2)
			}
			opts.L0Trigger = int(n)
		case "--bloom-bits-per-key":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 4 {
				writeErr("invalid --bloom-bits-per-key")
				os.Exit(2)
			}
			opts.BloomBitsPerKey = int(n)
		case "--level":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 0 {
				writeErr("invalid --level")
				os.Exit(2)
			}
			compactTargetLevel = int(n)
		case "--key":
			keyStr = v
			hasKey = true
		case "--val":
			valStr = v
			hasVal = true
		case "--start":
			startStr = v
			hasStart = true
		case "--end":
			endStr = v
			hasEnd = true
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	if dirPath == "" {
		writeErr("--dir is required")
		os.Exit(2)
	}

	eng, err := lsmx.Open(dirPath, opts)
	if err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}

	switch sub {
	case "put":
		if !hasKey || !hasVal {
			_ = eng.Close()
			writeErr("put requires --key and --val")
			os.Exit(2)
		}
		if err := eng.Put([]byte(keyStr), []byte(valStr), true); err != nil {
			_ = eng.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
	case "get":
		if !hasKey {
			_ = eng.Close()
			writeErr("get requires --key")
			os.Exit(2)
		}
		v, err := eng.Get([]byte(keyStr))
		if err != nil {
			_ = eng.Close()
			if err == lsmx.ErrNotFound {
				writeErr("NOT_FOUND")
			} else {
				writeErr(err.Error())
			}
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(string(v) + "\n")
	case "delete":
		if !hasKey {
			_ = eng.Close()
			writeErr("delete requires --key")
			os.Exit(2)
		}
		if err := eng.Delete([]byte(keyStr), true); err != nil {
			_ = eng.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
	case "scan":
		if !hasStart || !hasEnd {
			_ = eng.Close()
			writeErr("scan requires --start and --end")
			os.Exit(2)
		}
		ents, err := eng.Scan([]byte(startStr), []byte(endStr))
		if err != nil {
			_ = eng.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
		bw := coreio.NewBufWriter(os.Stdout)
		for _, e := range ents {
			_ = bw.WriteBytes(e.Key)
			_ = bw.WriteByte('\t')
			_ = bw.WriteBytes(e.Value)
			_ = bw.WriteByte('\n')
		}
		_ = bw.Flush()
	case "compact":
		if compactTargetLevel >= 0 {
			err = eng.CompactLevel(compactTargetLevel)
		} else {
			err = eng.Compact()
		}
		if err != nil {
			_ = eng.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
	case "stats":
		st, err := eng.Stats()
		if err != nil {
			_ = eng.Close()
			writeErr(err.Error())
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(emitStatsJSON(st) + "\n")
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
			case "PUT":
				if len(parts) != 3 {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr("invalid PUT")
					os.Exit(1)
				}
				if err := eng.Put([]byte(parts[1]), []byte(parts[2]), false); err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("OK\n")
			case "GET":
				if len(parts) != 2 {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr("invalid GET")
					os.Exit(1)
				}
				v, err := eng.Get([]byte(parts[1]))
				if err == lsmx.ErrNotFound {
					_ = bw.WriteString("MISS\n")
				} else if err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				} else {
					_ = bw.WriteString("VAL " + string(v) + "\n")
				}
			case "DEL":
				if len(parts) != 2 {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr("invalid DEL")
					os.Exit(1)
				}
				if err := eng.Delete([]byte(parts[1]), false); err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("OK\n")
			case "SCAN":
				if len(parts) != 3 {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr("invalid SCAN")
					os.Exit(1)
				}
				ents, err := eng.Scan([]byte(parts[1]), []byte(parts[2]))
				if err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("COUNT " + coreio.FormatIntDecimal(int64(len(ents))) + "\n")
				for _, e := range ents {
					_ = bw.WriteBytes(e.Key)
					_ = bw.WriteByte('\t')
					_ = bw.WriteBytes(e.Value)
					_ = bw.WriteByte('\n')
				}
			case "COMPACT":
				if err := eng.Compact(); err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("OK\n")
			case "COMPACT_LEVEL":
				if len(parts) != 2 {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr("invalid COMPACT_LEVEL")
					os.Exit(1)
				}
				lvl, ok := coreio.ParseInt64(parts[1])
				if !ok {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr("invalid level")
					os.Exit(1)
				}
				if err := eng.CompactLevel(int(lvl)); err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString("OK\n")
			case "STATS":
				st, err := eng.Stats()
				if err != nil {
					_ = bw.Flush()
					_ = eng.Close()
					writeErr(err.Error())
					os.Exit(1)
				}
				_ = bw.WriteString(emitStatsJSON(st) + "\n")
			default:
				_ = bw.Flush()
				_ = eng.Close()
				writeErr("unknown batch command: " + cmd)
				os.Exit(1)
			}
			_ = bw.Flush()
		}
	}

	if err := eng.Close(); err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}
}
