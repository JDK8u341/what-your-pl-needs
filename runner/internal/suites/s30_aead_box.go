package suites

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"math/bits"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite30AEADBox() ChallengeSuite {
	return ChallengeSuite{
		ID:              30,
		Slug:            "aead-box",
		Title:           "RFC 8439 ChaCha20-Poly1305 AEAD & Authenticated Binary Box",
		Stage:           3,
		HostTier:        "L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-06", "DP-14"},
		Reuses:          []int{12, 20, 21, 23, 29},
		Cases:           buildCases30AEADBox,
	}
}

// Pure-Go standard-library-only RFC 8439 reference oracle helpers (verified against all 4 RFC 8439 vectors in unit tests).

func refChaCha20QuarterRound(s *[16]uint32, a, b, c, d int) {
	s[a] += s[b]
	s[d] = bits.RotateLeft32(s[d]^s[a], 16)
	s[c] += s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], 12)
	s[a] += s[b]
	s[d] = bits.RotateLeft32(s[d]^s[a], 8)
	s[c] += s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], 7)
}

func refChaCha20Block(key []byte, nonce []byte, counter uint32) [64]byte {
	var init [16]uint32
	init[0] = 0x61707865
	init[1] = 0x3320646e
	init[2] = 0x79622d32
	init[3] = 0x6b206574
	for i := 0; i < 8; i++ {
		init[4+i] = binary.LittleEndian.Uint32(key[i*4 : (i+1)*4])
	}
	init[12] = counter
	for i := 0; i < 3; i++ {
		init[13+i] = binary.LittleEndian.Uint32(nonce[i*4 : (i+1)*4])
	}
	w := init
	for i := 0; i < 10; i++ {
		refChaCha20QuarterRound(&w, 0, 4, 8, 12)
		refChaCha20QuarterRound(&w, 1, 5, 9, 13)
		refChaCha20QuarterRound(&w, 2, 6, 10, 14)
		refChaCha20QuarterRound(&w, 3, 7, 11, 15)
		refChaCha20QuarterRound(&w, 0, 5, 10, 15)
		refChaCha20QuarterRound(&w, 1, 6, 11, 12)
		refChaCha20QuarterRound(&w, 2, 7, 8, 13)
		refChaCha20QuarterRound(&w, 3, 4, 9, 14)
	}
	var out [64]byte
	for i := 0; i < 16; i++ {
		binary.LittleEndian.PutUint32(out[i*4:(i+1)*4], w[i]+init[i])
	}
	return out
}

func refChaCha20XOR(key, nonce []byte, counter uint32, input []byte) []byte {
	out := make([]byte, len(input))
	blkCounter := counter
	for off := 0; off < len(input); off += 64 {
		ks := refChaCha20Block(key, nonce, blkCounter)
		blkCounter++
		n := len(input) - off
		if n > 64 {
			n = 64
		}
		for i := 0; i < n; i++ {
			out[off+i] = input[off+i] ^ ks[i]
		}
	}
	return out
}

func refBigFromLE(b []byte) *big.Int {
	rev := make([]byte, len(b))
	for i := range b {
		rev[len(b)-1-i] = b[i]
	}
	return new(big.Int).SetBytes(rev)
}

func refPoly1305(key32, msg []byte) [16]byte {
	var rBytes [16]byte
	copy(rBytes[:], key32[:16])
	rBytes[3] &= 15
	rBytes[7] &= 15
	rBytes[11] &= 15
	rBytes[15] &= 15
	rBytes[4] &= 252
	rBytes[8] &= 252
	rBytes[12] &= 252

	r := refBigFromLE(rBytes[:])
	s := refBigFromLE(key32[16:32])
	p := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 130), big.NewInt(5))
	acc := new(big.Int)

	for off := 0; off < len(msg); off += 16 {
		end := off + 16
		if end > len(msg) {
			end = len(msg)
		}
		block := make([]byte, end-off+1)
		copy(block, msg[off:end])
		block[len(block)-1] = 0x01
		n := refBigFromLE(block)
		acc.Add(acc, n)
		acc.Mul(acc, r)
		acc.Mod(acc, p)
	}
	acc.Add(acc, s)
	var tag [16]byte
	be := acc.Bytes()
	for i := 0; i < 16 && i < len(be); i++ {
		tag[i] = be[len(be)-1-i]
	}
	return tag
}

