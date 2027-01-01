package main

import (
	"io"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/csvx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sqlx"
)

func init() {
	_ = csvx.Reader{}
}

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		writeErr("usage: minisql <exec|explain> --db <DB_DIR> [FLAGS]")
		os.Exit(2)
	}
	sub := args[0]
	if sub != "exec" && sub != "explain" {
		writeErr("unknown subcommand: " + sub)
		os.Exit(2)
	}

	var dbDir, filePath, sqlArg string
	format := "json"

	for i := 1; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "--") || i+1 >= len(args) {
			writeErr("invalid flag: " + flag)
			os.Exit(2)
		}
		v := args[i+1]
		i++
		switch flag {
		case "--db":
			dbDir = v
		case "--file":
			filePath = v
		case "--format":
			format = v
		case "--sql":
			sqlArg = v
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	if dbDir == "" {
		writeErr("--db is required")
		os.Exit(2)
	}
	if format != "json" && format != "table" && format != "slt" {
		writeErr("invalid --format: " + format)
		os.Exit(2)
	}

	cat, err := sqlx.OpenCatalog(dbDir)
	if err != nil {
		writeErr(err.Error())
		os.Exit(1)
	}
	defer cat.Close()
	ex := sqlx.NewExecutor(cat)

	switch sub {
	case "explain":
		if sqlArg == "" {
			writeErr("explain requires --sql")
			os.Exit(2)
		}
		planStr, err := ex.Explain(sqlArg)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(planStr)

	case "exec":
		var sqlSrc string
		if filePath != "" {
			raw, err := os.ReadFile(filePath)
			if err != nil {
				writeErr(err.Error())
				os.Exit(1)
			}
			sqlSrc = string(raw)
		} else if sqlArg != "" {
			sqlSrc = sqlArg
		} else {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				writeErr(err.Error())
				os.Exit(1)
			}
			sqlSrc = string(raw)
		}

		results, err := ex.ExecuteAll(sqlSrc)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		if err := cat.Sync(); err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}

		bw := coreio.NewBufWriter(os.Stdout)
		switch format {
		case "json":
			arr := make([]*jsonx.Value, 0, len(results))
			for _, qr := range results {
				obj := jsonx.ObjectVal()
				if qr.IsQuery {
					cols := make([]*jsonx.Value, len(qr.Columns))
					for i, cn := range qr.Columns {
						cols[i] = jsonx.StringVal(cn)
					}
					rows := make([]*jsonx.Value, len(qr.Rows))
					for i, r := range qr.Rows {
						vals := make([]*jsonx.Value, len(r))
						for j, v := range r {
							vals[j] = v.ToJSONValue()
						}
						rows[i] = jsonx.ArrayVal(vals)
					}
					obj.ObjSet("columns", jsonx.ArrayVal(cols))
					obj.ObjSet("rows", jsonx.ArrayVal(rows))
				} else {
					obj.ObjSet("affected", jsonx.IntVal(qr.Affected))
				}
				arr = append(arr, obj)
			}
			raw, _ := jsonx.EncodeCompact(jsonx.ArrayVal(arr))
			_ = bw.WriteBytes(raw)
			_ = bw.WriteByte('\n')

		case "slt":
			for _, qr := range results {
				if !qr.IsQuery {
					continue
				}
				for _, r := range qr.Rows {
					for i, v := range r {
						if i > 0 {
							_ = bw.WriteByte('\t')
						}
						_ = bw.WriteString(v.FormatSLT())
					}
					_ = bw.WriteByte('\n')
				}
			}

		case "table":
			for _, qr := range results {
				if !qr.IsQuery {
					continue
				}
				_ = bw.WriteString(strings.Join(qr.Columns, "\t") + "\n")
				for _, r := range qr.Rows {
					for i, v := range r {
						if i > 0 {
							_ = bw.WriteByte('\t')
						}
						_ = bw.WriteString(v.FormatSLT())
					}
					_ = bw.WriteByte('\n')
				}
			}
		}
		_ = bw.Flush()
	}
}
