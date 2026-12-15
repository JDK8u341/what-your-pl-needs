package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/triex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("aho-fuzzy: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("aho-fuzzy: " + msg + "\n"))
	os.Exit(1)
}

func hasPrefix(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

func nextFlagVal(args []string, idx *int, flag string) string {
	if *idx+1 >= len(args) {
		usageError("missing value for " + flag)
	}
	*idx++
	return args[*idx]
}

func loadPatterns(path string) [][]byte {
	f, err := os.Open(path)
	if err != nil {
		runError("cannot open patterns file: " + err.Error())
	}
	defer f.Close()

	br := coreio.NewBufReader(f)
	var pats [][]byte
	for {
		line, rerr := br.ReadLine()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			runError("failed reading patterns file: " + rerr.Error())
		}
		stripped := coreio.StripEOL(line)
		if len(stripped) == 0 {
			runError("blank/empty pattern line is forbidden")
		}
		cp := make([]byte, len(stripped))
		copy(cp, stripped)
		pats = append(pats, cp)
	}
	return pats
}

func loadUTF8Dict(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		runError("cannot read dictionary file: " + err.Error())
	}
	if !utf8x.Validate(data) {
		runError("dictionary file is not valid UTF-8")
	}

	var words []string
	start := 0
	for i := 0; i <= len(data); i++ {
		if i == len(data) || data[i] == '\n' {
			end := i
			if end > start && data[end-1] == '\r' {
				end--
			}
			if end > start {
				words = append(words, string(data[start:end]))
			}
			start = i + 1
		}
	}
	return words
}

func cmdScan(args []string) {
	var patFile, targetFile string
	hasPat, hasFile, countOnly := false, false, false
	endFlags := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(a) > 1 && a[0] == '-' {
			switch {
			case a == "--patterns":
				patFile = nextFlagVal(args, &i, "--patterns")
				hasPat = true
			case hasPrefix(a, "--patterns="):
				patFile = a[len("--patterns="):]
				hasPat = true
			case a == "--count-only":
				countOnly = true
			default:
				usageError("unknown flag for scan: " + a)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra argument for scan: " + a)
		}
		hasFile = true
		targetFile = a
	}

	if !hasPat {
		usageError("scan requires --patterns <PAT_FILE>")
	}

	pats := loadPatterns(patFile)
	ac, err := triex.BuildAhoCorasick(pats)
	if err != nil {
		runError(err.Error())
	}

	var in *os.File
	if !hasFile || targetFile == "-" {
		in = os.Stdin
	} else {
		f, oerr := os.Open(targetFile)
		if oerr != nil {
			runError("cannot open input file: " + oerr.Error())
		}
		defer f.Close()
		in = f
	}

	bw := coreio.NewBufWriter(os.Stdout)
	if countOnly {
		total, unique, serr := ac.ScanCountStream(in)
		if serr != nil {
			runError(serr.Error())
		}
		_ = bw.WriteString("matches=")
		_ = bw.WriteString(coreio.FormatUintDecimal(total))
		_ = bw.WriteString(" unique_patterns=")
		_ = bw.WriteString(coreio.FormatUintDecimal(unique))
		_ = bw.WriteByte('\n')
		if ferr := bw.Flush(); ferr != nil {
			runError(ferr.Error())
		}
		return
	}

	var lineBuf []byte
	serr := ac.ScanStream(in, func(m triex.Match) error {
		lineBuf = lineBuf[:0]
		lineBuf = coreio.AppendIntDecimal(lineBuf, m.Start)
		lineBuf = append(lineBuf, '\t')
		lineBuf = coreio.AppendIntDecimal(lineBuf, m.End)
		lineBuf = append(lineBuf, '\t')
		lineBuf = coreio.AppendUintDecimal(lineBuf, uint64(m.PatternID))
		lineBuf = append(lineBuf, '\t')
		lineBuf = append(lineBuf, m.Pattern...)
		lineBuf = append(lineBuf, '\n')
		return bw.WriteBytes(lineBuf)
	})
	if serr != nil {
		runError(serr.Error())
	}
	if ferr := bw.Flush(); ferr != nil {
		runError(ferr.Error())
	}
}