func refAEADSeal(key, nonce, plaintext, aad []byte) []byte {
	blk0 := refChaCha20Block(key, nonce, 0)
	otk := blk0[:32]
	ct := refChaCha20XOR(key, nonce, 1, plaintext)

	pad16 := func(n int) int { return (16 - (n % 16)) % 16 }
	macData := make([]byte, 0, len(aad)+pad16(len(aad))+len(ct)+pad16(len(ct))+16)
	macData = append(macData, aad...)
	macData = append(macData, make([]byte, pad16(len(aad)))...)
	macData = append(macData, ct...)
	macData = append(macData, make([]byte, pad16(len(ct)))...)
	var lens [16]byte
	binary.LittleEndian.PutUint64(lens[0:8], uint64(len(aad)))
	binary.LittleEndian.PutUint64(lens[8:16], uint64(len(ct)))
	macData = append(macData, lens[:]...)

	tag := refPoly1305(otk, macData)
	out := make([]byte, len(ct)+16)
	copy(out, ct)
	copy(out[len(ct):], tag[:])
	return out
}

func refHKDFSHA256(ikm, salt, info []byte, length int) []byte {
	if len(salt) == 0 {
		salt = make([]byte, 32)
	}
	ext := hmac.New(sha256.New, salt)
	_, _ = ext.Write(ikm)
	prk := ext.Sum(nil)

	var okm []byte
	var prev []byte
	for counter := byte(1); len(okm) < length; counter++ {
		exp := hmac.New(sha256.New, prk)
		_, _ = exp.Write(prev)
		_, _ = exp.Write(info)
		_, _ = exp.Write([]byte{counter})
		prev = exp.Sum(nil)
		okm = append(okm, prev...)
	}
	return okm[:length]
}

func refBoxSeal(secret string, salt16, nonce12, plaintext, userAAD []byte) []byte {
	subkey := refHKDFSHA256([]byte(secret), salt16, []byte("wypn-aead-box-v1"), 32)
	effAAD := make([]byte, 0, 32+len(userAAD))
	effAAD = append(effAAD, "BOX1"...)
	effAAD = append(effAAD, salt16...)
	effAAD = append(effAAD, nonce12...)
	effAAD = append(effAAD, userAAD...)
	ctAndTag := refAEADSeal(subkey, nonce12, plaintext, effAAD)
	out := make([]byte, 0, 32+len(ctAndTag))
	out = append(out, "BOX1"...)
	out = append(out, salt16...)
	out = append(out, nonce12...)
	out = append(out, ctAndTag...)
	return out
}

func mustHex30(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("bad hex in suite30: " + err.Error())
	}
	return b
}

func buildAEADStressPayload(size int) []byte {
	out := make([]byte, size)
	s := uint64(0x243F6A8885A308D3)
	for i := 0; i < size; i++ {
		s ^= s << 13
		s ^= s >> 7
		s ^= s << 17
		out[i] = byte(s)
	}
	return out
}

const rfc8439SunscreenPlaintext = "Ladies and Gentlemen of the class of '99: If I could offer you only one tip for the future, sunscreen would be it."

