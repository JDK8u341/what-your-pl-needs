package suites

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/hex"
	"io"
	"strings"
	"testing"
)

func TestStage3SuitesStructuralIntegrity(t *testing.T) {
	all := DefaultRegistry().All()
	if len(all) != 30 {
		t.Fatalf("DefaultRegistry has %d suites, want 30 (#01-#30)", len(all))
	}

	stage3, err := DefaultRegistry().Select("21-30")
	if err != nil || len(stage3) != 10 {
		t.Fatalf("Select(21-30) = (%d, %v), want 10", len(stage3), err)
	}

	wantSlugs := []string{
		"bincodec",
		"checksum",
		"sha-hmac",
		"cbor-codec",
		"tar-arch",
		"bitpack-codec",
		"gzip-deflate",
		"png-codec",
		"bigint-mod",
		"aead-box",
	}

	totalG1, totalG2 := 0, 0
	for i, s := range stage3 {
		wantID := 21 + i
		if s.ID != wantID {
			t.Fatalf("suite[%d].ID = %d, want %d", i, s.ID, wantID)
		}
		if s.Slug != wantSlugs[i] {
			t.Fatalf("suite #%02d slug = %q, want %q", s.ID, s.Slug, wantSlugs[i])
		}
		if s.Stage != 3 {
			t.Fatalf("suite #%02d stage = %d, want 3", s.ID, s.Stage)
		}
		wantTier := "L1"
		if s.ID == 30 {
			wantTier = "L2"
		}
		if s.HostTier != wantTier {
			t.Fatalf("suite #%02d host tier = %q, want %q", s.ID, s.HostTier, wantTier)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("suite #%02d missing DesignPressures", s.ID)
		}
		for _, dep := range s.Reuses {
			if dep >= s.ID || dep < 1 {
				t.Fatalf("suite #%02d has invalid forward/self dependency #%02d", s.ID, dep)
			}
		}
		if s.Cases == nil {
			t.Fatalf("suite #%02d has nil Cases func", s.ID)
		}

		cases := s.Cases()
		if len(cases) == 0 {
			t.Fatalf("suite #%02d returned 0 test cases", s.ID)
		}

		seenNames := make(map[string]bool)
		gate1Count, gate2Count := 0, 0
		for _, tc := range cases {
			if tc.Name == "" {
				t.Fatalf("suite #%02d has unnamed test case", s.ID)
			}
			if seenNames[tc.Name] {
				t.Fatalf("suite #%02d has duplicate test case name %q", s.ID, tc.Name)
			}
			seenNames[tc.Name] = true

			if tc.Category.Gate() == 1 {
				gate1Count++
			} else {
				gate2Count++
			}
			if tc.Oracle == nil && tc.StdoutConsumer == nil {
				t.Fatalf("suite #%02d/%s has neither Oracle nor StdoutConsumer", s.ID, tc.Name)
			}

			// Guard Windows CreateProcessW 32,767-char command-line limit.
			argvLen := len(strings.Join(tc.Argv, " "))
			if argvLen > 26000 {
				t.Fatalf("suite #%02d/%s argv length %d exceeds safe Windows command-line budget (26000)", s.ID, tc.Name, argvLen)
			}
			if tc.Stress != nil && tc.Stress.Scaling != nil {
				smallLen := len(strings.Join(tc.Stress.Scaling.SmallArgv, " "))
				if smallLen > 26000 {
					t.Fatalf("suite #%02d/%s small argv length %d exceeds safe Windows command-line budget (26000)", s.ID, tc.Name, smallLen)
				}
			}
		}
		if gate1Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 1 cases", s.ID)
		}
		if gate2Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 2 stress cases", s.ID)
		}
		totalG1 += gate1Count
		totalG2 += gate2Count
		t.Logf("#%02d %-14s tier=%s gate1=%2d gate2=%d total=%2d",
			s.ID, s.Slug, s.HostTier, gate1Count, gate2Count, len(cases))
	}
	t.Logf("Stage 3 totals: gate1=%d gate2=%d total=%d", totalG1, totalG2, totalG1+totalG2)

	// Verify hyphenated Stage 3 slugs resolve cleanly without range misparsing.
	sel, err := DefaultRegistry().Select("sha-hmac,cbor-codec,tar-arch,bitpack-codec,gzip-deflate,png-codec,bigint-mod,aead-box")
	if err != nil || len(sel) != 8 {
		t.Fatalf("Select hyphenated Stage 3 slugs = (%d, %v), want 8", len(sel), err)
	}
}

