package svgx

import (
	"bytes"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
)

func TestSVGPrimitivesWindingAndPremul(t *testing.T) {
	svg := `<svg width="64" height="64" viewBox="0 0 64 64">
  <defs>
    <linearGradient id="g1" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0" stop-color="#ff0000"/>
      <stop offset="1" stop-color="#0000ff"/>
    </linearGradient>
  </defs>
  <rect x="0" y="0" width="64" height="64" fill="#00ff00"/>
  <rect x="8" y="8" width="48" height="48" fill="#ff000080"/>
  <path d="M 16 16 L 48 16 L 48 48 L 16 48 Z M 24 24 L 40 24 L 40 40 L 24 40 Z" fill="url(#g1)" fill-rule="evenodd"/>
</svg>`
	doc, err := ParseSVG([]byte(svg))
	if err != nil {
		t.Fatalf("ParseSVG: %v", err)
	}
	img, err := Rasterize(doc, 64, 64, Color{0, 0, 0, 0})
	if err != nil {
		t.Fatalf("Rasterize: %v", err)
	}
	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	if err := pngx.Encode(bw, img, pngx.FilterAuto); err != nil {
		t.Fatalf("pngx.Encode: %v", err)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	dec, _, err := pngx.Decode(coreio.NewBufReader(bytes.NewReader(buf.Bytes())))
	if err != nil {
		t.Fatalf("pngx.Decode: %v", err)
	}
	// Check center pixel (32, 32): inside evenodd hole -> should show #ff000080 over #00ff00 (~128, 127, 0, 255)
	off := (32*64 + 32) * 4
	r, g, b, a := dec.RGBA[off], dec.RGBA[off+1], dec.RGBA[off+2], dec.RGBA[off+3]
	if a != 255 || r < 115 || r > 140 || g < 115 || g > 140 || b != 0 {
		t.Fatalf("center hole pixel = (%d,%d,%d,%d), want ~(128,127,0,255)", r, g, b, a)
	}
}
