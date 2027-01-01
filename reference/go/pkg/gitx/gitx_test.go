package gitx

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crcx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wsx"
)

func TestGitxTreeTrailingSlashSortAndModes(t *testing.T) {
	// Git trailing-'/' rule: file "a-b" < dir "a" ("a/") because '-' (45) < '/' (47)!
	entries := []TreeEntry{
		{Mode: "40000", Name: "a", OID: HashObject(ObjBlob, []byte("x"))},
		{Mode: "100644", Name: "a-b", OID: HashObject(ObjBlob, []byte("y"))},
		{Mode: "100755", Name: "a0", OID: HashObject(ObjBlob, []byte("z"))},
	}
	raw := EncodeTree(entries)
	parsed, err := ParseTree(raw)
	if err != nil {
		t.Fatalf("ParseTree: %v", err)
	}
	if len(parsed) != 3 {
		t.Fatalf("want 3 entries, got %d", len(parsed))
	}
	if parsed[0].Name != "a-b" || parsed[1].Name != "a" || parsed[2].Name != "a0" {
		t.Fatalf("unexpected tree sort order: %+v", parsed)
	}
	if parsed[1].Mode != "40000" {
		t.Fatalf("want canonical directory mode 40000, got %q", parsed[1].Mode)
	}
}

func TestGitxDeepDeltaChain60LayersIterative(t *testing.T) {
	dir := t.TempDir()
	// Build a 60-layer deep chain of OBJ_OFS_DELTA manually in a Packfile v2 + .idx v2
	base := bytes.Repeat([]byte("line-payload-for-deep-delta-chain-\n"), 40)
	blobs := make([][]byte, 61)
	oids := make([]OID, 61)
	blobs[0] = base
	oids[0] = HashObject(ObjBlob, base)
	for i := 1; i <= 60; i++ {
		next := make([]byte, len(blobs[i-1]))
		copy(next, blobs[i-1])
		patch := fmt.Sprintf("PATCH_%03d", i)
		copy(next[(i*13)%len(next):], patch)
		next = append(next, []byte(fmt.Sprintf("tail_%d\n", i))...)
		blobs[i] = next
		oids[i] = HashObject(ObjBlob, next)
	}

	var packBuf []byte
	packBuf = append(packBuf, "PACK"...)
	packBuf = cborx.AppendBE32(packBuf, 2)
	packBuf = cborx.AppendBE32(packBuf, 61)

	type rec struct {
		oid OID
		off uint64
		crc uint32
	}
	recs := make([]rec, 61)
	for i := 0; i <= 60; i++ {
		off := uint64(len(packBuf))
		var ent []byte
		if i == 0 {
			comp, err := compressZlib(blobs[0])
			if err != nil {
				t.Fatal(err)
			}
			ent = append(ent, encodePackEntryHeader(uint8(ObjBlob), uint64(len(blobs[0])))...)
			ent = append(ent, comp...)
		} else {
			delta := BuildDelta(blobs[i-1], blobs[i])
			comp, err := compressZlib(delta)
			if err != nil {
				t.Fatal(err)
			}
			negOff := off - recs[i-1].off
			ent = append(ent, encodePackEntryHeader(packObjOFSDelta, uint64(len(delta)))...)
			ent = append(ent, encodeOFSDeltaOffset(negOff)...)
			ent = append(ent, comp...)
		}
		crc := crcx.SumCRC32(ent)
		packBuf = append(packBuf, ent...)
		recs[i] = rec{oid: oids[i], off: off, crc: crc}
	}
	packSHA := wsx.SHA1Sum(packBuf)
	packBuf = append(packBuf, packSHA[:]...)

	sortx.SortStable(recs, func(a, b rec) int {
		return bytes.Compare(a.oid[:], b.oid[:])
	})
	var idxBuf []byte
	idxBuf = append(idxBuf, "\xfftOc"...)
	idxBuf = cborx.AppendBE32(idxBuf, 2)
	var fan [256]uint32
	for _, r := range recs {
		fan[r.oid[0]]++
	}
	var run uint32
	for i := 0; i < 256; i++ {
		run += fan[i]
		idxBuf = cborx.AppendBE32(idxBuf, run)
	}
	for _, r := range recs {
		idxBuf = append(idxBuf, r.oid[:]...)
	}
	for _, r := range recs {
		idxBuf = cborx.AppendBE32(idxBuf, r.crc)
	}
	for _, r := range recs {
		idxBuf = cborx.AppendBE32(idxBuf, uint32(r.off))
	}
	idxBuf = append(idxBuf, packSHA[:]...)
	idxSHA := wsx.SHA1Sum(idxBuf)
	idxBuf = append(idxBuf, idxSHA[:]...)

	packPath := filepath.Join(dir, "pack-deep.pack")
	idxPath := filepath.Join(dir, "pack-deep.idx")
	if err := os.WriteFile(packPath, packBuf, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idxPath, idxBuf, 0o644); err != nil {
		t.Fatal(err)
	}

	cnt, err := VerifyPack(packPath)
	if err != nil {
		t.Fatalf("VerifyPack failed on 60-layer OFS_DELTA: %v", err)
	}
	if cnt != 61 {
		t.Fatalf("want 61 verified objects, got %d", cnt)
	}
	pair, err := OpenPackIndexPair(packPath, idxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Close()
	typ, got, ok, err := pair.ReadByOID(oids[60])
	if err != nil || !ok || typ != ObjBlob || !bytes.Equal(got, blobs[60]) {
		t.Fatalf("ReadByOID depth 60 mismatch: ok=%v typ=%v err=%v", ok, typ, err)
	}
}

func TestGitxRepoWorkflowAndLCA(t *testing.T) {
	dir := t.TempDir()
	r, err := InitRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.tmp\nignored_dir/\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "skip.tmp"), []byte("noise"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "a.txt"), []byte("alpha\n"), 0o644)

	if err := r.Add([]string{"."}); err != nil {
		t.Fatal(err)
	}
	c1, err := r.Commit("initial")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CreateBranch("feat"); err != nil {
		t.Fatal(err)
	}

	// Commit on main
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\nmain\n"), 0o644)
	if err := r.Add([]string{"README.md"}); err != nil {
		t.Fatal(err)
	}
	cMain, err := r.Commit("main work")
	if err != nil {
		t.Fatal(err)
	}

	// Switch to feat and commit
	if err := r.Checkout("feat"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "feat.txt"), []byte("feature\n"), 0o644)
	if err := r.Add([]string{"feat.txt"}); err != nil {
		t.Fatal(err)
	}
	cFeat, err := r.Commit("feat work")
	if err != nil {
		t.Fatal(err)
	}

	lca, ok, err := r.MergeBase(cMain, cFeat)
	if err != nil || !ok || lca != c1 {
		t.Fatalf("MergeBase got (%s, %v, %v), want %s", lca.Hex(), ok, err, c1.Hex())
	}

	// Status should ignore *.tmp
	st, err := r.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range st.Untracked {
		if strings.HasSuffix(u, ".tmp") {
			t.Fatalf("ignored file leaked into untracked: %v", st.Untracked)
		}
	}
}