func buildCases30AEADBox() []TestCase {
	// Official RFC 8439 vectors
	const (
		rfcKey232     = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
		rfcNonce232   = "000000090000004a00000000"
		rfcOut232Hex  = "10f1e7e4d13b5915500fdd1fa32071c4c7d1f4c733c068030422aa9ac3d46c4ed2826446079faa0914c2d705d98b02a2b5129cd1de164eb9cbd083e8a2503c4e"
		rfcNonce242   = "000000000000004a00000000"
		rfcOut242Hex  = "6e2e359a2568f98041ba0728dd0d6981e97e7aec1d4360c20a27afccfd9fae0bf91b65c5524733ab8f593dabcd62b3571639d624e65152ab8f530c359f0861d807ca0dbf500d6a6156a38e088a22b65e52bc514d16ccf806818ce91ab77937365af90bbf74a35be6b40b8eedf2785e42874d"
		rfcPolyKey252 = "85d6be7857556d337f4452fe42d506a80103808afb0db2fd4abff6af4149f51b"
		rfcPolyMsg252 = "Cryptographic Forum Research Group"
		rfcPolyTag252 = "a8061dc1305136c6c22b8baf0c0127a9"
		rfcKey282     = "808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9f"
		rfcNonce282   = "070000004041424344454647"
		rfcAAD282     = "50515253c0c1c2c3c4c5c6c7"
		rfcCT282Hex   = "d31a8d34648e60db7b86afbc53ef7ec2a4aded51296e08fea9e2b5a736ee62d63dbea45e8ca9671282fafb69da92728b1a71de0a9e060b2905d6a5b67ecd3b3692ddbd7f2d778b8c9803aee328091b58fab324e4fad675945585808b4831d7bc3ff4def08e4b7a9de576d26586cec64b6116"
		rfcTag282Hex  = "1ae10b594f09e26a7e902ecbd0600691"
	)

	// Deterministic BOX1 vector
	const (
		boxSecret   = "correct-horse-battery-staple"
		boxSaltHex  = "00112233445566778899aabbccddeeff"
		boxNonceHex = "0102030405060708090a0b0c"
		boxAAD      = "wypn-stage3-capstone"
	)
	boxPlain := []byte("Authenticated BOX1 payload with binary bytes \x00\x01\x7f\x80\xff and UTF-8 🚀!")
	wantBoxDet := refBoxSeal(boxSecret, mustHex30(boxSaltHex), mustHex30(boxNonceHex), boxPlain, []byte(boxAAD))

	// 16 KB sealed payload for Fail-Closed tamper test (catches streaming plaintext leaks before tag verification!)
	tamperKeyHex := rfcKey282
	tamperNonceHex := rfcNonce282
	tamperAAD := "fail-closed-aad"
	tamperPlain := buildAEADStressPayload(16384)
	tamperSealed := refAEADSeal(mustHex30(tamperKeyHex), mustHex30(tamperNonceHex), tamperPlain, []byte(tamperAAD))
	tamperBoxSealed := refBoxSeal(boxSecret, mustHex30(boxSaltHex), mustHex30(boxNonceHex), tamperPlain, []byte(boxAAD))

	// Gate 2 stress payloads: N=200 KB vs 10N=2 MB
	smallPayload := buildAEADStressPayload(200 * 1024)
	largePayload := buildAEADStressPayload(2 * 1024 * 1024)
	smallPlainSHA := sha256.Sum256(smallPayload)
	largePlainSHA := sha256.Sum256(largePayload)
	stressKey := mustHex30(rfcKey282)
	stressNonce := mustHex30(rfcNonce282)
	smallSealed := refAEADSeal(stressKey, stressNonce, smallPayload, []byte("stress-aad"))
	largeSealed := refAEADSeal(stressKey, stressNonce, largePayload, []byte("stress-aad"))
	smallSealedSHA := sha256.Sum256(smallSealed)
	largeSealedSHA := sha256.Sum256(largeSealed)

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "rfc8439_chacha20_vectors",
			Category:    CategorySmoke,
			Description: "RFC 8439 §2.3.2 64-byte block & §2.4.2 114-byte Sunscreen ChaCha20 encryption + raw decryption round-trip",
			Argv:        []string{"chacha20", "--key-hex", rfcKey232, "--nonce-hex", rfcNonce232, "--counter", "1", "--hex"},
			Stdin:       make([]byte, 64),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RFC8439ChaCha20",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(rfcOut232Hex + "\n")}).Verify(act); !res.Passed {
						res.Message = "RFC 8439 §2.3.2: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					r242, err := act.Invoke(
						[]string{"chacha20", "--key-hex", rfcKey232, "--nonce-hex", rfcNonce242, "--counter", "1", "--hex"},
						[]byte(rfc8439SunscreenPlaintext),
					)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("§2.4.2 invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte(rfcOut242Hex + "\n")}).Verify(r242); !res.Passed {
						res.Message = "RFC 8439 §2.4.2: " + res.Message
						return res
					}
					// Raw decrypt back to exact Sunscreen plaintext
					dec, err := act.Invoke(
						[]string{"chacha20", "--key-hex", rfcKey232, "--nonce-hex", rfcNonce242, "--counter", "1"},
						mustHex30(rfcOut242Hex),
					)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("§2.4.2 raw decrypt invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte(rfc8439SunscreenPlaintext)}).Verify(dec); !res.Passed {
						res.Message = "§2.4.2 raw decrypt: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "RFC 8439 §2.3.2 & §2.4.2 verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "rfc8439_poly1305_vector",
			Category:    CategoryConformance,
			Description: "RFC 8439 §2.5.2 Poly1305 exact tag + empty & 1/15/16/17/32-byte partial-block edge cases",
			Argv:        []string{"poly1305", "--key-hex", rfcPolyKey252},
			Stdin:       []byte(rfcPolyMsg252),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RFC8439Poly1305",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(rfcPolyTag252 + "\n")}).Verify(act); !res.Passed {
						res.Message = "RFC 8439 §2.5.2: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					keyBytes := mustHex30(rfcPolyKey252)
					for _, n := range []int{0, 1, 15, 16, 17, 32} {
						msg := make([]byte, n)
						for i := range msg {
							msg[i] = byte(i*17 + 3)
						}
						tag := refPoly1305(keyBytes, msg)
						want := hex.EncodeToString(tag[:]) + "\n"
						r, err := act.Invoke([]string{"poly1305", "--key-hex", rfcPolyKey252}, msg)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("poly1305 len=%d invoke: %v", n, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(want)}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("poly1305 len=%d: %s", n, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "RFC 8439 §2.5.2 + 6 block-boundary Poly1305 vectors verified"}
				},
			},
		},
		{
			Name:        "rfc8439_aead_vector_282",
			Category:    CategoryConformance,
			Description: "RFC 8439 §2.8.2 full AEAD_CHACHA20_POLY1305 seal (ciphertext + tag) and open round-trip (hex & raw)",
			Argv:        []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad-hex", rfcAAD282, "--hex"},
			Stdin:       []byte(rfc8439SunscreenPlaintext),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RFC8439AEAD282",
				Fn: func(act oracle.Actual) oracle.Result {
					wantHex := rfcCT282Hex + rfcTag282Hex + "\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantHex)}).Verify(act); !res.Passed {
						res.Message = "RFC 8439 §2.8.2 seal: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// open --hex
					opHex, err := act.Invoke(
						[]string{"open", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad-hex", rfcAAD282, "--hex"},
						[]byte(wantHex),
					)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("open --hex invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte(rfc8439SunscreenPlaintext)}).Verify(opHex); !res.Passed {
						res.Message = "open --hex: " + res.Message
						return res
					}
					// open raw binary
					opRaw, err := act.Invoke(
						[]string{"open", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad-hex", rfcAAD282},
						mustHex30(rfcCT282Hex+rfcTag282Hex),
					)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("open raw invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte(rfc8439SunscreenPlaintext)}).Verify(opRaw); !res.Passed {
						res.Message = "open raw: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "RFC 8439 §2.8.2 seal & open verified"}
				},
			},
		},
		{
			Name:        "wycheproof_edge_vectors",
			Category:    CategoryConformance,
			Description: "AEAD empty plaintext/AAD, 16B-aligned pad16==0, and 15/17/63/64/65/129-byte multi-block counter boundaries",
			Argv:        []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282},
			Stdin:       []byte{},
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "WycheproofEdgeVectors",
				Fn: func(act oracle.Actual) oracle.Result {
					keyB := mustHex30(rfcKey282)
					nonceB := mustHex30(rfcNonce282)
					wantEmpty := refAEADSeal(keyB, nonceB, nil, nil)
					if res := (oracle.ExactBytes{Expected: wantEmpty}).Verify(act); !res.Passed {
						res.Message = "empty pt + empty aad: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					edges := []struct {
						label string
						ptLen int
						aad   string
					}{
						{"empty_pt_with_aad", 0, "header-only-aad"},
						{"aligned16_aad_32_pt", 32, "0123456789abcdef"}, // pad16 == 0 for both!
						{"len_15", 15, "a"},
						{"len_17", 17, "0123456789abcdef0"},
						{"len_63", 63, ""},
						{"len_64_blk_edge", 64, "blk1"},
						{"len_65_blk2", 65, "blk2"},
						{"len_129_blk3", 129, "blk3"},
					}
					for _, e := range edges {
						pt := make([]byte, e.ptLen)
						for i := range pt {
							pt[i] = byte((i*31 + 7) & 0xFF)
						}
						want := refAEADSeal(keyB, nonceB, pt, []byte(e.aad))
						sealArgv := []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282}
						openArgv := []string{"open", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282}
						if e.aad != "" {
							sealArgv = append(sealArgv, "--aad", e.aad)
							openArgv = append(openArgv, "--aad", e.aad)
						}
						sRes, err := act.Invoke(sealArgv, pt)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s seal invoke: %v", e.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: want}).Verify(sRes); !res.Passed {
							res.Message = fmt.Sprintf("%s seal: %s", e.label, res.Message)
							return res
						}
						oRes, err := act.Invoke(openArgv, sRes.Stdout)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s open invoke: %v", e.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: pt}).Verify(oRes); !res.Passed {
							res.Message = fmt.Sprintf("%s open: %s", e.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 9 Wycheproof & block-boundary vectors verified"}
				},
			},
		},
		{
			Name:        "box1_hkdf_and_live_l2_csprng",
			Category:    CategoryConformance,
			Description: "BOX1 deterministic HKDF-SHA256 wire layout + live L2 OS CSPRNG randomized sealing (distinct salt/nonce/ct, both open cleanly)",
			Argv:        []string{"box-seal", "--secret", boxSecret, "--salt-hex", boxSaltHex, "--nonce-hex", boxNonceHex, "--aad", boxAAD},
			Stdin:       boxPlain,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BOX1HKDFAndLiveCSPRNG",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: wantBoxDet}).Verify(act); !res.Passed {
						res.Message = "deterministic BOX1 wire format: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Deterministic box-open
					opDet, err := act.Invoke([]string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("det box-open invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: boxPlain}).Verify(opDet); !res.Passed {
						res.Message = "det box-open: " + res.Message
						return res
					}

					// Empty plaintext deterministic BOX1 (exact 48 bytes)
					wantEmptyBox := refBoxSeal(boxSecret, mustHex30(boxSaltHex), mustHex30(boxNonceHex), nil, nil)
					bEmpty, err := act.Invoke([]string{"box-seal", "--secret", boxSecret, "--salt-hex", boxSaltHex, "--nonce-hex", boxNonceHex}, nil)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("empty box-seal: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: wantEmptyBox}).Verify(bEmpty); !res.Passed {
						res.Message = "empty BOX1: " + res.Message
						return res
					}

					// Live L2 OS CSPRNG test: two seals with omitted --salt-hex and --nonce-hex
					live1, err := act.Invoke([]string{"box-seal", "--secret", "live-csprng-secret", "--aad", "live"}, boxPlain)
					if err != nil || live1.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live box-seal #1 failed: exit=%d err=%v stderr=%q", live1.ExitCode, err, string(live1.Stderr))}
					}
					live2, err := act.Invoke([]string{"box-seal", "--secret", "live-csprng-secret", "--aad", "live"}, boxPlain)
					if err != nil || live2.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live box-seal #2 failed: exit=%d err=%v stderr=%q", live2.ExitCode, err, string(live2.Stderr))}
					}
					wantLen := 48 + len(boxPlain)
					if len(live1.Stdout) != wantLen || len(live2.Stdout) != wantLen {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("live BOX1 lengths (%d, %d), want %d", len(live1.Stdout), len(live2.Stdout), wantLen)}
					}
					if string(live1.Stdout[:4]) != "BOX1" || string(live2.Stdout[:4]) != "BOX1" {
						return oracle.Result{Passed: false, Message: "live BOX1 missing magic header"}
					}
					salt1, nonce1 := live1.Stdout[4:20], live1.Stdout[20:32]
					salt2, nonce2 := live2.Stdout[4:20], live2.Stdout[20:32]
					if bytes.Equal(salt1, make([]byte, 16)) || bytes.Equal(nonce1, make([]byte, 12)) {
						return oracle.Result{Passed: false, Message: "live L2 CSPRNG produced all-zero salt or nonce"}
					}
					if bytes.Equal(salt1, salt2) || bytes.Equal(nonce1, nonce2) || bytes.Equal(live1.Stdout, live2.Stdout) {
						return oracle.Result{Passed: false, Message: "two live L2 box-seal runs produced identical salt/nonce/ciphertext (non-random!)"}
					}
					// Cross-check both live envelopes with our independent reference BOX1 implementation!
					exp1 := refBoxSeal("live-csprng-secret", salt1, nonce1, boxPlain, []byte("live"))
					exp2 := refBoxSeal("live-csprng-secret", salt2, nonce2, boxPlain, []byte("live"))
					if !bytes.Equal(live1.Stdout, exp1) || !bytes.Equal(live2.Stdout, exp2) {
						return oracle.Result{Passed: false, Message: "live BOX1 bytes do not match HKDF-SHA256 + ChaCha20-Poly1305 spec"}
					}
					// Open both live envelopes via box-open
					for idx, env := range [][]byte{live1.Stdout, live2.Stdout} {
						op, err := act.Invoke([]string{"box-open", "--secret", "live-csprng-secret", "--aad", "live"}, env)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("live box-open #%d invoke: %v", idx+1, err)}
						}
						if res := (oracle.ExactBytes{Expected: boxPlain}).Verify(op); !res.Passed {
							res.Message = fmt.Sprintf("live box-open #%d: %s", idx+1, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "deterministic BOX1 & live L2 OS CSPRNG verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "fail_closed_tamper_zero_stdout",
			Category:    CategoryAdversarial,
			Description: "Strict Fail-Closed: ANY 1-bit tamper or truncation on 16KB AEAD / BOX1 MUST exit 1 with EXACTLY 0 bytes on stdout",
			Argv:        []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", tamperNonceHex, "--aad", tamperAAD},
			Stdin: func() []byte {
				cp := append([]byte(nil), tamperSealed...)
				cp[0] ^= 0x01 // flip bit 0 of ciphertext
				return cp
			}(),
			Timeout: 15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "FailClosedZeroStdout",
				Fn: func(act oracle.Actual) oracle.Result {
					failClosed := oracle.ExitAndNonEmptyStderr{WantExit: 1, RequireEmptyStdout: true}
					if res := failClosed.Verify(act); !res.Passed {
						res.Message = "open ciphertext bit-flip (16KB): " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					flip := func(src []byte, pos int) []byte {
						cp := append([]byte(nil), src...)
						cp[pos] ^= 0x01
						return cp
					}
					badCases := []struct {
						label string
						argv  []string
						in    []byte
					}{
						{"open_ct_last_byte_flip", []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", tamperNonceHex, "--aad", tamperAAD}, flip(tamperSealed, len(tamperSealed)-17)},
						{"open_tag_flip", []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", tamperNonceHex, "--aad", tamperAAD}, flip(tamperSealed, len(tamperSealed)-1)},
						{"open_wrong_aad", []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", tamperNonceHex, "--aad", "fail-closed-aaD"}, tamperSealed},
						{"open_wrong_nonce", []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", "070000004041424344454648", "--aad", tamperAAD}, tamperSealed},
						{"open_truncated_15b", []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", tamperNonceHex, "--aad", tamperAAD}, tamperSealed[:15]},
						{"open_empty_0b", []string{"open", "--key-hex", tamperKeyHex, "--nonce-hex", tamperNonceHex, "--aad", tamperAAD}, []byte{}},
						{"box_bad_magic", []string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, flip(tamperBoxSealed, 3)},
						{"box_salt_flip", []string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, flip(tamperBoxSealed, 4)},
						{"box_nonce_flip", []string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, flip(tamperBoxSealed, 20)},
						{"box_ct_flip", []string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, flip(tamperBoxSealed, 32)},
						{"box_tag_flip", []string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, flip(tamperBoxSealed, len(tamperBoxSealed)-1)},
						{"box_wrong_secret", []string{"box-open", "--secret", boxSecret + "x", "--aad", boxAAD}, tamperBoxSealed},
						{"box_wrong_aad", []string{"box-open", "--secret", boxSecret, "--aad", "wrong"}, tamperBoxSealed},
						{"box_truncated_47b", []string{"box-open", "--secret", boxSecret, "--aad", boxAAD}, tamperBoxSealed[:47]},
					}
					for _, tc := range badCases {
						r, err := act.Invoke(tc.argv, tc.in)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := failClosed.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 15 tamper/truncation cases failed closed with 0 bytes stdout"}
				},
			},
		},
		{
			Name:        "cli_errors",
			Category:    CategoryAdversarial,
			Description: "Rejects invalid hex key/nonce/salt lengths, mutually exclusive --aad & --aad-hex, missing --nonce-hex, unknown subcmd (exit 2)",
			Argv:        []string{"seal", "--key-hex", "001122", "--nonce-hex", rfcNonce282},
			Stdin:       []byte("x"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "AEADCLIErrors",
				Fn: func(act oracle.Actual) oracle.Result {
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject2.Verify(act); !res.Passed {
						res.Message = "short key-hex: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad := []struct {
						label string
						argv  []string
					}{
						{"short_nonce", []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", "001122"}},
						{"missing_nonce", []string{"seal", "--key-hex", rfcKey282}},
						{"both_aad_flags", []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad", "a", "--aad-hex", "61"}},
						{"short_salt", []string{"box-seal", "--secret", "s", "--salt-hex", "0011"}},
						{"bad_counter", []string{"chacha20", "--key-hex", rfcKey232, "--nonce-hex", rfcNonce232, "--counter", "4294967296"}},
						{"unknown_subcmd", []string{"aes-gcm"}},
					}
					for _, tc := range bad {
						r, err := act.Invoke(tc.argv, []byte("x"))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 7 CLI error cases exited 2"}
				},
			},
		},

		// ---- Gate 2: Stress (N=200KB vs 10N=2MB AEAD + BOX1 scaling) ----
		{
			Name:        "stress_aead_2mb_scaling",
			Category:    CategoryStress,
			Description: "AEAD seal + open round-trip scaling on N=200 KB vs 10N=2 MB payload (PeakRSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad", "stress-aad"},
			Stdin:       largePayload,
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "AEAD2MBSealOpen",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("2MB seal exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					if len(act.Stdout) != len(largeSealed) || sha256.Sum256(act.Stdout) != largeSealedSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("2MB seal ciphertext||tag mismatch (len=%d want=%d)", len(act.Stdout), len(largeSealed))}
					}
					if act.Invoke != nil {
						op, err := act.Invoke([]string{"open", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad", "stress-aad"}, act.Stdout)
						if err != nil || op.ExitCode != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("2MB open failed: exit=%d err=%v", op.ExitCode, err)}
						}
						if len(op.Stdout) != len(largePayload) || sha256.Sum256(op.Stdout) != largePlainSHA {
							return oracle.Result{Passed: false, Message: "2MB open plaintext SHA mismatch"}
						}
					}
					return oracle.Result{Passed: true, Message: "2 MB AEAD seal + open exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"seal", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad", "stress-aad"},
					SmallStdin:   smallPayload,
					SmallTimeout: 15 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "AEAD200KBSealOpen",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 || len(act.Stdout) != len(smallSealed) || sha256.Sum256(act.Stdout) != smallSealedSHA {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("200KB seal mismatch (exit=%d len=%d)", act.ExitCode, len(act.Stdout))}
							}
							if act.Invoke != nil {
								op, err := act.Invoke([]string{"open", "--key-hex", rfcKey282, "--nonce-hex", rfcNonce282, "--aad", "stress-aad"}, act.Stdout)
								if err != nil || op.ExitCode != 0 || sha256.Sum256(op.Stdout) != smallPlainSHA {
									return oracle.Result{Passed: false, Message: "200KB open round-trip mismatch"}
								}
							}
							return oracle.Result{Passed: true, Message: "200 KB AEAD ok"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
		{
			Name:        "stress_box_2mb_scaling",
			Category:    CategoryStress,
			Description: "BOX1 box-seal + box-open scaling on N=200 KB vs 10N=2 MB payload (PeakRSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"box-seal", "--secret", boxSecret, "--aad", "box-stress"},
			Stdin:       largePayload,
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BOX2MBSealOpen",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("2MB box-seal exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					if len(act.Stdout) != 48+len(largePayload) || string(act.Stdout[:4]) != "BOX1" {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("2MB box-seal bad envelope len=%d", len(act.Stdout))}
					}
					if act.Invoke != nil {
						op, err := act.Invoke([]string{"box-open", "--secret", boxSecret, "--aad", "box-stress"}, act.Stdout)
						if err != nil || op.ExitCode != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("2MB box-open failed: exit=%d err=%v", op.ExitCode, err)}
						}
						if sha256.Sum256(op.Stdout) != largePlainSHA {
							return oracle.Result{Passed: false, Message: "2MB box-open plaintext SHA mismatch"}
						}
					}
					return oracle.Result{Passed: true, Message: "2 MB BOX1 seal + open exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"box-seal", "--secret", boxSecret, "--aad", "box-stress"},
					SmallStdin:   smallPayload,
					SmallTimeout: 15 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "BOX200KBSealOpen",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 || len(act.Stdout) != 48+len(smallPayload) || string(act.Stdout[:4]) != "BOX1" {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("200KB box-seal mismatch (exit=%d len=%d)", act.ExitCode, len(act.Stdout))}
							}
							if act.Invoke != nil {
								op, err := act.Invoke([]string{"box-open", "--secret", boxSecret, "--aad", "box-stress"}, act.Stdout)
								if err != nil || op.ExitCode != 0 || sha256.Sum256(op.Stdout) != smallPlainSHA {
									return oracle.Result{Passed: false, Message: "200KB box-open round-trip mismatch"}
								}
							}
							return oracle.Result{Passed: true, Message: "200 KB BOX1 ok"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
	}
}
