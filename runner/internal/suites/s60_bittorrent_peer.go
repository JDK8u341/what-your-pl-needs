package suites

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s60BittorrentPeer() ChallengeSuite {
	return ChallengeSuite{
		ID:              60,
		Slug:            "bittorrent-peer",
		Title:           "BitTorrent Peer Wire Client/Seeder with Bencode & Piece Hashing",
		Stage:           6,
		HostTier:        "L1+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-07", "DP-09", "DP-10"},
		Reuses:          []int{6, 12, 24, 53, 55},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "bencode_strict_and_info_hash",
					Category:    "smoke",
					Description: "Compute canonical Bencode SHA-1 info_hash and reject non-canonical Bencode encodings",
					Timeout:     8 * time.Second,
					CustomRun:   s60RunBencodeStrict,
				},
				{
					Name:        "swarm_download_and_sha1_verification",
					Category:    "conformance",
					Description: "Download multi-piece torrent from 2 seeders via HTTP tracker and verify SHA-256",
					Timeout:     15 * time.Second,
					CustomRun:   s60RunSwarmDownload,
				},
				{
					Name:        "peer_disconnect_and_byzantine_poison",
					Category:    "adversarial",
					Description: "Ban poisoned SHA-1 peer, survive disconnect, and re-fetch verified piece from honest peer",
					Timeout:     15 * time.Second,
					CustomRun:   s60RunByzantineAndDisconnect,
				},
				{
					Name:        "corrupt_torrent_and_unreachable_tracker",
					Category:    "adversarial",
					Description: "Exit non-zero cleanly on corrupt .torrent or unreachable tracker without hanging",
					Timeout:     10 * time.Second,
					CustomRun:   s60RunCorruptAndUnreachable,
				},
				{
					Name:               "stress_swarm_2mb_multi_peer_faults",
					Category:           "stress",
					Description:        "Download across four controlled wire-protocol peers, with observed poison and mid-piece disconnect recovery",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s60RunStressScaled(256 * 1024),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s60RunStressScaled(2560 * 1024),
				},
			}
		},
	}
}

func s60EncodeBencodeBytes(b []byte) []byte {
	return append([]byte(fmt.Sprintf("%d:", len(b))), b...)
}

func s60BuildTorrent(name string, pieceLen int, data []byte, trackerURL string) (torrent []byte, infoHashHex string) {
	var pieces []byte
	for off := 0; off < len(data); off += pieceLen {
		end := off + pieceLen
		if end > len(data) {
			end = len(data)
		}
		h := sha1.Sum(data[off:end])
		pieces = append(pieces, h[:]...)
	}
	// Canonical sorted keys: "length", "name", "piece length", "pieces"
	var info bytes.Buffer
	info.WriteByte('d')
	info.Write(s60EncodeBencodeBytes([]byte("length")))
	fmt.Fprintf(&info, "i%de", len(data))
	info.Write(s60EncodeBencodeBytes([]byte("name")))
	info.Write(s60EncodeBencodeBytes([]byte(name)))
	info.Write(s60EncodeBencodeBytes([]byte("piece length")))
	fmt.Fprintf(&info, "i%de", pieceLen)
	info.Write(s60EncodeBencodeBytes([]byte("pieces")))
	info.Write(s60EncodeBencodeBytes(pieces))
	info.WriteByte('e')
	infoBytes := info.Bytes()
	ih := sha1.Sum(infoBytes)

	// Top-level canonical sorted keys: "announce", "info"
	var top bytes.Buffer
	top.WriteByte('d')
	top.Write(s60EncodeBencodeBytes([]byte("announce")))
	top.Write(s60EncodeBencodeBytes([]byte(trackerURL)))
	top.Write(s60EncodeBencodeBytes([]byte("info")))
	top.Write(infoBytes)
	top.WriteByte('e')
	return top.Bytes(), hex.EncodeToString(ih[:])
}

