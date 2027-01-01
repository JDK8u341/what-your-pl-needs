package suites

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func s78GitPack() ChallengeSuite {
	return ChallengeSuite{
		ID:              78,
		Slug:            "git-pack",
		Title:           "Git-Compatible Content-Addressed Object Store & Packfile v2 Engine",
		Stage:           8,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-03", "DP-05", "DP-11", "DP-13", "DP-15"},
		Reuses:          []int{23, 26, 27, 31, 35, 41, 42, 55},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_objects_trees_commits",
					Category:    "smoke",
					Description: "init, hash-object, add, write-tree, commit-tree, and cat-file -p",
					Timeout:     15 * time.Second,
					CustomRun:   s78RunSmoke,
				},
				{
					Name:        "packfile_v2_binary_lca_and_git_interop",
					Category:    "conformance",
					Description: "40000 trailing-/ tree sort, Packfile v2 binary .pack/.idx verification, branch/checkout/merge-base LCA, and external git fsck/gc interop",
					Timeout:     45 * time.Second,
					CustomRun:   s78RunConformance,
				},
				{
					Name:        "corrupt_pack_and_bad_subcmd",
					Category:    "adversarial",
					Description: "Corrupting .pack fails verify-pack (exit 1); unknown subcommand exits 2",
					Timeout:     15 * time.Second,
					CustomRun:   s78RunAdversarial,
				},
				{
					Name:               "stress_deep_delta_and_repack_1k",
					Category:           "stress",
					Description:        "10 vs 100 incremental commits + repack --prune + verify-pack + log",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s78MakeStress(50),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s78MakeStress(500),
				},
			}
		},
	}
}