func cmdPrefix(args []string) {
	var dictFile, query string
	hasDict, hasQuery := false, false
	topK := 10

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--dict":
			dictFile = nextFlagVal(args, &i, "--dict")
			hasDict = true
		case hasPrefix(a, "--dict="):
			dictFile = a[len("--dict="):]
			hasDict = true
		case a == "--query":
			query = nextFlagVal(args, &i, "--query")
			hasQuery = true
		case hasPrefix(a, "--query="):
			query = a[len("--query="):]
			hasQuery = true
		case a == "--top":
			raw := nextFlagVal(args, &i, "--top")
			v, ok := coreio.ParseInt64(raw)
			if !ok || v < 0 || v > 100000000 {
				usageError("--top must be an integer >= 0")
			}
			topK = int(v)
		case hasPrefix(a, "--top="):
			raw := a[len("--top="):]
			v, ok := coreio.ParseInt64(raw)
			if !ok || v < 0 || v > 100000000 {
				usageError("--top must be an integer >= 0")
			}
			topK = int(v)
		default:
			usageError("unknown flag or argument for prefix: " + a)
		}
	}

	if !hasDict || !hasQuery {
		usageError("prefix requires --dict <DICT_FILE> and --query <PREFIX>")
	}
	if !utf8x.Validate([]byte(query)) {
		runError("--query is not valid UTF-8")
	}

	words := loadUTF8Dict(dictFile)
	rt := triex.NewRadixTrie()
	for _, w := range words {
		rt.Insert(w)
	}

	matches := rt.PrefixSearch(query, topK)
	bw := coreio.NewBufWriter(os.Stdout)
	for _, w := range matches {
		_ = bw.WriteString(w)
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdFuzzy(args []string) {
	var dictFile, query string
	hasDict, hasQuery := false, false
	maxDist := 2
	topK := 10

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--dict":
			dictFile = nextFlagVal(args, &i, "--dict")
			hasDict = true
		case hasPrefix(a, "--dict="):
			dictFile = a[len("--dict="):]
			hasDict = true
		case a == "--query":
			query = nextFlagVal(args, &i, "--query")
			hasQuery = true
		case hasPrefix(a, "--query="):
			query = a[len("--query="):]
			hasQuery = true
		case a == "--max-dist":
			raw := nextFlagVal(args, &i, "--max-dist")
			v, ok := coreio.ParseInt64(raw)
			if !ok || v < 0 || v > 4 {
				usageError("--max-dist must be an integer in [0..4]")
			}
			maxDist = int(v)
		case hasPrefix(a, "--max-dist="):
			raw := a[len("--max-dist="):]
			v, ok := coreio.ParseInt64(raw)
			if !ok || v < 0 || v > 4 {
				usageError("--max-dist must be an integer in [0..4]")
			}
			maxDist = int(v)
		case a == "--top":
			raw := nextFlagVal(args, &i, "--top")
			v, ok := coreio.ParseInt64(raw)
			if !ok || v < 0 || v > 100000000 {
				usageError("--top must be an integer >= 0")
			}
			topK = int(v)
		case hasPrefix(a, "--top="):
			raw := a[len("--top="):]
			v, ok := coreio.ParseInt64(raw)
			if !ok || v < 0 || v > 100000000 {
				usageError("--top must be an integer >= 0")
			}
			topK = int(v)
		default:
			usageError("unknown flag or argument for fuzzy: " + a)
		}
	}

	if !hasDict || !hasQuery {
		usageError("fuzzy requires --dict <DICT_FILE> and --query <WORD>")
	}
	if !utf8x.Validate([]byte(query)) {
		runError("--query is not valid UTF-8")
	}

	words := loadUTF8Dict(dictFile)
	hits := triex.FuzzySearch(words, query, maxDist, topK)

	bw := coreio.NewBufWriter(os.Stdout)
	for _, h := range hits {
		_ = bw.WriteString(coreio.FormatIntDecimal(int64(h.Dist)))
		_ = bw.WriteByte('\t')
		_ = bw.WriteString(h.Word)
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (scan, prefix, fuzzy)")
	}
	switch args[0] {
	case "scan":
		cmdScan(args[1:])
	case "prefix":
		cmdPrefix(args[1:])
	case "fuzzy":
		cmdFuzzy(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