func TestGitxBidirectionalExternalGitInterop(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not on PATH")
	}

	// Direction 1: gitx creates + commits + repacks(--prune) -> git fsck --strict --full
	dir1 := t.TempDir()
	r1, err := InitRepo(dir1)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir1, "pkg"), 0o755)
	for i := 0; i < 8; i++ {
		body := bytes.Repeat([]byte(fmt.Sprintf("block-%02d-common-payload\n", i)), 20)
		_ = os.WriteFile(filepath.Join(dir1, "pkg", "data.txt"), body, 0o644)
		_ = os.WriteFile(filepath.Join(dir1, "root.txt"), []byte(fmt.Sprintf("v%d\n", i)), 0o644)
		if err := r1.Add([]string{"."}); err != nil {
			r1.Close()
			t.Fatal(err)
		}
		if _, err := r1.Commit(fmt.Sprintf("c%d", i)); err != nil {
			r1.Close()
			t.Fatal(err)
		}
	}
	packPath, _, cnt, err := r1.Repack(true)
	r1.Close()
	if err != nil || cnt == 0 {
		t.Fatalf("Repack failed: cnt=%d err=%v", cnt, err)
	}
	if _, err := VerifyPack(packPath); err != nil {
		t.Fatalf("VerifyPack: %v", err)
	}

	cmdFsck := exec.Command(gitBin, "-C", dir1, "fsck", "--strict", "--full")
	if out, err := cmdFsck.CombinedOutput(); err != nil {
		t.Fatalf("external git fsck failed: %v\n%s", err, string(out))
	}

	// Direction 2: real git creates 60 incremental commits + git gc --aggressive --prune=now -> gitx reads & verifies
	dir2 := t.TempDir()
	runGit := func(args ...string) string {
		c := exec.Command(gitBin, append([]string{"-C", dir2}, args...)...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Tester",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	baseData := bytes.Repeat([]byte("shared-git-gc-aggressive-prefix-line\n"), 40)
	for i := 0; i < 60; i++ {
		cur := append([]byte{}, baseData...)
		cur = append(cur, []byte(fmt.Sprintf("rev=%03d\n", i))...)
		_ = os.WriteFile(filepath.Join(dir2, "big.txt"), cur, 0o644)
		runGit("add", "big.txt")
		runGit("commit", "-m", fmt.Sprintf("rev-%d", i))
	}
	runGit("gc", "--aggressive", "--prune=now")
	wantHead := runGit("rev-parse", "HEAD")

	r2, err := OpenRepo(dir2)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	logs, err := r2.Log()
	if err != nil {
		t.Fatalf("gitx Log after aggressive gc: %v", err)
	}
	if len(logs) != 60 || logs[0].OID.Hex() != wantHead {
		t.Fatalf("gitx Log mismatch: len=%d head=%s want=%s", len(logs), logs[0].OID.Hex(), wantHead)
	}
	// Verify every pack file in dir2
	packDir := filepath.Join(dir2, ".git", "objects", "pack")
	ents, _ := os.ReadDir(packDir)
	verifiedPacks := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".idx") {
			if _, err := VerifyPack(filepath.Join(packDir, e.Name())); err != nil {
				t.Fatalf("gitx VerifyPack on git gc output failed: %v", err)
			}
			verifiedPacks++
		}
	}
	if verifiedPacks == 0 {
		t.Fatalf("expected at least one packfile after git gc")
	}
}