func s78RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s78-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	inv := 0
	var peak uint64
	run := func(args ...string) SubprocessOutcome {
		inv++
		o := s8RunCLI(ctx, dir, nil, 10*time.Second, append([]string{"-C", dir}, args...)...)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		return o
	}

	if o := run("init"); o.ExitCode != 0 {
		return s8Fail("init failed", inv, peak, time.Since(start), o)
	}
	_ = s8WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello world\n"))
	oh := run("hash-object", "-w", "hello.txt")
	if oh.ExitCode != 0 || len(strings.TrimSpace(string(oh.Stdout))) != 40 {
		return s8Fail("hash-object failed: "+string(oh.Stdout), inv, peak, time.Since(start), oh)
	}
	if o := run("add", "hello.txt"); o.ExitCode != 0 {
		return s8Fail("add failed", inv, peak, time.Since(start), o)
	}
	ot := run("write-tree")
	if ot.ExitCode != 0 {
		return s8Fail("write-tree failed", inv, peak, time.Since(start), ot)
	}
	treeOID := strings.TrimSpace(string(ot.Stdout))
	oc := run("commit-tree", treeOID, "-m", "initial")
	if oc.ExitCode != 0 {
		return s8Fail("commit-tree failed", inv, peak, time.Since(start), oc)
	}
	ocf := run("cat-file", "-p", strings.TrimSpace(string(oc.Stdout)))
	if ocf.ExitCode != 0 || !strings.Contains(string(ocf.Stdout), "tree "+treeOID) {
		return s8Fail("cat-file -p mismatch: "+string(ocf.Stdout), inv, peak, time.Since(start), ocf)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s78VerifyPackV2PureGo(packPath, idxPath string) error {
	pb, err := os.ReadFile(packPath)
	if err != nil || len(pb) < 32 {
		return fmt.Errorf("invalid pack file %s", packPath)
	}
	if string(pb[0:4]) != "PACK" || binary.BigEndian.Uint32(pb[4:8]) != 2 {
		return fmt.Errorf("bad PACK header")
	}
	pSum := sha1.Sum(pb[:len(pb)-20])
	if !bytes.Equal(pSum[:], pb[len(pb)-20:]) {
		return fmt.Errorf("pack trailing SHA-1 mismatch")
	}
	ib, err := os.ReadFile(idxPath)
	if err != nil || len(ib) < 8+256*4+40 {
		return fmt.Errorf("invalid idx file %s", idxPath)
	}
	if string(ib[0:4]) != "\xfftOc" || binary.BigEndian.Uint32(ib[4:8]) != 2 {
		return fmt.Errorf("bad idx v2 header")
	}
	iSum := sha1.Sum(ib[:len(ib)-20])
	if !bytes.Equal(iSum[:], ib[len(ib)-20:]) {
		return fmt.Errorf("idx trailing SHA-1 mismatch")
	}
	if !bytes.Equal(pSum[:], ib[len(ib)-40:len(ib)-20]) {
		return fmt.Errorf("idx pack checksum mismatch")
	}
	return nil
}

func s78RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s78-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	inv := 0
	var peak uint64
	run := func(repo string, args ...string) SubprocessOutcome {
		inv++
		o := s8RunCLI(ctx, repo, nil, 15*time.Second, append([]string{"-C", repo}, args...)...)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		return o
	}

	if o := run(dir, "init"); o.ExitCode != 0 {
		return s8Fail("init failed", inv, peak, time.Since(start), o)
	}
	// Test Git trailing-'/' tree sort: file "a-b" vs dir "a" vs file "a0"
	_ = s8WriteFile(filepath.Join(dir, "a-b"), []byte("dash\n"))
	_ = s8WriteFile(filepath.Join(dir, "a", "inside.txt"), []byte("dir\n"))
	_ = s8WriteFile(filepath.Join(dir, "a0"), []byte("zero\n"))
	_ = s8WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.ignored\n"))
	_ = s8WriteFile(filepath.Join(dir, "junk.ignored"), []byte("skip\n"))

	if o := run(dir, "add", "."); o.ExitCode != 0 {
		return s8Fail("add failed", inv, peak, time.Since(start), o)
	}
	oc1 := run(dir, "commit", "-m", "base")
	if oc1.ExitCode != 0 {
		return s8Fail("commit 1 failed", inv, peak, time.Since(start), oc1)
	}
	c1 := strings.TrimSpace(string(oc1.Stdout))

	if o := run(dir, "branch", "side"); o.ExitCode != 0 {
		return s8Fail("branch failed", inv, peak, time.Since(start), o)
	}
	_ = s8WriteFile(filepath.Join(dir, "main.txt"), []byte("main branch\n"))
	_ = run(dir, "add", "main.txt")
	ocMain := run(dir, "commit", "-m", "main commit")
	cMain := strings.TrimSpace(string(ocMain.Stdout))

	if o := run(dir, "checkout", "side"); o.ExitCode != 0 {
		return s8Fail("checkout side failed", inv, peak, time.Since(start), o)
	}
	_ = s8WriteFile(filepath.Join(dir, "side.txt"), []byte("side branch\n"))
	_ = run(dir, "add", "side.txt")
	ocSide := run(dir, "commit", "-m", "side commit")
	cSide := strings.TrimSpace(string(ocSide.Stdout))

	olca := run(dir, "merge-base", cMain, cSide)
	if olca.ExitCode != 0 || strings.TrimSpace(string(olca.Stdout)) != c1 {
		return s8Fail(fmt.Sprintf("merge-base got %q want %q", strings.TrimSpace(string(olca.Stdout)), c1), inv, peak, time.Since(start), olca)
	}

	if o := run(dir, "repack", "--prune"); o.ExitCode != 0 {
		return s8Fail("repack --prune failed", inv, peak, time.Since(start), o)
	}
	packDir := filepath.Join(dir, ".git", "objects", "pack")
	ents, _ := os.ReadDir(packDir)
	var packPath, idxPath string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".pack") {
			packPath = filepath.Join(packDir, e.Name())
		}
		if strings.HasSuffix(e.Name(), ".idx") {
			idxPath = filepath.Join(packDir, e.Name())
		}
	}
	if packPath == "" || idxPath == "" {
		return CustomRunResult{Message: "missing .pack/.idx after repack", PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
	}
	if err := s78VerifyPackV2PureGo(packPath, idxPath); err != nil {
		return CustomRunResult{Message: err.Error(), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
	}
	if ov := run(dir, "verify-pack", packPath); ov.ExitCode != 0 {
		return s8Fail("verify-pack failed", inv, peak, time.Since(start), ov)
	}

	// Optional external git bidirectional check if git is on PATH
	if gitBin, err := exec.LookPath("git"); err == nil {
		fsck := exec.Command(gitBin, "-C", dir, "fsck", "--strict", "--full")
		if out, err := fsck.CombinedOutput(); err != nil {
			return CustomRunResult{Message: fmt.Sprintf("external git fsck failed: %v\n%s", err, string(out)), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
		}

		dir2 := filepath.Join(dir, "extgit")
		_ = os.MkdirAll(dir2, 0o755)
		runGit := func(args ...string) {
			c := exec.Command(gitBin, append([]string{"-C", dir2}, args...)...)
			c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=a@b.c", "GIT_COMMITTER_NAME=A", "GIT_COMMITTER_EMAIL=a@b.c")
			if o, err := c.CombinedOutput(); err != nil {
				panic(fmt.Sprintf("git %v: %v %s", args, err, string(o)))
			}
		}
		runGit("init", "-b", "main")
		base := bytes.Repeat([]byte("deep-delta-chain-line\n"), 30)
		for i := 0; i < 55; i++ {
			cur := append(append([]byte{}, base...), []byte(fmt.Sprintf("v=%03d\n", i))...)
			_ = s8WriteFile(filepath.Join(dir2, "chain.txt"), cur)
			runGit("add", "chain.txt")
			runGit("commit", "-m", fmt.Sprintf("c%d", i))
		}
		runGit("gc", "--aggressive", "--prune=now")

		olog := run(dir2, "log", "--oneline")
		if olog.ExitCode != 0 || len(strings.Split(strings.TrimSpace(string(olog.Stdout)), "\n")) != 55 {
			return s8Fail("git-pack failed reading git gc --aggressive 55-layer pack", inv, peak, time.Since(start), olog)
		}
	}

	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s78RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s78-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	_ = s8RunCLI(ctx, dir, nil, 10*time.Second, "-C", dir, "init")
	_ = s8WriteFile(filepath.Join(dir, "f.txt"), []byte("data\n"))
	_ = s8RunCLI(ctx, dir, nil, 10*time.Second, "-C", dir, "add", "f.txt")
	_ = s8RunCLI(ctx, dir, nil, 10*time.Second, "-C", dir, "commit", "-m", "m1")
	_ = s8RunCLI(ctx, dir, nil, 10*time.Second, "-C", dir, "repack")

	packDir := filepath.Join(dir, ".git", "objects", "pack")
	ents, _ := os.ReadDir(packDir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".pack") {
			p := filepath.Join(packDir, e.Name())
			raw, _ := os.ReadFile(p)
			if len(raw) < 5 {
				return CustomRunResult{Message: "pack missing/truncated before corruption fixture"}
			}
			raw[len(raw)-5] ^= 0xFF
			_ = os.Chmod(p, 0o644)
			_ = os.WriteFile(p, raw, 0o644)
			ov := s8RunCLI(ctx, dir, nil, 10*time.Second, "-C", dir, "verify-pack", p)
			if ov.ExitCode == 0 {
				return s8Fail("expected corrupt verify-pack to fail", 6, ov.PeakRSSBytes, time.Since(start), ov)
			}
			break
		}
	}
	ob := s8RunCLI(ctx, dir, nil, 5*time.Second, "unknown-subcmd")
	if ob.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2, got %d", ob.ExitCode), 7, ob.PeakRSSBytes, time.Since(start), ob)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: ob.PeakRSSBytes, InvocationCount: 7}
}

func s78MakeStress(nCommits int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s78-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		inv := 0
		var peak uint64
		run := func(args ...string) SubprocessOutcome {
			inv++
			o := s8RunCLI(ctx, dir, nil, 25*time.Second, append([]string{"-C", dir}, args...)...)
			peak = s7MaxU64(peak, o.PeakRSSBytes)
			return o
		}
		if o := run("init"); o.ExitCode != 0 {
			return s8Fail("init failed", inv, peak, time.Since(start), o)
		}
		base := bytes.Repeat([]byte("stress-packfile-shared-chunk-0123456789\n"), 20)
		commits := make([]string, 0, nCommits)
		expected := make([][]byte, 0, nCommits)
		for i := 0; i < nCommits; i++ {
			cur := append(append([]byte{}, base...), []byte(fmt.Sprintf("commit=%d\n", i))...)
			_ = s8WriteFile(filepath.Join(dir, "app.bin"), cur)
			if o := run("add", "app.bin"); o.ExitCode != 0 {
				return s8Fail("add failed", inv, peak, time.Since(start), o)
			}
			o := run("commit", "-m", fmt.Sprintf("step-%d", i))
			if o.ExitCode != 0 {
				return s8Fail("commit failed", inv, peak, time.Since(start), o)
			}
			commits = append(commits, strings.TrimSpace(string(o.Stdout)))
			expected = append(expected, cur)
		}
		if o := run("repack", "--prune"); o.ExitCode != 0 {
			return s8Fail("repack failed", inv, peak, time.Since(start), o)
		}
		olog := run("log", "--oneline")
		if olog.ExitCode != 0 || len(strings.Split(strings.TrimSpace(string(olog.Stdout)), "\n")) != nCommits {
			return s8Fail("log count mismatch", inv, peak, time.Since(start), olog)
		}

		packs, e := filepath.Glob(filepath.Join(dir, ".git", "objects", "pack", "*.pack"))
		if e != nil || len(packs) == 0 {
			return CustomRunResult{Message: "missing packed history"}
		}
		for _, p := range packs {
			v := run("verify-pack", p)
			if v.ExitCode != 0 {
				return s8Fail("verify-pack rejected packed history", inv, peak, time.Since(start), v)
			}
		}
		for _, i := range []int{0, nCommits - 1} {
			co := run("checkout", commits[i])
			b, e := os.ReadFile(filepath.Join(dir, "app.bin"))
			if co.ExitCode != 0 || e != nil || !bytes.Equal(b, expected[i]) {
				return s8Fail("checkout returned incorrect blob", inv, peak, time.Since(start), co)
			}
		}
		if git, err := exec.LookPath("git"); err == nil {
			fc := exec.CommandContext(ctx.Ctx, git, "-C", dir, "fsck", "--strict", "--full")
			if b, e := fc.CombinedOutput(); e != nil {
				return CustomRunResult{Message: fmt.Sprintf("git fsck failed: %v %s", e, b)}
			}
			var requests strings.Builder
			for _, h := range commits {
				fmt.Fprintf(&requests, "%s:app.bin\n", h)
			}
			cmd := exec.CommandContext(ctx.Ctx, git, "-C", dir, "cat-file", "--batch")
			cmd.Stdin = strings.NewReader(requests.String())
			raw, e := cmd.Output()
			if e != nil {
				return CustomRunResult{Message: "git could not read packed objects: " + e.Error()}
			}
			r := bufio.NewReader(bytes.NewReader(raw))
			for i, w := range expected {
				line, e := r.ReadString('\n')
				fields := strings.Fields(line)
				if e != nil || len(fields) != 3 || fields[1] != "blob" || fields[2] != fmt.Sprint(len(w)) {
					return CustomRunResult{Message: fmt.Sprintf("wrong packed blob header at commit %d", i)}
				}
				b := make([]byte, len(w))
				if _, e := io.ReadFull(r, b); e != nil || !bytes.Equal(b, w) {
					return CustomRunResult{Message: fmt.Sprintf("wrong packed file at commit %d", i)}
				}
				sep, e := r.ReadByte()
				if e != nil || sep != '\n' {
					return CustomRunResult{Message: "bad git cat-file batch framing"}
				}
			}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
	}
}
