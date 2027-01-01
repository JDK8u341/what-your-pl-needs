package main

import (
	"bufio"
	"os"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bm25x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func formatSearchResult(res bm25x.SearchResult) string {
	obj := jsonx.ObjectVal()
	obj.ObjSet("total_hits", jsonx.IntVal(int64(res.TotalHits)))
	arr := make([]*jsonx.Value, len(res.Hits))
	for i, h := range res.Hits {
		ho := jsonx.ObjectVal()
		ho.ObjSet("doc_id", jsonx.UintVal(uint64(h.DocID)))
		ho.ObjSet("score", jsonx.FloatVal(h.Score))
		arr[i] = ho
	}
	obj.ObjSet("hits", jsonx.ArrayVal(arr))
	raw, _ := jsonx.EncodeCompact(obj)
	return string(raw)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		writeErr("usage: bm25-search <index|query|batch> [FLAGS]")
		os.Exit(2)
	}
	sub := args[0]
	switch sub {
	case "index", "query", "batch":
	default:
		writeErr("unknown subcommand: " + sub)
		os.Exit(2)
	}

	var inputPath, indexDir, queryStr string
	skipStride := 128
	topK := 20
	k1 := 1.2
	b := 0.75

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
		case "--index":
			indexDir = v
		case "--skip-stride":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 1 {
				writeErr("invalid --skip-stride")
				os.Exit(2)
			}
			skipStride = int(n)
		case "--q":
			queryStr = v
		case "--top":
			n, ok := coreio.ParseInt64(v)
			if !ok || n < 0 {
				writeErr("--top must be >= 0")
				os.Exit(2)
			}
			topK = int(n)
		case "--k1":
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f < 0 {
				writeErr("invalid --k1")
				os.Exit(2)
			}
			k1 = f
		case "--b":
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f < 0 || f > 1 {
				writeErr("invalid --b")
				os.Exit(2)
			}
			b = f
		default:
			writeErr("unknown flag: " + flag)
			os.Exit(2)
		}
	}

	if indexDir == "" {
		writeErr("--index is required")
		os.Exit(2)
	}

	switch sub {
	case "index":
		if inputPath == "" {
			writeErr("index requires --input")
			os.Exit(2)
		}
		f, err := os.Open(inputPath)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		iw := bm25x.NewIndexWriter(skipStride)
		err = iw.IndexJSONL(f)
		_ = f.Close()
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		sum, err := iw.WriteToDir(indexDir)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("docs", jsonx.IntVal(int64(sum.Docs)))
		obj.ObjSet("terms", jsonx.IntVal(int64(sum.Terms)))
		obj.ObjSet("compressed_postings_bytes", jsonx.UintVal(sum.CompressedPostingsBytes))
		obj.ObjSet("raw_docid_bytes", jsonx.UintVal(sum.RawDocIDBytes))
		raw, _ := jsonx.EncodeCompact(obj)
		_, _ = os.Stdout.WriteString(string(raw) + "\n")

	case "query":
		if queryStr == "" {
			writeErr("query requires --q")
			os.Exit(2)
		}
		ir, err := bm25x.OpenIndex(indexDir)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer ir.Close()
		res, err := ir.Search(queryStr, topK, k1, b)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		_, _ = os.Stdout.WriteString(formatSearchResult(res) + "\n")

	case "batch":
		ir, err := bm25x.OpenIndex(indexDir)
		if err != nil {
			writeErr(err.Error())
			os.Exit(1)
		}
		defer ir.Close()
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		bw := coreio.NewBufWriter(os.Stdout)
		for sc.Scan() {
			q := strings.TrimSpace(sc.Text())
			if q == "" {
				continue
			}
			res, err := ir.Search(q, topK, k1, b)
			if err != nil {
				_ = bw.Flush()
				writeErr(err.Error())
				os.Exit(1)
			}
			_ = bw.WriteString(formatSearchResult(res) + "\n")
		}
		if err := sc.Err(); err != nil {
			_ = bw.Flush()
			writeErr(err.Error())
			os.Exit(1)
		}
		_ = bw.Flush()
	}
}
