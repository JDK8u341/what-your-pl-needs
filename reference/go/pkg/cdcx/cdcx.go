package cdcx

import (
	"errors"
	"io"
	"math/bits"
	"os"
	"path/filepath"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/ringbuf"
)

const (
	DefaultMinSize = 2048
	DefaultAvgSize = 8192
	DefaultMaxSize = 32768
)

var gearTable [256]uint64

func init() {
	state := uint64(0x5759504E43444331)
	for i := 0; i < 256; i++ {
		state += 0x9E3779B97F4A7C15
		z := state
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		gearTable[i] = z ^ (z >> 31)
	}
}

// CDCConfig configures FastCDC chunk boundaries.
type CDCConfig struct {
	MinSize int
	AvgSize int
	MaxSize int
}

// Validate checks FastCDC bounds (`64 <= Min <= Avg <= Max` and `Avg` power of 2 in `[256..1048576]`).
func (c CDCConfig) Validate() error {
	if c.MinSize < 64 || c.MinSize > c.AvgSize || c.AvgSize > c.MaxSize {
		return errors.New("cdcx: invalid chunk bounds (require 64 <= min <= avg <= max)")
	}
	if c.AvgSize < 256 || c.AvgSize > 1048576 || (c.AvgSize&(c.AvgSize-1)) != 0 {
		return errors.New("cdcx: avg_size must be a power of 2 in [256..1048576]")
	}
	return nil
}

// ChunkMeta describes one content-defined chunk.
type ChunkMeta struct {
	Offset    int64
	Length    int
	SHA256    string
	SHA256Raw [32]byte
}

// DeltaStats summarizes chunk reuse and delta size.
type DeltaStats struct {
	OldSize      int64
	NewSize      int64
	ReusedBytes  int64
	LiteralBytes int64
	ReuseRatio   float64
	DeltaBytes   int64
}

// ApplyResult summarizes reconstructed file verification.
type ApplyResult struct {
	OK     bool
	Size   int64
	SHA256 string
}

type oldChunkLoc struct {
	offset int64
	length int
}

func computeMasks(avgSize int) (maskS, maskL uint64) {
	b := bits.TrailingZeros(uint(avgSize))
	bitsS := b + 1
	if bitsS > 63 {
		bitsS = 63
	}
	bitsL := b - 1
	if bitsL < 1 {
		bitsL = 1
	}
	maskS = (uint64(1) << uint(bitsS)) - 1
	maskL = (uint64(1) << uint(bitsL)) - 1
	return maskS, maskL
}

func fastcdcNextCut(buf []byte, avail int, minSz, avgSz, maxSz int, maskS, maskL uint64) int {
	if avail <= minSz {
		return avail
	}
	limit := avail
	if limit > maxSz {
		limit = maxSz
	}
	normPoint := avgSz
	if normPoint > limit {
		normPoint = limit
	}

	var fp uint64
	i := minSz
	for i < normPoint {
		fp = (fp << 1) + gearTable[buf[i]]
		if (fp & maskS) == 0 {
			return i + 1
		}
		i++
	}
	for i < limit {
		fp = (fp << 1) + gearTable[buf[i]]
		if (fp & maskL) == 0 {
			return i + 1
		}
		i++
	}
	return limit
}

// ChunkStream streams r through FastCDC in O(MaxSize) memory, calling onChunk for every chunk.
func ChunkStream(r io.Reader, opts CDCConfig, onChunk func(ChunkMeta, []byte) error) (int64, string, error) {
	_ = ringbuf.NewByteRing
	_ = clispec.FlagSpec{}
	if err := opts.Validate(); err != nil {
		return 0, "", err
	}
	maskS, maskL := computeMasks(opts.AvgSize)

	bufSize := opts.MaxSize * 2
	if bufSize < 64*1024 {
		bufSize = 64 * 1024
	}
	buf := make([]byte, bufSize)
	filled := 0
	eof := false
	var offset int64
	fileHasher := cryptox.NewSHA256()

	for {
		if !eof && filled < opts.MaxSize {
			for !eof && filled < len(buf) {
				n, rerr := r.Read(buf[filled:])
				if n > 0 {
					fileHasher.Update(buf[filled : filled+n])
					filled += n
				}
				if rerr == io.EOF {
					eof = true
					break
				}
				if rerr != nil {
					return 0, "", rerr
				}
			}
		}
		if filled == 0 {
			break
		}
		if !eof && filled < opts.MaxSize {
			continue
		}
		cut := fastcdcNextCut(buf, filled, opts.MinSize, opts.AvgSize, opts.MaxSize, maskS, maskL)
		chunk := buf[:cut]
		sum := cryptox.SHA256Sum(chunk)
		meta := ChunkMeta{
			Offset:    offset,
			Length:    cut,
			SHA256:    binx.HexEncodeLower(sum[:]),
			SHA256Raw: sum,
		}
		if err := onChunk(meta, chunk); err != nil {
			return 0, "", err
		}
		offset += int64(cut)
		rem := filled - cut
		if rem > 0 {
			copy(buf, buf[cut:filled])
		}
		filled = rem
		if filled == 0 && eof {
			break
		}
	}

	fullSum := fileHasher.Final()
	return offset, binx.HexEncodeLower(fullSum[:]), nil
}

