package rayx

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestSAHBVH30kTrianglesAndDeterminism(t *testing.T) {
	dir := t.TempDir()
	var obj bytes.Buffer
	// Build 30,000 triangles on a grid.
	for i := 0; i < 10000; i++ {
		x := float64(i%100) * 0.02 - 1.0
		y := float64(i/100) * 0.02
		obj.WriteString("v ")
		obj.WriteString(formatF(x))
		obj.WriteByte(' ')
		obj.WriteString(formatF(y))
		obj.WriteString(" 0\n")
		obj.WriteString("v ")
		obj.WriteString(formatF(x + 0.015))
		obj.WriteByte(' ')
		obj.WriteString(formatF(y))
		obj.WriteString(" 0\n")
		obj.WriteString("v ")
		obj.WriteString(formatF(x))
		obj.WriteByte(' ')
		obj.WriteString(formatF(y + 0.015))
		obj.WriteString(" 0\n")
	}
	for i := 0; i < 10000; i++ {
		b := i*3 + 1
		obj.WriteString("f ")
		obj.WriteString(formatI(b))
		obj.WriteByte(' ')
		obj.WriteString(formatI(b + 1))
		obj.WriteByte(' ')
		obj.WriteString(formatI(b + 2))
		obj.WriteString("\nf ")
		obj.WriteString(formatI(b))
		obj.WriteByte(' ')
		obj.WriteString(formatI(b + 1))
		obj.WriteByte(' ')
		obj.WriteString(formatI(b + 2))
		obj.WriteString("\nf ")
		obj.WriteString(formatI(b))
		obj.WriteByte(' ')
		obj.WriteString(formatI(b + 1))
		obj.WriteByte(' ')
		obj.WriteString(formatI(b + 2))
		obj.WriteByte('\n')
	}
	objPath := filepath.Join(dir, "mesh.obj")
	if err := os.WriteFile(objPath, obj.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	sceneJSON := `{
		"camera": {"look_from": [0, 1, 3.5], "look_at": [0, 1, 0], "up": [0, 1, 0], "vfov_deg": 45},
		"background": [0.2, 0.3, 0.5],
		"lights": [{"type": "point", "pos": [0, 2.5, 2.0], "color": [8, 8, 8], "radius": 0}],
		"materials": {
			"white": {"type": "lambertian", "albedo": [0.8, 0.8, 0.8]},
			"glass": {"type": "dielectric", "ior": 1.5}
		},
		"objects": [
			{"type": "obj", "path": "mesh.obj", "material": "white"},
			{"type": "sphere", "center": [0, 0.5, 1.0], "radius": 0.35, "material": "glass"}
		]
	}`

	sc, err := ParseSceneJSON([]byte(sceneJSON), dir)
	if err != nil {
		t.Fatalf("ParseSceneJSON: %v", err)
	}
	if sc.PrimCount != 30001 {
		t.Fatalf("PrimCount = %d, want 30001", sc.PrimCount)
	}

	img1, err := RenderScene(sc, RenderOptions{Width: 160, Height: 120, Samples: 1, MaxDepth: 4, Seed: 42, Workers: 1})
	if err != nil {
		t.Fatalf("RenderScene w=1: %v", err)
	}
	img4, err := RenderScene(sc, RenderOptions{Width: 160, Height: 120, Samples: 1, MaxDepth: 4, Seed: 42, Workers: 4})
	if err != nil {
		t.Fatalf("RenderScene w=4: %v", err)
	}
	if !bytes.Equal(img1.RGBA, img4.RGBA) {
		t.Fatalf("worker determinism failed: workers=1 vs workers=4 differed")
	}
}

func formatI(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func formatF(f float64) string {
	neg := f < 0
	if neg {
		f = -f
	}
	ip := int(f)
	fp := int((f-float64(ip))*1000 + 0.5)
	if fp >= 1000 {
		ip++
		fp -= 1000
	}
	s := formatI(ip) + "." + string([]byte{byte('0' + fp/100), byte('0' + (fp/10)%10), byte('0' + fp%10)})
	if neg {
		return "-" + s
	}
	return s
}
