package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sheetx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "reactive-sheet",
		Description: "Incremental reactive spreadsheet and formula engine",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "eval",
				Flags: []clispec.FlagSpec{
					{Name: "csv", Type: "string", HasDefault: true, Default: jsonx.StringVal("")},
					{Name: "workbook", Type: "string", HasDefault: true, Default: jsonx.StringVal("")},
					{Name: "edits", Type: "string", HasDefault: true, Default: jsonx.StringVal("")},
				},
			},
			{
				Name: "stream",
				Positionals: []clispec.PositionalSpec{
					{Name: "file", Type: "string", Required: false},
				},
			},
		},
	}
}

func editValToRaw(v *jsonx.Value) (string, error) {
	if v == nil || v.Kind == jsonx.KindNull {
		return "", nil
	}
	switch v.Kind {
	case jsonx.KindNumber:
		return v.NumRaw, nil
	case jsonx.KindString:
		return v.Str, nil
	case jsonx.KindBool:
		if v.Bool {
			return "TRUE", nil
		}
		return "FALSE", nil
	default:
		return "", fmt.Errorf("unsupported edit value kind")
	}
}

func applyJSONCmd(wb *sheetx.Workbook, obj *jsonx.Value) (snap *jsonx.Value, emit bool, err error) {
	if obj == nil || obj.Kind != jsonx.KindObject {
		return nil, false, fmt.Errorf("command must be JSON object")
	}
	opV, ok := obj.ObjGet("op")
	if !ok || opV.Kind != jsonx.KindString {
		return nil, false, fmt.Errorf("command missing string 'op'")
	}
	switch opV.Str {
	case "set":
		cellV, ok := obj.ObjGet("cell")
		if !ok || cellV.Kind != jsonx.KindString {
			return nil, false, fmt.Errorf("set missing 'cell'")
		}
		valV, _ := obj.ObjGet("value")
		raw, err := editValToRaw(valV)
		if err != nil {
			return nil, false, err
		}
		if _, err := wb.SetCell(cellV.Str, raw); err != nil {
			return nil, false, err
		}
		return nil, false, nil

	case "clear":
		cellV, ok := obj.ObjGet("cell")
		if !ok || cellV.Kind != jsonx.KindString {
			return nil, false, fmt.Errorf("clear missing 'cell'")
		}
		if _, err := wb.ClearCell(cellV.Str); err != nil {
			return nil, false, err
		}
		return nil, false, nil

	case "snapshot":
		cellsV, ok := obj.ObjGet("cells")
		if !ok || cellsV.Kind != jsonx.KindArray {
			return nil, false, fmt.Errorf("snapshot missing 'cells' array")
		}
		cells := make([]string, 0, len(cellsV.Arr))
		for _, item := range cellsV.Arr {
			if item.Kind != jsonx.KindString {
				return nil, false, fmt.Errorf("snapshot cell ref must be string")
			}
			cells = append(cells, item.Str)
		}
		res := jsonx.ObjectVal()
		res.ObjSet("cells", wb.Snapshot(cells))
		return res, true, nil

	case "metrics":
		finalR, cutoffs, evals := wb.TotalMetrics()
		res := jsonx.ObjectVal()
		res.ObjSet("final_recalc_count", jsonx.IntVal(int64(finalR)))
		res.ObjSet("early_cutoffs", jsonx.IntVal(int64(cutoffs)))
		res.ObjSet("eval_calls", jsonx.IntVal(int64(evals)))
		return res, true, nil

	default:
		return nil, false, fmt.Errorf("unknown op %q", opV.Str)
	}
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK || len(out.Command) < 2 {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "reactive-sheet: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "reactive-sheet: missing subcommand (eval|stream)")
		}
		return 2
	}

	wb := sheetx.NewWorkbook()

	switch out.Command[len(out.Command)-1] {
	case "eval":
		csvV, _ := out.Flags.Get("csv")
		wbV, _ := out.Flags.Get("workbook")
		editsV, _ := out.Flags.Get("edits")

		if csvV.Str == "" && wbV.Str == "" {
			fmt.Fprintln(os.Stderr, "reactive-sheet: eval requires --csv or --workbook")
			return 2
		}
		if csvV.Str != "" {
			f, err := os.Open(csvV.Str)
			if err != nil {
				fmt.Fprintf(os.Stderr, "reactive-sheet: open csv %q: %v\n", csvV.Str, err)
				return 1
			}
			err = wb.LoadCSV(coreio.NewBufReader(f))
			_ = f.Close()
			if err != nil {
				fmt.Fprintf(os.Stderr, "reactive-sheet: load csv: %v\n", err)
				return 1
			}
		} else if wbV.Str != "" {
			raw, err := os.ReadFile(wbV.Str)
			if err != nil {
				fmt.Fprintf(os.Stderr, "reactive-sheet: read workbook %q: %v\n", wbV.Str, err)
				return 1
			}
			if err := wb.LoadJSON(raw); err != nil {
				fmt.Fprintf(os.Stderr, "reactive-sheet: load workbook: %v\n", err)
				return 1
			}
		}

		snapshots := make([]*jsonx.Value, 0)
		if editsV.Str != "" {
			rawEdits, err := os.ReadFile(editsV.Str)
			if err != nil {
				fmt.Fprintf(os.Stderr, "reactive-sheet: read edits %q: %v\n", editsV.Str, err)
				return 1
			}
			ev, err := jsonx.Parse(rawEdits, jsonx.DefaultMaxDepth)
			if err != nil || ev == nil || ev.Kind != jsonx.KindArray {
				fmt.Fprintf(os.Stderr, "reactive-sheet: edits must be JSON array\n")
				return 1
			}
			for _, cmdObj := range ev.Arr {
				snap, emit, err := applyJSONCmd(wb, cmdObj)
				if err != nil {
					fmt.Fprintf(os.Stderr, "reactive-sheet: edit error: %v\n", err)
					return 1
				}
				if emit {
					snapshots = append(snapshots, snap)
				}
			}
		}

		finalR, cutoffs, evals := wb.TotalMetrics()
		res := jsonx.ObjectVal()
		res.ObjSet("snapshots", jsonx.ArrayVal(snapshots))
		res.ObjSet("final_recalc_count", jsonx.IntVal(int64(finalR)))
		res.ObjSet("early_cutoffs", jsonx.IntVal(int64(cutoffs)))
		res.ObjSet("eval_calls", jsonx.IntVal(int64(evals)))
		b, err := jsonx.EncodeCanonicalJCS(res)
		if err != nil {
			fmt.Fprintf(os.Stderr, "reactive-sheet: %v\n", err)
			return 1
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
		return 0

	case "stream":
		var r io.Reader = os.Stdin
		if fv, ok := out.Positionals.Get("file"); ok && fv.Str != "" && fv.Str != "-" {
			f, err := os.Open(fv.Str)
			if err != nil {
				fmt.Fprintf(os.Stderr, "reactive-sheet: open %q: %v\n", fv.Str, err)
				return 1
			}
			defer f.Close()
			r = f
		}
		br := coreio.NewBufReader(r)
		for {
			line, err := br.ReadLine()
			if err != nil && err != io.EOF {
				fmt.Fprintf(os.Stderr, "reactive-sheet: read stream: %v\n", err)
				return 1
			}
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				obj, jerr := jsonx.Parse([]byte(trimmed), jsonx.DefaultMaxDepth)
				if jerr != nil {
					fmt.Fprintf(os.Stderr, "reactive-sheet: invalid JSON line: %v\n", jerr)
					return 1
				}
				snap, emit, cerr := applyJSONCmd(wb, obj)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "reactive-sheet: %v\n", cerr)
					return 1
				}
				if emit {
					b, _ := jsonx.EncodeCanonicalJCS(snap)
					_, _ = os.Stdout.Write(append(b, '\n'))
				}
			}
			if err == io.EOF {
				break
			}
		}
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
