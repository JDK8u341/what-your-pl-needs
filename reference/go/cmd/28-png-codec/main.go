package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("png-codec: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("png-codec: " + msg + "\n"))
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

func openInput(path string, hasFile bool) (*os.File, bool) {
	if !hasFile || path == "-" {
		return os.Stdin, false
	}
	f, err := os.Open(path)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	return f, true
}

func parseSingleOptionalFile(sub string, args []string) (string, bool) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for " + sub + ": " + arg)
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}
	return filePath, hasFile
}

func cmdInspect(args []string) {
	filePath, hasFile := parseSingleOptionalFile("inspect", args)
	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	_, meta, err := pngx.Decode(coreio.NewBufReader(f))
	if err != nil {
		runError(err.Error())
	}

	obj := jsonx.ObjectVal()
	obj.ObjSet("width", jsonx.IntVal(int64(meta.Width)))
	obj.ObjSet("height", jsonx.IntVal(int64(meta.Height)))
	obj.ObjSet("bit_depth", jsonx.UintVal(uint64(meta.BitDepth)))
	obj.ObjSet("color_type", jsonx.UintVal(uint64(meta.ColorType)))
	obj.ObjSet("interlace", jsonx.UintVal(uint64(meta.Interlace)))
	chunks := make([]*jsonx.Value, len(meta.Chunks))
	for i, c := range meta.Chunks {
		chunks[i] = jsonx.StringVal(c)
	}
	obj.ObjSet("chunks", jsonx.ArrayVal(chunks))
	obj.ObjSet("rgba_sha256", jsonx.StringVal(meta.RGBASHA256))

	bw := coreio.NewBufWriter(os.Stdout)
	if err := jsonx.WriteCompact(bw, obj); err != nil {
		runError(err.Error())
	}
	_ = bw.WriteByte('\n')
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdToRGBA(args []string) {
	filePath, hasFile := parseSingleOptionalFile("to-rgba", args)
	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	img, _, err := pngx.Decode(coreio.NewBufReader(f))
	if err != nil {
		runError(err.Error())
	}
	bw := coreio.NewBufWriter(os.Stdout)
	if err := bw.WriteBytes(img.RGBA); err != nil {
		runError(err.Error())
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdFromRGBA(args []string) {
	width := 0
	height := 0
	hasW := false
	hasH := false
	filter := pngx.FilterAuto
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--width" || hasPrefix(arg, "--width="):
				var val string
				if arg == "--width" {
					if i+1 >= len(args) {
						usageError("missing value for --width")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--width="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v == 0 || v > pngx.MaxPixels {
					usageError("invalid --width: " + val)
				}
				width = int(v)
				hasW = true
			case arg == "--height" || hasPrefix(arg, "--height="):
				var val string
				if arg == "--height" {
					if i+1 >= len(args) {
						usageError("missing value for --height")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--height="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v == 0 || v > pngx.MaxPixels {
					usageError("invalid --height: " + val)
				}
				height = int(v)
				hasH = true
			case arg == "--filter" || hasPrefix(arg, "--filter="):
				var val string
				if arg == "--filter" {
					if i+1 >= len(args) {
						usageError("missing value for --filter")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--filter="):]
				}
				fm, ok := pngx.ParseFilterMode(val)
				if !ok {
					usageError("invalid --filter: " + val)
				}
				filter = fm
			default:
				usageError("unknown flag for from-rgba: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasW || !hasH {
		usageError("from-rgba requires both --width and --height")
	}
	if uint64(width)*uint64(height) > pngx.MaxPixels {
		runError("dimensions exceed 16M pixel safety guard")
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	raw, err := coreio.NewBufReader(f).ReadAllBounded(int64(width)*int64(height)*4 + 1)
	if err != nil {
		runError(err.Error())
	}
	if len(raw) != width*height*4 {
		runError("raw RGBA input size mismatch")
	}
	img := &pngx.Image{Width: width, Height: height, RGBA: raw}
	if err := pngx.Encode(coreio.NewBufWriter(os.Stdout), img, filter); err != nil {
		runError(err.Error())
	}
}

func parseRect4(s string) (x, y, w, h int, ok bool) {
	var vals [4]int64
	pos := 0
	for k := 0; k < 4; k++ {
		rel := coreio.IndexByteString(s[pos:], ',')
		var tok string
		if k < 3 {
			if rel < 0 {
				return 0, 0, 0, 0, false
			}
			tok = s[pos : pos+rel]
			pos += rel + 1
		} else {
			if rel >= 0 {
				return 0, 0, 0, 0, false
			}
			tok = s[pos:]
		}
		v, pok := coreio.ParseInt64(tok)
		if !pok {
			return 0, 0, 0, 0, false
		}
		vals[k] = v
	}
	return int(vals[0]), int(vals[1]), int(vals[2]), int(vals[3]), true
}

func cmdTransform(args []string) {
	op := ""
	rectStr := ""
	hasRect := false
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--op" || hasPrefix(arg, "--op="):
				var val string
				if arg == "--op" {
					if i+1 >= len(args) {
						usageError("missing value for --op")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--op="):]
				}
				op = val
			case arg == "--rect" || hasPrefix(arg, "--rect="):
				var val string
				if arg == "--rect" {
					if i+1 >= len(args) {
						usageError("missing value for --rect")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--rect="):]
				}
				rectStr = val
				hasRect = true
			default:
				usageError("unknown flag for transform: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if op != "flip-h" && op != "flip-v" && op != "grayscale" && op != "crop" {
		usageError("invalid or missing --op (flip-h|flip-v|grayscale|crop): " + op)
	}
	var cx, cy, cw, ch int
	if op == "crop" {
		if !hasRect {
			usageError("transform --op crop requires --rect x,y,w,h")
		}
		var ok bool
		cx, cy, cw, ch, ok = parseRect4(rectStr)
		if !ok {
			usageError("invalid --rect format (expected x,y,w,h): " + rectStr)
		}
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	img, _, err := pngx.Decode(coreio.NewBufReader(f))
	if err != nil {
		runError(err.Error())
	}

	var out *pngx.Image
	switch op {
	case "flip-h":
		out = pngx.FlipH(img)
	case "flip-v":
		out = pngx.FlipV(img)
	case "grayscale":
		out = pngx.Grayscale(img)
	case "crop":
		out, err = pngx.Crop(img, cx, cy, cw, ch)
		if err != nil {
			runError(err.Error())
		}
	}

	if err := pngx.Encode(coreio.NewBufWriter(os.Stdout), out, pngx.FilterAuto); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (inspect, to-rgba, from-rgba, transform)")
	}
	switch args[0] {
	case "inspect":
		cmdInspect(args[1:])
	case "to-rgba":
		cmdToRGBA(args[1:])
	case "from-rgba":
		cmdFromRGBA(args[1:])
	case "transform":
		cmdTransform(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
