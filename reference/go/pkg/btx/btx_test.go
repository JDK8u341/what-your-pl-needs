package btx

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
)

func TestBencodeStrictAndSwarmDownload(t *testing.T) {
	// Reject leading zero int and non-canonical dict order
	if _, err := DecodeBencode([]byte("i01e")); err == nil {
		t.Fatal("expected error for i01e")
	}
	if _, err := DecodeBencode([]byte("d1:bi1e1:ai2ee")); err == nil {
		t.Fatal("expected error for unsorted dict keys")
	}

	// Build 256 KB test file (8 pieces x 32 KB = 16 blocks > PipelineDepth)
	data := make([]byte, 256*1024)
	for i := range data {
		data[i] = byte((i * 131 + 17) & 0xFF)
	}
	const pieceLen = 32 * 1024
	var pieces []byte
	for off := 0; off < len(data); off += pieceLen {
		h := sha1.Sum(data[off : off+pieceLen])
		pieces = append(pieces, h[:]...)
	}

	dir := t.TempDir()
	dataPath := filepath.Join(dir, "source.bin")
	_ = os.WriteFile(dataPath, data, 0o644)

	// Start honest seeder + poisoned seeder
	infoVal := &BValue{
		Kind: BDict,
		Dict: []BDictPair{
			{Key: []byte("length"), Val: &BValue{Kind: BInt, Int: int64(len(data))}},
			{Key: []byte("name"), Val: &BValue{Kind: BBytes, Bytes: []byte("source.bin")}},
			{Key: []byte("piece length"), Val: &BValue{Kind: BInt, Int: pieceLen}},
			{Key: []byte("pieces"), Val: &BValue{Kind: BBytes, Bytes: pieces}},
		},
	}

	// Honest seeder
	df, _ := os.Open(dataPath)
	defer df.Close()
	seederLn, _ := net.Listen("tcp", "127.0.0.1:0")

	// Poisoned seeder (poisons every piece so whichever piece it serves triggers SHA-1 mismatch)
	badData := append([]byte(nil), data...)
	for p := 0; p*pieceLen < len(badData); p++ {
		badData[p*pieceLen] ^= 0xFF
	}
	badPath := filepath.Join(dir, "bad.bin")
	_ = os.WriteFile(badPath, badData, 0o644)
	bf, _ := os.Open(badPath)
	defer bf.Close()
	badLn, _ := net.Listen("tcp", "127.0.0.1:0")

	// Tracker HTTP server with mutex-guarded peer list
	ip4 := net.ParseIP("127.0.0.1").To4()
	var peersMu sync.Mutex
	var activePeers []string
	setPeers := func(addrs ...string) {
		peersMu.Lock()
		activePeers = append([]string(nil), addrs...)
		peersMu.Unlock()
	}

	trSrv := http1x.NewServer(http1x.HandlerFunc(func(w *http1x.ResponseWriter, r *http1x.Request) {
		peersMu.Lock()
		cur := append([]string(nil), activePeers...)
		peersMu.Unlock()
		compactPeers := make([]byte, 0, len(cur)*6)
		for _, a := range cur {
			_, portStr, _ := net.SplitHostPort(a)
			var port int
			fmt.Sscan(portStr, &port)
			var entry [6]byte
			copy(entry[0:4], ip4)
			binary.BigEndian.PutUint16(entry[4:6], uint16(port))
			compactPeers = append(compactPeers, entry[:]...)
		}
		trResp, _ := EncodeBencodeCanonical(&BValue{
			Kind: BDict,
			Dict: []BDictPair{{Key: []byte("peers"), Val: &BValue{Kind: BBytes, Bytes: compactPeers}}},
		})
		_ = w.WriteSimple(200, trResp)
	}), http1x.ServerConfig{})
	trLn, _ := net.Listen("tcp", "127.0.0.1:0")
	go func() { _ = trSrv.Serve(trLn) }()
	defer trSrv.Shutdown(time.Second)
	trackerURL := "http://" + trLn.Addr().String() + "/announce"

	torBytes, err := EncodeBencodeCanonical(&BValue{
		Kind: BDict,
		Dict: []BDictPair{
			{Key: []byte("announce"), Val: &BValue{Kind: BBytes, Bytes: []byte(trackerURL)}},
			{Key: []byte("info"), Val: infoVal},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	torPath := filepath.Join(dir, "test.torrent")
	_ = os.WriteFile(torPath, torBytes, 0o644)

	meta, err := ParseTorrent(torBytes)
	if err != nil {
		t.Fatal(err)
	}

	honestSeeder := NewSeeder(meta, df)
	go func() { _ = honestSeeder.Serve(seederLn) }()
	defer honestSeeder.Shutdown()

	badSeeder := NewSeeder(meta, bf)
	go func() { _ = badSeeder.Serve(badLn) }()
	defer badSeeder.Shutdown()

	// Phase 1: poisoned seeder only -> must ban and fail cleanly
	setPeers(badLn.Addr().String())
	badOutPath := filepath.Join(dir, "bad_out.bin")
	if _, berr := Download(DownloadOpts{
		TorrentPath: torPath,
		OutPath:     badOutPath,
		Timeout:     3 * time.Second,
	}); berr == nil {
		t.Fatalf("expected poisoned-only Download to fail with banned peer")
	} else if !strings.Contains(strings.ToLower(berr.Error()), "banned") && !strings.Contains(strings.ToLower(berr.Error()), "disconnected") {
		t.Fatalf("expected banned/disconnected error, got: %v", berr)
	}

	// Phase 2: honest seeder only -> must succeed with exact bytes and SHA-256
	setPeers(seederLn.Addr().String())
	outPath := filepath.Join(dir, "out.bin")
	stats, err := Download(DownloadOpts{
		TorrentPath: torPath,
		OutPath:     outPath,
		Timeout:     10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if !stats.OK {
		t.Fatalf("expected OK, got %+v", stats)
	}
	gotBytes, _ := os.ReadFile(outPath)
	if !bytes.Equal(gotBytes, data) {
		t.Fatalf("downloaded bytes mismatch")
	}
	wantSHA := sha256.Sum256(data)
	if stats.SHA256Hex != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("sha256 mismatch: got %s", stats.SHA256Hex)
	}
}