func computeDeltaAndWrite(oldPath, newPath, deltaPath string, opts CDCConfig, writeFile bool) (DeltaStats, error) {
	if err := opts.Validate(); err != nil {
		return DeltaStats{}, err
	}
	oldF, err := os.Open(oldPath)
	if err != nil {
		return DeltaStats{}, err
	}
	defer oldF.Close()

	oldMap := mapx.NewStringMap[oldChunkLoc]()
	oldSize, _, err := ChunkStream(oldF, opts, func(m ChunkMeta, _ []byte) error {
		if !oldMap.Has(m.SHA256) {
			oldMap.Put(m.SHA256, oldChunkLoc{offset: m.Offset, length: m.Length})
		}
		return nil
	})
	if err != nil {
		return DeltaStats{}, err
	}

	newF, err := os.Open(newPath)
	if err != nil {
		return DeltaStats{}, err
	}
	defer newF.Close()

	var reusedBytes, literalBytes int64
	var opsArr []*cborx.Value

	newSize, newHex, err := ChunkStream(newF, opts, func(m ChunkMeta, payload []byte) error {
		if loc, ok := oldMap.Get(m.SHA256); ok && loc.length == m.Length {
			reusedBytes += int64(m.Length)
			if writeFile {
				opsArr = append(opsArr, &cborx.Value{
					Kind: cborx.KindArray,
					Array: []*cborx.Value{
						{Kind: cborx.KindUint, Uint: 0},
						{Kind: cborx.KindUint, Uint: uint64(loc.offset)},
						{Kind: cborx.KindUint, Uint: uint64(loc.length)},
					},
				})
			}
			return nil
		}
		literalBytes += int64(m.Length)
		if writeFile {
			cp := make([]byte, len(payload))
			copy(cp, payload)
			opsArr = append(opsArr, &cborx.Value{
				Kind: cborx.KindArray,
				Array: []*cborx.Value{
					{Kind: cborx.KindUint, Uint: 1},
					{Kind: cborx.KindBytes, Bytes: cp},
				},
			})
		}
		return nil
	})
	if err != nil {
		return DeltaStats{}, err
	}

	reuseRatio := 0.0
	if newSize > 0 {
		reuseRatio = float64(reusedBytes) / float64(newSize)
	} else if oldSize == 0 {
		reuseRatio = 1.0
	}

	var deltaBytes int64
	if writeFile {
		shaRaw, _ := binx.HexDecode(newHex, false)
		env := &cborx.Value{
			Kind: cborx.KindMap,
			Map: []cborx.MapPair{
				{Key: &cborx.Value{Kind: cborx.KindText, Text: "v"}, Val: &cborx.Value{Kind: cborx.KindUint, Uint: 1}},
				{Key: &cborx.Value{Kind: cborx.KindText, Text: "new_size"}, Val: &cborx.Value{Kind: cborx.KindUint, Uint: uint64(newSize)}},
				{Key: &cborx.Value{Kind: cborx.KindText, Text: "new_sha256"}, Val: &cborx.Value{Kind: cborx.KindBytes, Bytes: shaRaw}},
				{Key: &cborx.Value{Kind: cborx.KindText, Text: "ops"}, Val: &cborx.Value{Kind: cborx.KindArray, Array: opsArr}},
			},
		}
		rawCBOR, cerr := cborx.Encode(env)
		if cerr != nil {
			return DeltaStats{}, cerr
		}
		if err := writeAtomicFile(deltaPath, rawCBOR); err != nil {
			return DeltaStats{}, err
		}
		deltaBytes = int64(len(rawCBOR))
	}

	return DeltaStats{
		OldSize:      oldSize,
		NewSize:      newSize,
		ReusedBytes:  reusedBytes,
		LiteralBytes: literalBytes,
		ReuseRatio:   reuseRatio,
		DeltaBytes:   deltaBytes,
	}, nil
}