// TestStage3ReferenceVectorsSelfCheck cross-validates runner-side crafted binary fixtures
// (DEFLATE blocks, Gzip optional headers, all PNG color types/filters/Adam7, BigInt signed div,
// and RFC 8439 ChaCha20-Poly1305) against Go standard library implementations and RFC vectors.
func TestStage3ReferenceVectorsSelfCheck(t *testing.T) {
	// 1. #27 DEFLATE crafted Fixed+Overlapping-RLE, Stored two-block, Dynamic BTYPE=10, Gzip optional headers
	fixedStream, fixedPlain := craftFixedOverlapRLEBlock()
	if got, err := io.ReadAll(flate.NewReader(bytes.NewReader(fixedStream))); err != nil || !bytes.Equal(got, fixedPlain) {
		t.Fatalf("Go flate failed on crafted Fixed+RLE block: err=%v len=%d/%d", err, len(got), len(fixedPlain))
	}
	storedStream := craftStoredTwoBlocks([]byte("abc"), []byte("defg"))
	if got, err := io.ReadAll(flate.NewReader(bytes.NewReader(storedStream))); err != nil || string(got) != "abcdefg" {
		t.Fatalf("Go flate failed on crafted Stored two-block: err=%v got=%q", err, string(got))
	}
	dynStream := refFlateCompress(buildDeflateStructuredCorpus(16384), flate.BestCompression)
	if btype := (dynStream[0] >> 1) & 3; btype != 2 {
		t.Fatalf("expected Dynamic Huffman BTYPE=2 from BestCompression, got BTYPE=%d", btype)
	}
	gzPlain := []byte("optional header self-check")
	gzAllHdr := craftGzipWithAllOptionalHeaders(gzPlain)
	gr, err := gzip.NewReader(bytes.NewReader(gzAllHdr))
	if err != nil {
		t.Fatalf("Go gzip.NewReader failed on crafted optional-header stream: %v", err)
	}
	gotGz, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !bytes.Equal(gotGz, gzPlain) {
		t.Fatalf("Go gzip decoded mismatch on optional headers: err=%v got=%q", err, string(gotGz))
	}

	// 2. #28 PNG crafted vectors cross-verified pixel-for-pixel against Go image/png.Decode!
	pngCases := suite28PNGCodec().Cases()
	for _, tc := range pngCases {
		if tc.Name == "inspect_and_rgba_roundtrip" || tc.Name == "all_color_types_and_depths" ||
			tc.Name == "all_5_scanline_filters" || tc.Name == "adam7_interlaced_odd_sizes" {
			if _, _, _, err := refGoDecodePNGToRGBA(tc.Stdin); err != nil {
				t.Fatalf("Go image/png failed to decode #28/%s Stdin PNG: %v", tc.Name, err)
			}
		}
	}
	// Verify every Adam7 odd size and every color type produced by refBuildPNG matches Go image/png exactly.
	plte4 := []byte{255, 0, 0, 0, 255, 0, 0, 0, 255, 255, 255, 0}
	pngChecks := []struct {
		name string
		opts refPNGBuildOpts
	}{
		{"gray1", refPNGBuildOpts{width: 11, height: 5, bitDepth: 1, colorType: 0, sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x + y) & 1)} }}},
		{"gray8_trns", refPNGBuildOpts{width: 8, height: 5, bitDepth: 8, colorType: 0, trns: []byte{0, 0x42}, sampleFn: func(x, y int) []uint16 {
			if (x+y)%3 == 0 {
				return []uint16{0x42}
			}
			return []uint16{uint16((x*23 + y*11) & 0xFF)}
		}}},
		{"rgb16", refPNGBuildOpts{width: 6, height: 4, bitDepth: 16, colorType: 2, sampleFn: func(x, y int) []uint16 { return []uint16{uint16(x*5000 + 7), uint16(y*9000 + 9), 0x1234} }}},
		{"pal2_trns", refPNGBuildOpts{width: 9, height: 3, bitDepth: 2, colorType: 3, plte: plte4, trns: []byte{0, 128}, sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x + y) & 3)} }}},
		{"adam7_1x1", refPNGBuildOpts{width: 1, height: 1, bitDepth: 8, colorType: 6, interlace: 1, sampleFn: func(x, y int) []uint16 { return []uint16{12, 34, 56, 200} }}},
		{"adam7_15x13_pal4", refPNGBuildOpts{width: 15, height: 13, bitDepth: 4, colorType: 3, interlace: 1, plte: plte4, trns: []byte{0, 100}, filterFn: func(p, y int) byte { return byte((p + y) % 5) }, sampleFn: func(x, y int) []uint16 { return []uint16{uint16((x + y*3) & 3)} }}},
		{"paeth_rgba8", refPNGBuildOpts{width: 17, height: 13, bitDepth: 8, colorType: 6, filterFn: func(_, _ int) byte { return 4 }, sampleFn: func(x, y int) []uint16 { return []uint16{uint16((200 + x*19) & 0xFF), uint16((210 + y*13) & 0xFF), uint16((x ^ y) * 9), 240} }}},
	}
	for _, c := range pngChecks {
		rawPNG, wantRGBA, _ := refBuildPNG(c.opts)
		w, h, gotRGBA, err := refGoDecodePNGToRGBA(rawPNG)
		if err != nil {
			t.Fatalf("PNG self-check %s: Go image/png error: %v", c.name, err)
		}
		if w != c.opts.width || h != c.opts.height || !bytes.Equal(gotRGBA, wantRGBA) {
			t.Fatalf("PNG self-check %s: RGBA mismatch between refBuildPNG and Go image/png", c.name)
		}
	}

	// 3. #29 BigInt Euclidean vs Truncated signed division matches SPEC §3 examples verbatim
	gotDiv := refEvalBigScript("divmod -7 3\ndivmod -7 -3\ndivmod 7 -3\ntdivmod -7 3\ntdivmod -7 -3\ntdivmod 7 -3\n", false)
	wantDiv := "-3 2\n3 2\n-2 1\n-2 -1\n2 -1\n-2 1\n"
	if gotDiv != wantDiv {
		t.Fatalf("BigInt signed divmod mismatch:\ngot:\n%s\nwant:\n%s", gotDiv, wantDiv)
	}

	// 4. #30 RFC 8439 reference oracle reproduces ALL 4 official RFC vectors bit-for-bit!
	if len(rfc8439SunscreenPlaintext) != 114 {
		t.Fatalf("Sunscreen plaintext len = %d, want 114", len(rfc8439SunscreenPlaintext))
	}
	k232 := mustHex30("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	blk232 := refChaCha20Block(k232, mustHex30("000000090000004a00000000"), 1)
	want232 := "10f1e7e4d13b5915500fdd1fa32071c4c7d1f4c733c068030422aa9ac3d46c4ed2826446079faa0914c2d705d98b02a2b5129cd1de164eb9cbd083e8a2503c4e"
	if hex.EncodeToString(blk232[:]) != want232 {
		t.Fatalf("RFC 8439 §2.3.2 mismatch:\ngot:  %x\nwant: %s", blk232, want232)
	}
	ct242 := refChaCha20XOR(k232, mustHex30("000000000000004a00000000"), 1, []byte(rfc8439SunscreenPlaintext))
	want242 := "6e2e359a2568f98041ba0728dd0d6981e97e7aec1d4360c20a27afccfd9fae0bf91b65c5524733ab8f593dabcd62b3571639d624e65152ab8f530c359f0861d807ca0dbf500d6a6156a38e088a22b65e52bc514d16ccf806818ce91ab77937365af90bbf74a35be6b40b8eedf2785e42874d"
	if hex.EncodeToString(ct242) != want242 {
		t.Fatalf("RFC 8439 §2.4.2 mismatch:\ngot:  %x\nwant: %s", ct242, want242)
	}
	tag252 := refPoly1305(mustHex30("85d6be7857556d337f4452fe42d506a80103808afb0db2fd4abff6af4149f51b"), []byte("Cryptographic Forum Research Group"))
	if hex.EncodeToString(tag252[:]) != "a8061dc1305136c6c22b8baf0c0127a9" {
		t.Fatalf("RFC 8439 §2.5.2 mismatch: got %x", tag252)
	}
	aead282 := refAEADSeal(
		mustHex30("808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9f"),
		mustHex30("070000004041424344454647"),
		[]byte(rfc8439SunscreenPlaintext),
		mustHex30("50515253c0c1c2c3c4c5c6c7"),
	)
	want282 := "d31a8d34648e60db7b86afbc53ef7ec2a4aded51296e08fea9e2b5a736ee62d63dbea45e8ca9671282fafb69da92728b1a71de0a9e060b2905d6a5b67ecd3b3692ddbd7f2d778b8c9803aee328091b58fab324e4fad675945585808b4831d7bc3ff4def08e4b7a9de576d26586cec64b61161ae10b594f09e26a7e902ecbd0600691"
	if hex.EncodeToString(aead282) != want282 {
		t.Fatalf("RFC 8439 §2.8.2 mismatch:\ngot:  %x\nwant: %s", aead282, want282)
	}
}

