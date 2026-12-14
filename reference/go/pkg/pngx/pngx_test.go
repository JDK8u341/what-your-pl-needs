package pngx

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestPNGRoundTripStdlibInteropAndTransforms(t *testing.T) {
	const w, h = 15, 13
	img := &Image{Width: w, Height: h, RGBA: make([]byte, w*h*4)}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			o := (y*w + x) * 4
			img.RGBA[o] = byte((x * 17) & 0xFF)
			img.RGBA[o+1] = byte((y * 19) & 0xFF)
			img.RGBA[o+2] = byte(((x + y) * 11) & 0xFF)
			img.RGBA[o+3] = byte(200 + ((x ^ y) & 55))
		}
	}

	for _, fm := range []FilterMode{FilterAuto, FilterNone, FilterSub, FilterUp, FilterAvg, FilterPaeth} {
		var buf bytes.Buffer
		if err := Encode(coreio.NewBufWriter(&buf), img, fm); err != nil {
			t.Fatalf("Encode(%d): %v", fm, err)
		}
		// Verify Go stdlib image/png decodes our output identically!
		stdImg, err := png.Decode(bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatalf("stdlib png.Decode(%d): %v", fm, err)
		}
		b := stdImg.Bounds()
		if b.Dx() != w || b.Dy() != h {
			t.Fatalf("stdlib bounds mismatch")
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				nrgba := color.NRGBAModel.Convert(stdImg.At(x, y)).(color.NRGBA)
				o := (y*w + x) * 4
				if nrgba.R != img.RGBA[o] || nrgba.G != img.RGBA[o+1] || nrgba.B != img.RGBA[o+2] || nrgba.A != img.RGBA[o+3] {
					t.Fatalf("pixel (%d,%d) mismatch for filter %d", x, y, fm)
				}
			}
		}

		// Verify our own Decode matches identically!
		dec, meta, err := Decode(coreio.NewBufReader(bytes.NewReader(buf.Bytes())))
		if err != nil {
			t.Fatalf("Decode(%d): %v", fm, err)
		}
		if meta.Width != w || meta.Height != h || !bytes.Equal(dec.RGBA, img.RGBA) {
			t.Fatalf("Decode roundtrip mismatch for filter %d", fm)
		}
	}

	// Test decoding a stdlib Palette + Gray16 PNG
	pal := color.Palette{color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 255, 0, 128}, color.NRGBA{0, 0, 255, 0}}
	pImg := image.NewPaletted(image.Rect(0, 0, 5, 3), pal)
	for y := 0; y < 3; y++ {
		for x := 0; x < 5; x++ {
			pImg.SetColorIndex(x, y, uint8((x+y)%3))
		}
	}
	var pBuf bytes.Buffer
	if err := png.Encode(&pBuf, pImg); err != nil {
		t.Fatal(err)
	}
	decP, metaP, err := Decode(coreio.NewBufReader(bytes.NewReader(pBuf.Bytes())))
	if err != nil {
		t.Fatalf("Decode paletted PNG: %v", err)
	}
	if metaP.ColorType != 3 || decP.RGBA[0] != 255 || decP.RGBA[7] != 128 || decP.RGBA[11] != 0 {
		t.Fatalf("paletted tRNS pixels mismatch: %v", decP.RGBA[:12])
	}

	// Test Grayscale exact BT.601 formula and Crop
	gray := Grayscale(img)
	wantY := byte((77*int(img.RGBA[4]) + 150*int(img.RGBA[5]) + 29*int(img.RGBA[6]) + 128) >> 8)
	if gray.RGBA[4] != wantY || gray.RGBA[5] != wantY || gray.RGBA[6] != wantY || gray.RGBA[7] != img.RGBA[7] {
		t.Fatalf("grayscale pixel mismatch")
	}
	cropped, err := Crop(img, 2, 3, 4, 5)
	if err != nil || cropped.Width != 4 || cropped.Height != 5 {
		t.Fatalf("crop failed: %v", err)
	}
	if _, err := Crop(img, 14, 0, 4, 4); err == nil {
		t.Fatal("expected OOB crop error")
	}
}
