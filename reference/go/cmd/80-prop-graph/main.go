package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pgraphx"
)

func fatalUsage(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}

func fatalErr(err error) {
	fmt.Fprintln(os.Stderr, err.Error())
	os.Exit(1)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fatalUsage("usage: 80-prop-graph <import|crud|query|shortest-path|scc> --db <dir> [flags]")
	}
	sub := args[0]
	rest := args[1:]

	dbDir := ""
	nodesFile := ""
	edgesFile := ""
	format := "json"
	cypherQ := ""
	fromID := ""
	toID := ""
	weightProp := "weight"
	edgeType := ""
	verbose := false

	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "--db":
			if i+1 >= len(rest) {
				fatalUsage("missing --db")
			}
			dbDir = rest[i+1]
			i++
		case "--nodes":
			if i+1 >= len(rest) {
				fatalUsage("missing --nodes")
			}
			nodesFile = rest[i+1]
			i++
		case "--edges":
			if i+1 >= len(rest) {
				fatalUsage("missing --edges")
			}
			edgesFile = rest[i+1]
			i++
		case "--format":
			if i+1 >= len(rest) {
				fatalUsage("missing --format")
			}
			format = rest[i+1]
			i++
		case "--q":
			if i+1 >= len(rest) {
				fatalUsage("missing --q")
			}
			cypherQ = rest[i+1]
			i++
		case "--from":
			if i+1 >= len(rest) {
				fatalUsage("missing --from")
			}
			fromID = rest[i+1]
			i++
		case "--to":
			if i+1 >= len(rest) {
				fatalUsage("missing --to")
			}
			toID = rest[i+1]
			i++
		case "--weight-prop":
			if i+1 >= len(rest) {
				fatalUsage("missing --weight-prop")
			}
			weightProp = rest[i+1]
			i++
		case "--edge-type":
			if i+1 >= len(rest) {
				fatalUsage("missing --edge-type")
			}
			edgeType = rest[i+1]
			i++
		case "--verbose":
			verbose = true
		default:
			fatalUsage("unknown flag: " + rest[i])
		}
	}

	if dbDir == "" {
		fatalUsage("--db is required")
	}

	switch sub {
	case "import":
		if nodesFile == "" || edgesFile == "" || (format != "json" && format != "csv") {
			fatalUsage("usage: import --db <dir> --nodes <file> --edges <file> [--format json|csv]")
		}
		db, err := pgraphx.Open(dbDir)
		if err != nil {
			fatalErr(err)
		}
		defer db.Close()
		nc, ec, err := db.Import(nodesFile, edgesFile, format)
		if err != nil {
			fatalErr(err)
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("nodes", jsonx.IntVal(int64(nc)))
		obj.ObjSet("edges", jsonx.IntVal(int64(ec)))
		b, _ := jsonx.EncodeCompact(obj)
		fmt.Println(string(b))

	case "crud":
		db, err := pgraphx.Open(dbDir)
		if err != nil {
			fatalErr(err)
		}
		defer db.Close()
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			v, err := jsonx.Parse([]byte(line), 16)
			if err != nil || v.Kind != jsonx.KindObject {
				fatalErr(fmt.Errorf("invalid CRUD JSON line"))
			}
			opV, ok := v.ObjGet("op")
			if !ok {
				opV, ok = v.ObjGet("action")
			}
			if !ok || opV.Kind != jsonx.KindString {
				fatalErr(fmt.Errorf("missing CRUD op"))
			}
			out := jsonx.ObjectVal()
			switch opV.Str {
			case "add_node":
				idV, _ := v.ObjGet("id")
				if idV == nil || idV.Kind != jsonx.KindString {
					fatalErr(fmt.Errorf("add_node missing id"))
				}
				var labels []string
				if lv, ok := v.ObjGet("labels"); ok && lv.Kind == jsonx.KindArray {
					for _, x := range lv.Arr {
						if x.Kind == jsonx.KindString {
							labels = append(labels, x.Str)
						}
					}
				}
				pv, _ := v.ObjGet("props")
				nid, err := db.AddNode(idV.Str, labels, pv)
				if err != nil {
					out.ObjSet("ok", jsonx.BoolVal(false))
					out.ObjSet("error", jsonx.StringVal(err.Error()))
				} else {
					out.ObjSet("ok", jsonx.BoolVal(true))
					out.ObjSet("nid", jsonx.IntVal(int64(nid)))
				}
			case "update_node":
				idV, _ := v.ObjGet("id")
				if idV == nil || idV.Kind != jsonx.KindString {
					fatalErr(fmt.Errorf("update_node missing id"))
				}
				var labels []string
				lv, hasL := v.ObjGet("labels")
				if hasL && lv.Kind == jsonx.KindArray {
					for _, x := range lv.Arr {
						if x.Kind == jsonx.KindString {
							labels = append(labels, x.Str)
						}
					}
				}
				pv, hasP := v.ObjGet("props")
				if err := db.UpdateNode(idV.Str, labels, hasL, pv, hasP); err != nil {
					out.ObjSet("ok", jsonx.BoolVal(false))
					out.ObjSet("error", jsonx.StringVal(err.Error()))
				} else {
					out.ObjSet("ok", jsonx.BoolVal(true))
				}
			case "delete_node":
				idV, _ := v.ObjGet("id")
				if idV == nil || idV.Kind != jsonx.KindString {
					fatalErr(fmt.Errorf("delete_node missing id"))
				}
				if err := db.DeleteNode(idV.Str); err != nil {
					out.ObjSet("ok", jsonx.BoolVal(false))
					out.ObjSet("error", jsonx.StringVal(err.Error()))
				} else {
					out.ObjSet("ok", jsonx.BoolVal(true))
				}
			case "add_edge":
				fv, _ := v.ObjGet("from")
				tv, _ := v.ObjGet("to")
				tyv, _ := v.ObjGet("type")
				if fv == nil || tv == nil || tyv == nil {
					fatalErr(fmt.Errorf("add_edge missing from/to/type"))
				}
				pv, _ := v.ObjGet("props")
				if err := db.AddEdge(fv.Str, tv.Str, tyv.Str, pv); err != nil {
					out.ObjSet("ok", jsonx.BoolVal(false))
					out.ObjSet("error", jsonx.StringVal(err.Error()))
				} else {
					out.ObjSet("ok", jsonx.BoolVal(true))
				}
			case "delete_edge":
				fv, _ := v.ObjGet("from")
				tv, _ := v.ObjGet("to")
				tyv, _ := v.ObjGet("type")
				if fv == nil || tv == nil {
					fatalErr(fmt.Errorf("delete_edge missing from/to"))
				}
				et := ""
				if tyv != nil && tyv.Kind == jsonx.KindString {
					et = tyv.Str
				}
				removed, err := db.DeleteEdge(fv.Str, tv.Str, et)
				if err != nil {
					out.ObjSet("ok", jsonx.BoolVal(false))
					out.ObjSet("error", jsonx.StringVal(err.Error()))
				} else {
					out.ObjSet("ok", jsonx.BoolVal(true))
					out.ObjSet("removed", jsonx.IntVal(int64(removed)))
				}
			case "get_node":
				idV, _ := v.ObjGet("id")
				if idV == nil || idV.Kind != jsonx.KindString {
					fatalErr(fmt.Errorf("get_node missing id"))
				}
				n, err := db.GetNode(idV.Str)
				if err != nil {
					out.ObjSet("ok", jsonx.BoolVal(false))
					out.ObjSet("error", jsonx.StringVal(err.Error()))
				} else {
					out.ObjSet("ok", jsonx.BoolVal(true))
					out.ObjSet("id", jsonx.StringVal(n.ID))
					lArr := make([]*jsonx.Value, len(n.Labels))
					for i, lb := range n.Labels {
						lArr[i] = jsonx.StringVal(lb)
					}
					out.ObjSet("labels", jsonx.ArrayVal(lArr))
					if n.Props != nil {
						out.ObjSet("props", n.Props)
					} else {
						out.ObjSet("props", jsonx.ObjectVal())
					}
				}
			default:
				fatalErr(fmt.Errorf("unknown CRUD op: %s", opV.Str))
			}
			b, _ := jsonx.EncodeCompact(out)
			fmt.Println(string(b))
		}
		if err := sc.Err(); err != nil {
			fatalErr(err)
		}
		if err := db.Sync(); err != nil {
			fatalErr(err)
		}

	case "query":
		if cypherQ == "" {
			fatalUsage("usage: query --db <dir> --q <cypher>")
		}
		db, err := pgraphx.Open(dbDir)
		if err != nil {
			fatalErr(err)
		}
		defer db.Close()
		matches, err := db.Query(cypherQ)
		if err != nil {
			fatalErr(err)
		}
		os.Stdout.Write(pgraphx.EncodeQueryJSON(matches))

	case "shortest-path":
		if fromID == "" || toID == "" {
			fatalUsage("usage: shortest-path --db <dir> --from <id> --to <id> [--weight-prop weight] [--edge-type type]")
		}
		db, err := pgraphx.Open(dbDir)
		if err != nil {
			fatalErr(err)
		}
		defer db.Close()
		res, err := db.ShortestPath(fromID, toID, weightProp, edgeType)
		if err != nil {
			fatalErr(err)
		}
		os.Stdout.Write(pgraphx.EncodePathJSON(res))

	case "scc":
		db, err := pgraphx.Open(dbDir)
		if err != nil {
			fatalErr(err)
		}
		defer db.Close()
		rep, err := db.SCC(edgeType, verbose)
		if err != nil {
			fatalErr(err)
		}
		os.Stdout.Write(pgraphx.EncodeSCCJSON(rep, verbose))

	default:
		fatalUsage("unknown subcommand: " + sub)
	}
}
