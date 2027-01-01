package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/gitx"
)

func fatalUsage(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}

func fatalErr(err error) {
	fmt.Fprintln(os.Stderr, err.Error())
	os.Exit(1)
}

func main() {
	args := os.Args[1:]
	workDir := "."
	for len(args) >= 2 && args[0] == "-C" {
		workDir = args[1]
		args = args[2:]
	}
	if len(args) == 0 {
		fatalUsage("usage: 78-git-pack [-C <dir>] <subcommand> [args]")
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "init":
		if len(rest) != 0 {
			fatalUsage("usage: init")
		}
		r, err := gitx.InitRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		r.Close()
		fmt.Printf("Initialized empty Git repository in %s\n", filepath.Join(workDir, ".git"))

	case "hash-object":
		writeObj := false
		objTypeStr := "blob"
		var filePath string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-w":
				writeObj = true
			case "-t":
				if i+1 >= len(rest) {
					fatalUsage("hash-object -t requires type")
				}
				objTypeStr = rest[i+1]
				i++
			default:
				if strings.HasPrefix(rest[i], "-") {
					fatalUsage("unknown flag: " + rest[i])
				}
				filePath = rest[i]
			}
		}
		if filePath == "" {
			fatalUsage("usage: hash-object [-w] [-t type] <file>")
		}
		typ, err := gitx.ParseObjectType(objTypeStr)
		if err != nil {
			fatalErr(err)
		}
		full := filePath
		if !filepath.IsAbs(full) {
			full = filepath.Join(workDir, filePath)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			fatalErr(err)
		}
		if writeObj {
			r, err := gitx.OpenRepo(workDir)
			if err != nil {
				fatalErr(err)
			}
			defer r.Close()
			oid, err := r.Store.WriteLooseObject(typ, data)
			if err != nil {
				fatalErr(err)
			}
			fmt.Println(oid.Hex())
		} else {
			fmt.Println(gitx.HashObject(typ, data).Hex())
		}

	case "cat-file":
		mode := ""
		oidStr := ""
		for _, a := range rest {
			switch a {
			case "-p", "-t", "-s":
				mode = a
			default:
				if strings.HasPrefix(a, "-") {
					fatalUsage("unknown flag: " + a)
				}
				oidStr = a
			}
		}
		if mode == "" || oidStr == "" {
			fatalUsage("usage: cat-file (-p|-t|-s) <oid>")
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		oid, err := r.ResolveRev(oidStr)
		if err != nil {
			fatalErr(err)
		}
		typ, data, err := r.Store.ReadObject(oid)
		if err != nil {
			fatalErr(err)
		}
		switch mode {
		case "-t":
			fmt.Println(typ.String())
		case "-s":
			fmt.Println(string(coreio.FormatIntDecimal(int64(len(data)))))
		case "-p":
			fmt.Print(gitx.PrettyPrintObject(typ, data))
		}

	case "add":
		if len(rest) == 0 {
			fatalUsage("usage: add <path>...")
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		if err := r.Add(rest); err != nil {
			fatalErr(err)
		}

	case "write-tree":
		if len(rest) != 0 {
			fatalUsage("usage: write-tree")
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		oid, err := r.WriteTree()
		if err != nil {
			fatalErr(err)
		}
		fmt.Println(oid.Hex())

	case "commit-tree":
		if len(rest) == 0 {
			fatalUsage("usage: commit-tree <tree> [-p <parent>]... -m <msg>")
		}
		treeStr := ""
		var parentStrs []string
		msg := ""
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-p":
				if i+1 >= len(rest) {
					fatalUsage("commit-tree -p requires parent oid")
				}
				parentStrs = append(parentStrs, rest[i+1])
				i++
			case "-m":
				if i+1 >= len(rest) {
					fatalUsage("commit-tree -m requires message")
				}
				msg = rest[i+1]
				i++
			default:
				if strings.HasPrefix(rest[i], "-") {
					fatalUsage("unknown flag: " + rest[i])
				}
				treeStr = rest[i]
			}
		}
		if treeStr == "" || msg == "" {
			fatalUsage("usage: commit-tree <tree> [-p <parent>]... -m <msg>")
		}
		treeOID, err := gitx.ParseOID(treeStr)
		if err != nil {
			fatalErr(err)
		}
		var parents []gitx.OID
		for _, ps := range parentStrs {
			po, err := gitx.ParseOID(ps)
			if err != nil {
				fatalErr(err)
			}
			parents = append(parents, po)
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		cid, err := r.CommitTree(treeOID, parents, msg)
		if err != nil {
			fatalErr(err)
		}
		fmt.Println(cid.Hex())

	case "commit":
		msg := ""
		for i := 0; i < len(rest); i++ {
			if rest[i] == "-m" {
				if i+1 >= len(rest) {
					fatalUsage("commit -m requires message")
				}
				msg = rest[i+1]
				i++
			} else {
				fatalUsage("unknown flag: " + rest[i])
			}
		}
		if msg == "" {
			fatalUsage("usage: commit -m <msg>")
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		cid, err := r.Commit(msg)
		if err != nil {
			fatalErr(err)
		}
		fmt.Println(cid.Hex())

	case "status":
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		rep, err := r.Status()
		if err != nil {
			fatalErr(err)
		}
		fmt.Printf("On branch %s\n", rep.Branch)
		if len(rep.Staged) > 0 {
			fmt.Println("Changes to be committed:")
			for _, s := range rep.Staged {
				fmt.Printf("\t%s\n", s)
			}
		}
		if len(rep.Modified) > 0 {
			fmt.Println("Changes not staged for commit:")
			for _, s := range rep.Modified {
				fmt.Printf("\t%s\n", s)
			}
		}
		if len(rep.Untracked) > 0 {
			fmt.Println("Untracked files:")
			for _, s := range rep.Untracked {
				fmt.Printf("\t%s\n", s)
			}
		}

	case "diff":
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		d, err := r.Diff()
		if err != nil {
			fatalErr(err)
		}
		fmt.Print(d)

	case "log":
		oneline := false
		for _, a := range rest {
			if a == "--oneline" {
				oneline = true
			} else {
				fatalUsage("unknown flag: " + a)
			}
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		entries, err := r.Log()
		if err != nil {
			fatalErr(err)
		}
		for _, e := range entries {
			firstLine := strings.TrimSpace(strings.Split(e.Commit.Message, "\n")[0])
			if oneline {
				fmt.Printf("%s %s\n", e.OID.Hex()[:7], firstLine)
			} else {
				fmt.Printf("commit %s\nAuthor: %s\n\n    %s\n\n", e.OID.Hex(), e.Commit.Author, firstLine)
			}
		}

	case "branch":
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		if len(rest) == 0 {
			branches, cur, err := r.ListBranches()
			if err != nil {
				fatalErr(err)
			}
			for _, b := range branches {
				if b == cur {
					fmt.Printf("* %s\n", b)
				} else {
					fmt.Printf("  %s\n", b)
				}
			}
		} else if len(rest) == 1 && !strings.HasPrefix(rest[0], "-") {
			if err := r.CreateBranch(rest[0]); err != nil {
				fatalErr(err)
			}
		} else {
			fatalUsage("usage: branch [<name>]")
		}

	case "checkout":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
			fatalUsage("usage: checkout <ref-or-oid>")
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		if err := r.Checkout(rest[0]); err != nil {
			fatalErr(err)
		}

	case "merge-base":
		if len(rest) != 2 {
			fatalUsage("usage: merge-base <oid1> <oid2>")
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		o1, err := r.ResolveRev(rest[0])
		if err != nil {
			fatalErr(err)
		}
		o2, err := r.ResolveRev(rest[1])
		if err != nil {
			fatalErr(err)
		}
		lca, ok, err := r.MergeBase(o1, o2)
		if err != nil {
			fatalErr(err)
		}
		if !ok {
			os.Exit(1)
		}
		fmt.Println(lca.Hex())

	case "repack":
		prune := false
		for _, a := range rest {
			if a == "--prune" {
				prune = true
			} else {
				fatalUsage("unknown flag: " + a)
			}
		}
		r, err := gitx.OpenRepo(workDir)
		if err != nil {
			fatalErr(err)
		}
		defer r.Close()
		pp, _, cnt, err := r.Repack(prune)
		if err != nil {
			fatalErr(err)
		}
		fmt.Printf("Packed %d objects into %s\n", cnt, filepath.Base(pp))

	case "verify-pack":
		if len(rest) != 1 {
			fatalUsage("usage: verify-pack <pack-or-idx>")
		}
		p := rest[0]
		if !filepath.IsAbs(p) {
			p = filepath.Join(workDir, p)
		}
		cnt, err := gitx.VerifyPack(p)
		if err != nil {
			fatalErr(err)
		}
		fmt.Printf("Verified %d objects\n", cnt)

	default:
		fatalUsage("unknown subcommand: " + sub)
	}
}