// BuildDelta generates a CBOR delta from oldPath to newPath at deltaPath.
func BuildDelta(oldPath, newPath, deltaPath string, opts CDCConfig) (DeltaStats, error) {
	return computeDeltaAndWrite(oldPath, newPath, deltaPath, opts, true)
}

// DedupStats computes FastCDC chunk reuse statistics without writing a delta file.
func DedupStats(oldPath, newPath string, opts CDCConfig) (DeltaStats, error) {
	return computeDeltaAndWrite(oldPath, newPath, "", opts, false)
}

func writeAtomicFile(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cdc-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	for len(data) > 0 {
		n, werr := tmp.Write(data)
		if n > 0 {
			data = data[n:]
		}
		if werr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
			return werr
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// ApplyDelta reconstructs outPath atomically from oldPath + deltaPath and verifies new_size and new_sha256.
func ApplyDelta(oldPath, deltaPath, outPath string) (ApplyResult, error) {
	rawCBOR, err := os.ReadFile(deltaPath)
	if err != nil {
		return ApplyResult{}, err
	}
	env, err := cborx.Decode(rawCBOR)
	if err != nil || env == nil || env.Kind != cborx.KindMap {
		return ApplyResult{}, errors.New("cdcx: invalid CBOR delta envelope")
	}

	var version uint64
	var newSize uint64
	var expSHA []byte
	var ops []*cborx.Value
	hasV, hasSz, hasSHA, hasOps := false, false, false, false

	for _, pair := range env.Map {
		if pair.Key == nil || pair.Key.Kind != cborx.KindText {
			continue
		}
		switch pair.Key.Text {
		case "v":
			if pair.Val != nil && pair.Val.Kind == cborx.KindUint {
				version = pair.Val.Uint
				hasV = true
			}
		case "new_size":
			if pair.Val != nil && pair.Val.Kind == cborx.KindUint {
				newSize = pair.Val.Uint
				hasSz = true
			}
		case "new_sha256":
			if pair.Val != nil && pair.Val.Kind == cborx.KindBytes && len(pair.Val.Bytes) == 32 {
				expSHA = pair.Val.Bytes
				hasSHA = true
			}
		case "ops":
			if pair.Val != nil && pair.Val.Kind == cborx.KindArray {
				ops = pair.Val.Array
				hasOps = true
			}
		}
	}
	if !hasV || version != 1 || !hasSz || !hasSHA || !hasOps {
		return ApplyResult{}, errors.New("cdcx: malformed delta fields")
	}

	oldF, err := os.Open(oldPath)
	if err != nil {
		return ApplyResult{}, err
	}
	oldSt, err := oldF.Stat()
	if err != nil {
		_ = oldF.Close()
		return ApplyResult{}, err
	}
	oldSize := oldSt.Size()

	outDir := filepath.Dir(outPath)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		_ = oldF.Close()
		return ApplyResult{}, err
	}
	tmp, err := os.CreateTemp(outDir, ".cdc-apply-*")
	if err != nil {
		_ = oldF.Close()
		return ApplyResult{}, err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()

	hasher := cryptox.NewSHA256()
	var written uint64
	copyBuf := make([]byte, 64*1024)

	for _, opV := range ops {
		if opV == nil || opV.Kind != cborx.KindArray || len(opV.Array) < 2 || opV.Array[0].Kind != cborx.KindUint {
			_ = tmp.Close()
			_ = oldF.Close()
			return ApplyResult{}, errors.New("cdcx: malformed delta op")
		}
		opCode := opV.Array[0].Uint
		switch opCode {
		case 0:
			if len(opV.Array) != 3 || opV.Array[1].Kind != cborx.KindUint || opV.Array[2].Kind != cborx.KindUint {
				_ = tmp.Close()
				_ = oldF.Close()
				return ApplyResult{}, errors.New("cdcx: malformed copy op")
			}
			off := opV.Array[1].Uint
			length := opV.Array[2].Uint
			if off > uint64(oldSize) || length > uint64(oldSize)-off {
				_ = tmp.Close()
				_ = oldF.Close()
				return ApplyResult{}, errors.New("cdcx: copy op out of bounds")
			}
			if _, serr := oldF.Seek(int64(off), io.SeekStart); serr != nil {
				_ = tmp.Close()
				_ = oldF.Close()
				return ApplyResult{}, serr
			}
			rem := length
			for rem > 0 {
				want := uint64(len(copyBuf))
				if rem < want {
					want = rem
				}
				nr, rerr := io.ReadFull(oldF, copyBuf[:want])
				if rerr != nil || uint64(nr) != want {
					_ = tmp.Close()
					_ = oldF.Close()
					return ApplyResult{}, errors.New("cdcx: short read on old file")
				}
				if _, werr := tmp.Write(copyBuf[:nr]); werr != nil {
					_ = tmp.Close()
					_ = oldF.Close()
					return ApplyResult{}, werr
				}
				hasher.Update(copyBuf[:nr])
				written += uint64(nr)
				rem -= uint64(nr)
			}
		case 1:
			if len(opV.Array) != 2 || opV.Array[1].Kind != cborx.KindBytes {
				_ = tmp.Close()
				_ = oldF.Close()
				return ApplyResult{}, errors.New("cdcx: malformed data op")
			}
			data := opV.Array[1].Bytes
			if len(data) > 0 {
				if _, werr := tmp.Write(data); werr != nil {
					_ = tmp.Close()
					_ = oldF.Close()
					return ApplyResult{}, werr
				}
				hasher.Update(data)
				written += uint64(len(data))
			}
		default:
			_ = tmp.Close()
			_ = oldF.Close()
			return ApplyResult{}, errors.New("cdcx: unknown delta op code")
		}
	}

	gotSHA := hasher.Final()
	if written != newSize || !cryptox.ConstantTimeEqual(gotSHA[:], expSHA) {
		_ = tmp.Close()
		_ = oldF.Close()
		return ApplyResult{}, errors.New("cdcx: reconstructed SHA-256 or size mismatch")
	}

	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = oldF.Close()
		return ApplyResult{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = oldF.Close()
		return ApplyResult{}, err
	}
	// Close oldF BEFORE atomic rename so in-place (--out == --old) succeeds cleanly on Windows!
	_ = oldF.Close()

	if err := os.Rename(tmpName, outPath); err != nil {
		return ApplyResult{}, err
	}
	cleanupTmp = false
	return ApplyResult{
		OK:     true,
		Size:   int64(written),
		SHA256: binx.HexEncodeLower(gotSHA[:]),
	}, nil
}

// CLI implements the `cdc-sync` command entrypoint.
func CLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "cdc-sync: missing subcommand\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	cfg := CDCConfig{
		MinSize: DefaultMinSize,
		AvgSize: DefaultAvgSize,
		MaxSize: DefaultMaxSize,
	}

	parseBoundsFlag := func(flag string, idx *int) bool {
		switch flag {
		case "--min-size":
			*idx++
			if *idx >= len(rest) {
				return false
			}
			v, ok := coreio.ParseInt64(rest[*idx])
			if !ok {
				return false
			}
			cfg.MinSize = int(v)
			return true
		case "--avg-size":
			*idx++
			if *idx >= len(rest) {
				return false
			}
			v, ok := coreio.ParseInt64(rest[*idx])
			if !ok {
				return false
			}
			cfg.AvgSize = int(v)
			return true
		case "--max-size":
			*idx++
			if *idx >= len(rest) {
				return false
			}
			v, ok := coreio.ParseInt64(rest[*idx])
			if !ok {
				return false
			}
			cfg.MaxSize = int(v)
			return true
		}
		return false
	}

	switch sub {
	case "chunk":
		var filePath string
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--min-size" || rest[i] == "--avg-size" || rest[i] == "--max-size" {
				if !parseBoundsFlag(rest[i], &i) {
					_, _ = io.WriteString(stderr, "cdc-sync: invalid size flag\n")
					return 2
				}
				continue
			}
			if len(rest[i]) > 0 && rest[i][0] == '-' {
				_, _ = io.WriteString(stderr, "cdc-sync chunk: unknown flag\n")
				return 2
			}
			filePath = rest[i]
		}
		if filePath == "" {
			_, _ = io.WriteString(stderr, "cdc-sync chunk: <FILE> required\n")
			return 2
		}
		if err := cfg.Validate(); err != nil {
			_, _ = io.WriteString(stderr, err.Error()+"\n")
			return 2
		}
		f, err := os.Open(filePath)
		if err != nil {
			_, _ = io.WriteString(stderr, "cdc-sync: "+err.Error()+"\n")
			return 1
		}
		defer f.Close()

		var chunksArr []*jsonx.Value
		totalSz, fileHex, err := ChunkStream(f, cfg, func(m ChunkMeta, _ []byte) error {
			co := jsonx.ObjectVal()
			co.ObjSet("offset", jsonx.IntVal(m.Offset))
			co.ObjSet("length", jsonx.IntVal(int64(m.Length)))
			co.ObjSet("sha256", jsonx.StringVal(m.SHA256))
			chunksArr = append(chunksArr, co)
			return nil
		})
		if err != nil {
			_, _ = io.WriteString(stderr, "cdc-sync: "+err.Error()+"\n")
			return 1
		}
		if chunksArr == nil {
			chunksArr = []*jsonx.Value{}
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("file_size", jsonx.IntVal(totalSz))
		obj.ObjSet("file_sha256", jsonx.StringVal(fileHex))
		obj.ObjSet("min_size", jsonx.IntVal(int64(cfg.MinSize)))
		obj.ObjSet("avg_size", jsonx.IntVal(int64(cfg.AvgSize)))
		obj.ObjSet("max_size", jsonx.IntVal(int64(cfg.MaxSize)))
		obj.ObjSet("chunks", jsonx.ArrayVal(chunksArr))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "delta", "dedup-stats":
		var oldP, newP, outP string
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--min-size" || rest[i] == "--avg-size" || rest[i] == "--max-size" {
				if !parseBoundsFlag(rest[i], &i) {
					_, _ = io.WriteString(stderr, "cdc-sync: invalid size flag\n")
					return 2
				}
				continue
			}
			switch rest[i] {
			case "--old":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "cdc-sync: missing --old value\n")
					return 2
				}
				oldP = rest[i]
			case "--new":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "cdc-sync: missing --new value\n")
					return 2
				}
				newP = rest[i]
			case "--out":
				i++
				if i >= len(rest) || sub == "dedup-stats" {
					_, _ = io.WriteString(stderr, "cdc-sync: missing or invalid --out value\n")
					return 2
				}
				outP = rest[i]
			default:
				_, _ = io.WriteString(stderr, "cdc-sync: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if oldP == "" || newP == "" || (sub == "delta" && outP == "") {
			_, _ = io.WriteString(stderr, "cdc-sync: missing required flags\n")
			return 2
		}
		if err := cfg.Validate(); err != nil {
			_, _ = io.WriteString(stderr, err.Error()+"\n")
			return 2
		}
		var st DeltaStats
		var err error
		if sub == "delta" {
			st, err = BuildDelta(oldP, newP, outP, cfg)
		} else {
			st, err = DedupStats(oldP, newP, cfg)
		}
		if err != nil {
			_, _ = io.WriteString(stderr, "cdc-sync: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("old_size", jsonx.IntVal(st.OldSize))
		obj.ObjSet("new_size", jsonx.IntVal(st.NewSize))
		obj.ObjSet("reused_bytes", jsonx.IntVal(st.ReusedBytes))
		obj.ObjSet("literal_bytes", jsonx.IntVal(st.LiteralBytes))
		obj.ObjSet("reuse_ratio", jsonx.FloatVal(st.ReuseRatio))
		obj.ObjSet("delta_bytes", jsonx.IntVal(st.DeltaBytes))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	case "apply":
		var oldP, deltaP, outP string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--old":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "cdc-sync apply: missing --old value\n")
					return 2
				}
				oldP = rest[i]
			case "--delta":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "cdc-sync apply: missing --delta value\n")
					return 2
				}
				deltaP = rest[i]
			case "--out":
				i++
				if i >= len(rest) {
					_, _ = io.WriteString(stderr, "cdc-sync apply: missing --out value\n")
					return 2
				}
				outP = rest[i]
			default:
				_, _ = io.WriteString(stderr, "cdc-sync apply: unknown flag\n")
				return 2
			}
		}
		if oldP == "" || deltaP == "" || outP == "" {
			_, _ = io.WriteString(stderr, "cdc-sync apply: --old, --delta, --out required\n")
			return 2
		}
		res, err := ApplyDelta(oldP, deltaP, outP)
		if err != nil {
			_, _ = io.WriteString(stderr, "cdc-sync: "+err.Error()+"\n")
			return 1
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("ok", jsonx.BoolVal(res.OK))
		obj.ObjSet("size", jsonx.IntVal(res.Size))
		obj.ObjSet("sha256", jsonx.StringVal(res.SHA256))
		raw, _ := jsonx.EncodeCanonicalJCS(obj)
		_, _ = stdout.Write(append(raw, '\n'))
		return 0

	default:
		_, _ = io.WriteString(stderr, "cdc-sync: unknown subcommand: "+sub+"\n")
		return 2
	}
}