func s60StartTracker(ctx context.Context, peerAddrs func() []string) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addrs := peerAddrs()
			var compact []byte
			for _, a := range addrs {
				_, pStr, err := net.SplitHostPort(a)
				if err != nil {
					continue
				}
				p, err := strconv.Atoi(pStr)
				if err != nil {
					continue
				}
				var entry [6]byte
				copy(entry[:4], net.ParseIP("127.0.0.1").To4())
				binary.BigEndian.PutUint16(entry[4:6], uint16(p))
				compact = append(compact, entry[:]...)
			}
			var body bytes.Buffer
			body.WriteByte('d')
			body.Write(s60EncodeBencodeBytes([]byte("peers")))
			body.Write(s60EncodeBencodeBytes(compact))
			body.WriteByte('e')
			w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
			w.WriteHeader(200)
			_, _ = w.Write(body.Bytes())
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	stop := func() {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}
	go func() {
		if ctx != nil {
			<-ctx.Done()
			stop()
		}
	}()
	return "http://" + ln.Addr().String() + "/announce", stop, nil
}

type s60DownloadJSON struct {
	OK          bool   `json:"ok"`
	InfoHash    string `json:"info_hash"`
	Pieces      int    `json:"pieces"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	BannedPeers int    `json:"banned_peers"`
}

func s60RunBencodeStrict(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s60-ben-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	data := bytes.Repeat([]byte("BT_HASH_CHECK_"), 4096)
	tor, wantIH := s60BuildTorrent("sample.bin", 32*1024, data, "http://127.0.0.1:9/announce")
	torPath := filepath.Join(dir, "ok.torrent")
	_ = os.WriteFile(torPath, tor, 0o644)

	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "bencode-hash", torPath), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	peak := out.PeakRSSBytes
	var parsed struct {
		InfoHash string `json:"info_hash"`
		Length   int64  `json:"length"`
		Pieces   int    `json:"pieces"`
	}
	if out.StartErr != nil || out.ExitCode != 0 || json.Unmarshal(out.Stdout, &parsed) != nil || parsed.InfoHash != wantIH || parsed.Length != int64(len(data)) {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("bencode-hash mismatch: exit=%d out=%s want=%s", out.ExitCode, string(out.Stdout), wantIH)}
	}

	// Non-canonical unsorted dict keys -> must exit non-zero
	badTor := filepath.Join(dir, "bad_order.torrent")
	_ = os.WriteFile(badTor, []byte("d4:info1:x8:announce1:ye"), 0o644)
	outBad := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "bencode-hash", badTor), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outBad.PeakRSSBytes > peak {
		peak = outBad.PeakRSSBytes
	}
	if outBad.ExitCode == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: "non-canonical bencode was not rejected"}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "canonical bencode info_hash + strict rejection verified"}
}

func s60RunSwarmDownload(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s60-swarm-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	data := make([]byte, 256*1024)
	for i := range data {
		data[i] = byte((i*53 + 11) & 0xFF)
	}
	wantSum := sha256.Sum256(data)
	wantHex := hex.EncodeToString(wantSum[:])

	dataPath := filepath.Join(dir, "src.bin")
	_ = os.WriteFile(dataPath, data, 0o644)

	var seedAddrs []string
	trURL, stopTr, err := s60StartTracker(ctx.Ctx, func() []string { return seedAddrs })
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopTr()

	torBytes, wantIH := s60BuildTorrent("src.bin", 32*1024, data, trURL)
	torPath := filepath.Join(dir, "test.torrent")
	_ = os.WriteFile(torPath, torBytes, 0o644)

	var procs []ManagedProc
	var peak uint64
	stopAll := func() {
		for _, p := range procs {
			o := s6StopGracefully(p, 2*time.Second)
			if o.PeakRSSBytes > peak {
				peak = o.PeakRSSBytes
			}
		}
	}
	for i := 0; i < 2; i++ {
		p, perr := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "seed", "--torrent", torPath, "--file", dataPath, "--listen", "127.0.0.1:0"),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if perr != nil {
			stopAll()
			return CustomRunResult{Passed: false, Message: perr.Error()}
		}
		procs = append(procs, p)
		a, werr := s6WaitReady(p, 5*time.Second)
		if werr != nil {
			stopAll()
			return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: len(procs), Message: werr.Error()}
		}
		seedAddrs = append(seedAddrs, a)
	}

	outFile := filepath.Join(dir, "out.bin")
	dlOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "download", "--torrent", torPath, "--out", outFile, "--tracker", trURL, "--timeout-ms", "12000"), ctx.WorkDir, ctx.Env, nil, 13*time.Second)
	if dlOut.PeakRSSBytes > peak {
		peak = dlOut.PeakRSSBytes
	}
	stopAll()

	var dj s60DownloadJSON
	if dlOut.StartErr != nil || dlOut.ExitCode != 0 || json.Unmarshal(dlOut.Stdout, &dj) != nil || !dj.OK || dj.InfoHash != wantIH || dj.SHA256 != wantHex {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("download failed: exit=%d out=%s stderr=%s", dlOut.ExitCode, string(dlOut.Stdout), string(dlOut.Stderr))}
	}
	gotBytes, _ := os.ReadFile(outFile)
	if !bytes.Equal(gotBytes, data) {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: "downloaded file content mismatch"}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3, Message: "2-seeder BitTorrent download + SHA-256 verified"}
}

func s60RunByzantineAndDisconnect(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s60-byz-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	data := make([]byte, 256*1024)
	for i := range data {
		data[i] = byte((i*71 + 9) & 0xFF)
	}
	wantSum := sha256.Sum256(data)
	wantHex := hex.EncodeToString(wantSum[:])
	goodPath := filepath.Join(dir, "good.bin")
	_ = os.WriteFile(goodPath, data, 0o644)

	badData := append([]byte(nil), data...)
	for p := 0; p < len(badData); p += 32 * 1024 {
		badData[p] ^= 0xFF
	}
	badPath := filepath.Join(dir, "bad.bin")
	_ = os.WriteFile(badPath, badData, 0o644)

	var peersMu sync.Mutex
	var peerAddrs []string
	setPeers := func(addrs []string) {
		peersMu.Lock()
		peerAddrs = append([]string(nil), addrs...)
		peersMu.Unlock()
	}
	getPeers := func() []string {
		peersMu.Lock()
		out := append([]string(nil), peerAddrs...)
		peersMu.Unlock()
		return out
	}
	trURL, stopTr, err := s60StartTracker(ctx.Ctx, getPeers)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopTr()

	torBytes, _ := s60BuildTorrent("adv.bin", 32*1024, data, trURL)
	torPath := filepath.Join(dir, "adv.torrent")
	_ = os.WriteFile(torPath, torBytes, 0o644)

	// Start 1 honest seeder, 1 poisoned seeder, and 1 seeder we will kill shortly after start
	pGood, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "seed", "--torrent", torPath, "--file", goodPath, "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	aGood, err := s6WaitReady(pGood, 5*time.Second)
	if err != nil {
		_ = s6StopGracefully(pGood, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	pBad, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "seed", "--torrent", torPath, "--file", badPath, "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		_ = s6StopGracefully(pGood, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	aBad, err := s6WaitReady(pBad, 5*time.Second)
	if err != nil {
		_ = s6StopGracefully(pGood, 2*time.Second)
		_ = s6StopGracefully(pBad, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	pDrop, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "seed", "--torrent", torPath, "--file", goodPath, "--listen", "127.0.0.1:0"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		_ = s6StopGracefully(pGood, 2*time.Second)
		_ = s6StopGracefully(pBad, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	aDrop, err := s6WaitReady(pDrop, 5*time.Second)
	if err != nil {
		_ = s6StopGracefully(pGood, 2*time.Second)
		_ = s6StopGracefully(pBad, 2*time.Second)
		_ = s6StopGracefully(pDrop, 2*time.Second)
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	// Phase 1: Poisoned-peer rejection with ONLY pBad in tracker peer list.
	setPeers([]string{aBad})
	badOutFile := filepath.Join(dir, "bad_out.bin")
	dlBad := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "download", "--torrent", torPath, "--out", badOutFile, "--tracker", trURL, "--timeout-ms", "4000"), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	peak := dlBad.PeakRSSBytes
	if dlBad.StartErr != nil || dlBad.TimedOut || dlBad.ExitCode == 0 || !strings.Contains(strings.ToLower(string(dlBad.Stderr)), "banned") {
		oGood := s6StopGracefully(pGood, 2*time.Second)
		oBad := s6StopGracefully(pBad, 2*time.Second)
		_ = pDrop.Kill()
		oDrop := pDrop.Wait(2 * time.Second)
		if oGood.PeakRSSBytes > peak {
			peak = oGood.PeakRSSBytes
		}
		if oBad.PeakRSSBytes > peak {
			peak = oBad.PeakRSSBytes
		}
		if oDrop.PeakRSSBytes > peak {
			peak = oDrop.PeakRSSBytes
		}
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 4, Message: fmt.Sprintf("poisoned peer was not rejected/banned: timedOut=%v exit=%d err=%v out=%s stderr=%s", dlBad.TimedOut, dlBad.ExitCode, dlBad.StartErr, string(dlBad.Stdout), string(dlBad.Stderr))}
	}

	// Phase 2: Mid-transfer disconnect + recovery using pDrop (killed after 40ms) and surviving pGood.
	setPeers([]string{aDrop, aGood})
	killTimer := time.AfterFunc(40*time.Millisecond, func() { _ = pDrop.Kill() })
	outFile := filepath.Join(dir, "out.bin")
	dlOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "download", "--torrent", torPath, "--out", outFile, "--tracker", trURL, "--timeout-ms", "12000"), ctx.WorkDir, ctx.Env, nil, 13*time.Second)
	killTimer.Stop()
	oGood := s6StopGracefully(pGood, 2*time.Second)
	oBad := s6StopGracefully(pBad, 2*time.Second)
	_ = pDrop.Kill()
	oDrop := pDrop.Wait(2 * time.Second)
	if dlOut.PeakRSSBytes > peak {
		peak = dlOut.PeakRSSBytes
	}
	if oGood.PeakRSSBytes > peak {
		peak = oGood.PeakRSSBytes
	}
	if oBad.PeakRSSBytes > peak {
		peak = oBad.PeakRSSBytes
	}
	if oDrop.PeakRSSBytes > peak {
		peak = oDrop.PeakRSSBytes
	}

	var dj s60DownloadJSON
	if dlOut.StartErr != nil || dlOut.ExitCode != 0 || json.Unmarshal(dlOut.Stdout, &dj) != nil || !dj.OK || dj.SHA256 != wantHex {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 5, Message: fmt.Sprintf("mid-transfer disconnect recovery failed: exit=%d err=%v out=%s stderr=%s", dlOut.ExitCode, dlOut.StartErr, string(dlOut.Stdout), string(dlOut.Stderr))}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 5, Message: "poisoned peer banned cleanly, mid-transfer peer disconnect survived, and verified file recovered"}
}

func s60RunCorruptAndUnreachable(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s60-err-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	badTor := filepath.Join(dir, "corrupt.torrent")
	_ = os.WriteFile(badTor, []byte("not-bencode"), 0o644)
	outCorrupt := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "download", "--torrent", badTor, "--out", filepath.Join(dir, "o1.bin"), "--timeout-ms", "2000"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	peak := outCorrupt.PeakRSSBytes
	if outCorrupt.TimedOut || outCorrupt.ExitCode == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: "corrupt torrent was not rejected"}
	}

	torBytes, _ := s60BuildTorrent("x.bin", 32*1024, bytes.Repeat([]byte{'X'}, 32*1024), "http://127.0.0.1:1/announce")
	unreachTor := filepath.Join(dir, "unreach.torrent")
	_ = os.WriteFile(unreachTor, torBytes, 0o644)
	outUnreach := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "download", "--torrent", unreachTor, "--out", filepath.Join(dir, "o2.bin"), "--timeout-ms", "1500"), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	if outUnreach.PeakRSSBytes > peak {
		peak = outUnreach.PeakRSSBytes
	}
	if outUnreach.TimedOut || outUnreach.ExitCode == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: "unreachable tracker did not exit non-zero cleanly"}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "corrupt torrent and unreachable tracker rejected cleanly"}
}

// Four independent BEP 3 fixtures expose distinct availability. The honest
// peers announce HAVE for pieces 0 and 1 only once their corresponding fault
// is observed. The downloader is otherwise free to schedule blocks and peers
// in any order. Thus a fast clean peer cannot accidentally bypass either fault.
func s60RunStressScaled(fileBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s60-stress-%d", time.Now().UnixNano()))
		if e := os.MkdirAll(dir, 0755); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		defer os.RemoveAll(dir)
		data := make([]byte, fileBytes)
		rng := s7NewSplitMix64(6032)
		for i := 0; i < len(data); i += 8 {
			v := rng.next()
			for j := 0; j < 8 && i+j < len(data); j++ {
				data[i+j] = byte(v >> uint(j*8))
			}
		}
		want := sha256.Sum256(data)
		var peerAddrs []string
		var peersMu sync.Mutex
		trURL, stopTr, err := s60StartTracker(ctx.Ctx, func() []string { peersMu.Lock(); defer peersMu.Unlock(); return append([]string(nil), peerAddrs...) })
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer stopTr()
		tor, infoHash := s60BuildTorrent("stress.bin", 32*1024, data, trURL)
		rawHash, e := hex.DecodeString(infoHash)
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		torPath := filepath.Join(dir, "stress.torrent")
		if e = os.WriteFile(torPath, tor, 0644); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		stop := make(chan struct{})
		defer close(stop)
		badReady, dropReady := make(chan struct{}), make(chan struct{})
		var badOnce, dropOnce sync.Once
		var poisonBytes, cutBytes atomic.Int64
		var poisoned [32 * 1024]bool
		var poisonMu sync.Mutex
		// Listen and register addresses before starting the SUT.
		for peer := 0; peer < 4; peer++ {
			ln, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				return CustomRunResult{Message: e.Error()}
			}
			defer ln.Close()
			peersMu.Lock()
			peerAddrs = append(peerAddrs, ln.Addr().String())
			peersMu.Unlock()
			go func(ln net.Listener, mode int) {
				for {
					c, e := ln.Accept()
					if e != nil {
						return
					}
					go func(c net.Conn) {
						defer c.Close()
						done := make(chan struct{})
						defer close(done)
						go func() {
							select {
							case <-stop:
								_ = c.Close()
							case <-done:
							}
						}()
						_ = c.SetDeadline(time.Now().Add(22 * time.Second))
						var hs [68]byte
						if _, e := io.ReadFull(c, hs[:]); e != nil || hs[0] != 19 || string(hs[1:20]) != "BitTorrent protocol" || !bytes.Equal(hs[28:48], rawHash) {
							return
						}
						copy(hs[48:], []byte(fmt.Sprintf("-WYPN00-%012d", mode)))
						if _, e = c.Write(hs[:]); e != nil {
							return
						}
						pieces := len(data) / (32 * 1024)
						var writeMu sync.Mutex
						send := func(id byte, p []byte) error {
							writeMu.Lock()
							defer writeMu.Unlock()
							buf := make([]byte, 5+len(p))
							binary.BigEndian.PutUint32(buf[:4], uint32(1+len(p)))
							buf[4] = id
							copy(buf[5:], p)
							_, e := io.Copy(c, bytes.NewReader(buf))
							return e
						}
						bf := make([]byte, (pieces+7)/8)
						for i := 0; i < pieces; i++ {
							if (mode == 0 && i == 0) || (mode == 1 && i == 1) || (mode >= 2 && i >= 2) {
								bf[i/8] |= 1 << uint(7-i%8)
							}
						}
						if e = send(5, bf); e != nil {
							return
						}
						if mode >= 2 {
							go func() {
								var bad, drop <-chan struct{} = badReady, dropReady
								for bad != nil || drop != nil {
									var idx uint32
									select {
									case <-bad:
										idx = 0
										bad = nil
									case <-drop:
										idx = 1
										drop = nil
									case <-done:
										return
									case <-stop:
										return
									}
									var b [4]byte
									binary.BigEndian.PutUint32(b[:], idx)
									if send(4, b[:]) != nil {
										return
									}
								}
							}()
						}
						var hdr [4]byte
						for {
							if _, e = io.ReadFull(c, hdr[:]); e != nil {
								return
							}
							sz := int(binary.BigEndian.Uint32(hdr[:]))
							if sz == 0 {
								continue
							}
							if sz < 1 || sz > 1<<20 {
								return
							}
							msg := make([]byte, sz)
							if _, e = io.ReadFull(c, msg); e != nil {
								return
							}
							switch msg[0] {
							case 2:
								if send(1, nil) != nil {
									return
								}
							case 6:
								if len(msg) != 13 {
									return
								}
								idx := int(binary.BigEndian.Uint32(msg[1:5]))
								begin := int(binary.BigEndian.Uint32(msg[5:9]))
								n := int(binary.BigEndian.Uint32(msg[9:13]))
								if idx < 0 || idx >= pieces || begin < 0 || n <= 0 || begin+n > 32*1024 {
									return
								}
								if mode == 0 && idx != 0 || mode == 1 && idx != 1 {
									return
								}
								if mode >= 2 && idx < 2 {
									var ch <-chan struct{} = badReady
									if idx == 1 {
										ch = dropReady
									}
									select {
									case <-ch:
									default:
										return
									}
								}
								p := make([]byte, 8+n)
								copy(p[:8], msg[1:9])
								copy(p[8:], data[idx*32*1024+begin:idx*32*1024+begin+n])
								if mode == 1 {
									// Send a real truncated piece frame, then close this connection.
									buf := make([]byte, 13+n/2)
									binary.BigEndian.PutUint32(buf[:4], uint32(9+n))
									buf[4] = 7
									copy(buf[5:], p[:8+n/2])
									if sent, e := io.Copy(c, bytes.NewReader(buf)); e == nil && sent > 13 {
										cutBytes.Add(sent - 13)
										dropOnce.Do(func() { close(dropReady) })
									}
									return
								}
								if mode == 0 {
									for j := 8; j < len(p); j++ {
										p[j] ^= 0xFF
									}
								}
								if send(7, p) != nil {
									return
								}
								if mode == 0 {
									poisonMu.Lock()
									var fresh int64
									for j := begin; j < begin+n; j++ {
										if !poisoned[j] {
											poisoned[j] = true
											fresh++
										}
									}
									poisonMu.Unlock()
									if poisonBytes.Add(fresh) >= 32*1024 {
										badOnce.Do(func() { close(badReady) })
									}
								}
							}
						}
					}(c)
				}
			}(ln, peer)
		}
		outFile := filepath.Join(dir, "out.bin")
		dl := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "download", "--torrent", torPath, "--out", outFile, "--tracker", trURL, "--timeout-ms", "22000"), ctx.WorkDir, ctx.Env, nil, 24*time.Second)
		res := CustomRunResult{Duration: time.Since(start), PeakRSSBytes: dl.PeakRSSBytes, InvocationCount: 1}
		disk, e := os.ReadFile(outFile)
		var dj s60DownloadJSON
		if e != nil || sha256.Sum256(disk) != want || dl.StartErr != nil || dl.ExitCode != 0 || json.Unmarshal(dl.Stdout, &dj) != nil || !dj.OK || dj.Bytes != int64(fileBytes) || dj.SHA256 != hex.EncodeToString(want[:]) || dj.BannedPeers < 1 || poisonBytes.Load() < 32*1024 || cutBytes.Load() == 0 {
			res.Message = fmt.Sprintf("swarm failed: poison=%d cut=%d exit=%d disk=%v out=%s stderr=%s", poisonBytes.Load(), cutBytes.Load(), dl.ExitCode, e, dl.Stdout, dl.Stderr)
			return res
		}
		res.Passed = true
		res.Message = fmt.Sprintf("%d bytes exact on disk, corrupt piece sent=%d bytes, real mid-piece disconnect=%d payload bytes; banned=%d", fileBytes, poisonBytes.Load(), cutBytes.Load(), dj.BannedPeers)
		return res
	}
}