// TestCBORStressVerifiersRejectBogusStreams verifies Issue #8:
// Both verifyCanonicalCBORStream (encode --canonical) and verifyDecodedStressCBOR (decode)
// MUST accept exact outputs and MUST reject header+zeroes, mid-stream value mutations,
// wrong types, and trailing bytes.
func TestCBORStressVerifiersRejectBogusStreams(t *testing.T) {
	const n = 10

	// 1. Canonical CBOR encode verifier
	var validCBOR bytes.Buffer
	if err := writeExpectedStressCBOR(&validCBOR, n); err != nil {
		t.Fatalf("writeExpectedStressCBOR: %v", err)
	}
	verifyEnc := verifyCanonicalCBORStream(n)
	if err := verifyEnc(bytes.NewReader(validCBOR.Bytes())); err != nil {
		t.Fatalf("verifyCanonicalCBORStream rejected valid CBOR: %v", err)
	}

	// (a) Header + zeroes (the exact exploit reproduced in code review #8!)
	headerPlusZeroes := append([]byte{0x99, 0x00, byte(n)}, make([]byte, n*15)...)
	if err := verifyEnc(bytes.NewReader(headerPlusZeroes)); err == nil {
		t.Fatal("verifyCanonicalCBORStream accepted valid array header + zeroes!")
	}
	// (b) Mid-stream value mutation (flip 1 byte inside element 5)
	midMut := append([]byte(nil), validCBOR.Bytes()...)
	midMut[len(midMut)/2] ^= 0x01
	if err := verifyEnc(bytes.NewReader(midMut)); err == nil {
		t.Fatal("verifyCanonicalCBORStream accepted mid-stream byte mutation!")
	}
	// (c) Wrong type (change bool true 0xf5 -> false 0xf4 in element 0)
	wrongType := bytes.Replace(validCBOR.Bytes(), []byte{0xf5}, []byte{0xf4}, 1)
	if err := verifyEnc(bytes.NewReader(wrongType)); err == nil {
		t.Fatal("verifyCanonicalCBORStream accepted wrong CBOR type!")
	}
	// (d) Trailing byte appended
	trailing := append(append([]byte(nil), validCBOR.Bytes()...), 0x00)
	if err := verifyEnc(bytes.NewReader(trailing)); err == nil {
		t.Fatal("verifyCanonicalCBORStream accepted trailing extra byte!")
	}

	// 2. CBOR decode verifier
	var validJSON bytes.Buffer
	validJSON.WriteString(`{"t":"array","v":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			validJSON.WriteByte(',')
		}
		validJSON.WriteString(`{"t":"map","v":[[{"t":"text","v":"a"},{"t":"text","v":"v` + string(rune('0'+i)) + `"}],[{"t":"text","v":"z"},{"t":"uint","v":"` + string(rune('0'+i)) + `"}],[{"t":"text","v":"ok"},{"t":"bool","v":true}]]}`)
	}
	validJSON.WriteString("]}\n")

	verifyDec := verifyDecodedStressCBOR(n)
	if err := verifyDec(bytes.NewReader(validJSON.Bytes())); err != nil {
		t.Fatalf("verifyDecodedStressCBOR rejected valid decoded JSON: %v", err)
	}
	// (a) Mid-stream value mutation ("v5" -> "v9")
	decMidMut := strings.Replace(validJSON.String(), `"v5"`, `"v9"`, 1)
	if err := verifyDec(strings.NewReader(decMidMut)); err == nil {
		t.Fatal("verifyDecodedStressCBOR accepted mid-stream value mutation!")
	}
	// (b) Wrong type ("uint" -> "nint")
	decWrongType := strings.Replace(validJSON.String(), `"uint"`, `"nint"`, 1)
	if err := verifyDec(strings.NewReader(decWrongType)); err == nil {
		t.Fatal("verifyDecodedStressCBOR accepted wrong CBOR tagged type!")
	}
	// (c) Wrong boolean value (true -> false)
	decWrongBool := strings.Replace(validJSON.String(), `true`, `false`, 1)
	if err := verifyDec(strings.NewReader(decWrongBool)); err == nil {
		t.Fatal("verifyDecodedStressCBOR accepted wrong bool value!")
	}
	// (d) Trailing extra JSON token
	if err := verifyDec(strings.NewReader(validJSON.String() + " 0\n")); err == nil {
		t.Fatal("verifyDecodedStressCBOR accepted trailing JSON token!")
	}
}
