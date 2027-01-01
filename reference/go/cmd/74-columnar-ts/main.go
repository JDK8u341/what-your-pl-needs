package main

import (
	"bufio"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/colx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		writeErr("usage: columnar-ts <ingest|export|query|stats> [FLAGS]")
		os.Exit(2)
	}
	sub := args[0]
	switch sub {
	case "ingest", "export", "query", "stats":
	default:
		writeErr("unknown subcommand: " + sub)
		os.Exit(2)
	}

	var inputPath, formatStr, schemaPath, outPath, filePath, specPath string
	rgRows := 8192

	for i := 1; i < len(args); i++ {
		flag := args[i]
		if !strings.HasPrefix(flag, "--") || i+1 >= len(args) {
			writeErr("invalid flag: " + flag)
			os.Exit(2)
		}
		v := args[i+1]
		i++
		switch flag {
		case "--input":
			inputPath = v
		case "--format":
			formatStr = v
		case "--schema":
			schemaPath = v
		case "--out":
			outPath = v
		case "--row-group-rows":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 1 {
				writeErr("invalid --row-group-rows")
				os.Exit(2)
			}
			rgRows = int(n)
		case "--file":
			filePath = v
		case "--spec":
			specPath = v
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	switch sub {
	case "ingest":
		if inputPath == "" || schemaPath == "" || outPath == "" {
			writeErr("ingest requires --input, --schema, and --out")
			os.Exit(2)
		}
		if formatStr == "" {
			formatStr = "csv"
		}
		if formatStr != "csv" && formatStr != "jsonl" {
			writeErr("invalid --format: " + formatStr)
			os.Exit(2)
		}
		sRaw, err := os.ReadFile(schemaPath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		schema, err := colx.ParseSchemaJSON(sRaw)
		if err != nil {
			writeErr(err.Error())
			os.Exit(2)
		}
		f, err := os.Open(inputPath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer f.Close()

		if formatStr == "csv" {
			if err := colx.IngestCSV(f, schema, outPath, rgRows); err != nil {
				writeErr(err.Error())
				os.Exit(1)
			}
		} else {
			if err := ingestJSONL(f, schema, outPath, rgRows); err != nil {
				writeErr(err.Error())
				os.Exit(1)
			}
		}

	case "export":
		if filePath == "" {
			writeErr("export requires --file")
			os.Exit(2)
		}
		if formatStr == "" {
			formatStr = "jsonl"
		}
		if formatStr != "jsonl" && formatStr != "csv" {
			writeErr("invalid --format")
			os.Exit(2)
		}
		rd, err := colx.OpenReader(filePath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer rd.Close()
		bw := coreio.NewBufWriter(os.Stdout)
		if formatStr == "csv" {
			for i, cs := range rd.Schema {
				if i > 0 {
					_ = bw.WriteByte(',')
				}
				_ = bw.WriteString(cs.Name)
			}
			_ = bw.WriteByte('\n')
		}
		for rgIdx, rg := range rd.RowGroups {
			cols := make([]colx.ColumnValues, len(rd.Schema))
			cursors := make([]int, len(rd.Schema))
			for ci := range rd.Schema {
				cv, err := rd.ReadColumnChunk(rgIdx, ci)
				if err != nil {
					_ = bw.Flush()
					writeErr(err.Error())
					os.Exit(1)
				}
				cols[ci] = cv
			}
			for row := 0; row < int(rg.RowCount); row++ {
				if formatStr == "csv" {
					for ci, cs := range rd.Schema {
						if ci > 0 {
							_ = bw.WriteByte(',')
						}
						if cols[ci].IsNull[row] {
							_ = bw.WriteString("null")
							continue
						}
						vi := cursors[ci]
						cursors[ci]++
						switch cs.Type {
						case colx.TypeTimestamp, colx.TypeInt64:
							_ = bw.WriteString(coreio.FormatIntDecimal(cols[ci].I64Vals[vi]))
						case colx.TypeFloat64:
							_ = bw.WriteString(strconv.FormatFloat(cols[ci].F64Vals[vi], 'g', -1, 64))
						case colx.TypeString:
							_ = bw.WriteString(cols[ci].StrVals[vi])
						}
					}
					_ = bw.WriteByte('\n')
				} else {
					obj := jsonx.ObjectVal()
					for ci, cs := range rd.Schema {
						if cols[ci].IsNull[row] {
							obj.ObjSet(cs.Name, jsonx.Null())
							continue
						}
						vi := cursors[ci]
						cursors[ci]++
						switch cs.Type {
						case colx.TypeTimestamp, colx.TypeInt64:
							obj.ObjSet(cs.Name, jsonx.IntVal(cols[ci].I64Vals[vi]))
						case colx.TypeFloat64:
							f := cols[ci].F64Vals[vi]
							if math.IsNaN(f) || math.IsInf(f, 0) {
								obj.ObjSet(cs.Name, jsonx.StringVal(strconv.FormatFloat(f, 'g', -1, 64)))
							} else if f == 0 && math.Signbit(f) {
								obj.ObjSet(cs.Name, jsonx.NumberRaw("-0.0"))
							} else {
								obj.ObjSet(cs.Name, jsonx.FloatVal(f))
							}
						case colx.TypeString:
							obj.ObjSet(cs.Name, jsonx.StringVal(cols[ci].StrVals[vi]))
						}
					}
					raw, _ := jsonx.EncodeCompact(obj)
					_ = bw.WriteBytes(raw)
					_ = bw.WriteByte('\n')
				}
			}
		}
		_ = bw.Flush()

	case "query":
		if filePath == "" || specPath == "" {
			writeErr("query requires --file and --spec")
			os.Exit(2)
		}
		specRaw, err := os.ReadFile(specPath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		qs, err := colx.ParseQuerySpec(specRaw)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		rd, err := colx.OpenReader(filePath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer rd.Close()
		res, err := rd.ExecuteQuery(qs)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("row_groups_total", jsonx.IntVal(int64(res.RowGroupsTotal)))
		obj.ObjSet("row_groups_scanned", jsonx.IntVal(int64(res.RowGroupsScanned)))
		obj.ObjSet("rows", jsonx.ArrayVal(res.Rows))
		out, _ := jsonx.EncodeCompact(obj)
		_, _ = os.Stdout.WriteString(string(out) + "\n")

	case "stats":
		if filePath == "" {
			writeErr("stats requires --file")
			os.Exit(2)
		}
		rd, err := colx.OpenReader(filePath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer rd.Close()
		st := rd.Stats()
		obj := jsonx.ObjectVal()
		obj.ObjSet("row_groups", jsonx.IntVal(int64(st.RowGroups)))
		obj.ObjSet("total_rows", jsonx.UintVal(st.TotalRows))
		obj.ObjSet("file_bytes", jsonx.IntVal(st.FileBytes))
		colsObj := jsonx.ObjectVal()
		for i, cs := range rd.Schema {
			colsObj.ObjSet(cs.Name, jsonx.UintVal(st.ColBytes[i]))
		}
		obj.ObjSet("columns", colsObj)
		out, _ := jsonx.EncodeCompact(obj)
		_, _ = os.Stdout.WriteString(string(out) + "\n")
	}
}

func ingestJSONL(f *os.File, schema colx.Schema, outPath string, rgRows int) error {
	w, err := colx.NewWriter(outPath, schema, rgRows)
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	rowBuf := make([]colx.Cell, len(schema))
	for sc.Scan() {
		trimmed := strings.TrimSpace(sc.Text())
		if trimmed == "" {
			continue
		}
		v, err := jsonx.Parse([]byte(trimmed), 32)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.Close()
			return os.ErrInvalid
		}
		for i, cs := range schema {
			fv, ok := v.ObjGet(cs.Name)
			if !ok || fv.Kind == jsonx.KindNull {
				rowBuf[i] = colx.Cell{IsNull: true}
				continue
			}
			switch cs.Type {
			case colx.TypeTimestamp, colx.TypeInt64:
				n, okI := coreio.ParseInt64(fv.NumRaw)
				if !okI {
					_ = w.Close()
					return os.ErrInvalid
				}
				rowBuf[i] = colx.Cell{I64: n}
			case colx.TypeFloat64:
				if fv.Kind == jsonx.KindString {
					fl, ferr := strconv.ParseFloat(fv.Str, 64)
					if ferr != nil {
						_ = w.Close()
						return ferr
					}
					rowBuf[i] = colx.Cell{F64: fl}
				} else {
					fl, ferr := strconv.ParseFloat(fv.NumRaw, 64)
					if ferr != nil {
						_ = w.Close()
						return ferr
					}
					rowBuf[i] = colx.Cell{F64: fl}
				}
			case colx.TypeString:
				rowBuf[i] = colx.Cell{Str: fv.Str}
			}
		}
		if err := w.AddRow(rowBuf); err != nil {
			_ = w.Close()
			return err
		}
	}
	if err := sc.Err(); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}
