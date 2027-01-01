package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/snapx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		writeErr("fs-snap: subcommand required (create | diff | verify)")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "create":
		return runCreate(rest)
	case "diff":
		return runDiff(rest)
	case "verify":
		return runVerify(rest)
	default:
		writeErr("fs-snap: unknown subcommand: " + sub)
		return 2
	}
}

func runCreate(args []string) int {
	var dir, outPath, basePath string
	var verifyHashes, ignoreHidden bool

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dir":
			if i+1 >= len(args) {
				writeErr("fs-snap create: --dir requires a path")
				return 2
			}
			i++
			dir = args[i]
		case "--out":
			if i+1 >= len(args) {
				writeErr("fs-snap create: --out requires a path")
				return 2
			}
			i++
			outPath = args[i]
		case "--base":
			if i+1 >= len(args) {
				writeErr("fs-snap create: --base requires a path")
				return 2
			}
			i++
			basePath = args[i]
		case "--verify-hashes":
			verifyHashes = true
		case "--ignore-hidden":
			ignoreHidden = true
		default:
			writeErr("fs-snap create: unknown flag: " + args[i])
			return 2
		}
	}

	if dir == "" || outPath == "" {
		writeErr("fs-snap create: --dir and --out are required")
		return 2
	}

	var baseSnap *snapx.Snapshot
	if basePath != "" {
		bData, err := os.ReadFile(basePath)
		if err != nil {
			writeErr("fs-snap create: read --base: " + err.Error())
			return 1
		}
		parsed, err := snapx.ParseSnapshotBytes(bData)
		if err != nil {
			writeErr("fs-snap create: parse --base: " + err.Error())
			return 1
		}
		baseSnap = &parsed
	}

	snap, err := snapx.CreateSnapshot(dir, snapx.SnapOptions{
		Base:         baseSnap,
		VerifyHashes: verifyHashes,
		IgnoreHidden: ignoreHidden,
	})
	if err != nil {
		writeErr("fs-snap create: " + err.Error())
		return 1
	}

	encoded, err := jsonx.EncodeCanonicalJCS(snap.ToJSON())
	if err != nil {
		writeErr("fs-snap create: encode JSON: " + err.Error())
		return 1
	}
	encoded = append(encoded, '\n')

	if outPath == "-" {
		_, _ = os.Stdout.Write(encoded)
		return 0
	}

	if err := snapx.WriteFileAtomic(outPath, encoded); err != nil {
		writeErr("fs-snap create: write --out: " + err.Error())
		return 1
	}
	_, _ = os.Stdout.WriteString(snap.MerkleRoot + "\n")
	return 0
}

func runDiff(args []string) int {
	var oldPath, newPath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--old":
			if i+1 >= len(args) {
				writeErr("fs-snap diff: --old requires a path")
				return 2
			}
			i++
			oldPath = args[i]
		case "--new":
			if i+1 >= len(args) {
				writeErr("fs-snap diff: --new requires a path")
				return 2
			}
			i++
			newPath = args[i]
		default:
			writeErr("fs-snap diff: unknown flag: " + args[i])
			return 2
		}
	}
	if oldPath == "" || newPath == "" {
		writeErr("fs-snap diff: --old and --new are required")
		return 2
	}

	oldBytes, err := os.ReadFile(oldPath)
	if err != nil {
		writeErr("fs-snap diff: read --old: " + err.Error())
		return 1
	}
	oldSnap, err := snapx.ParseSnapshotBytes(oldBytes)
	if err != nil {
		writeErr("fs-snap diff: parse --old: " + err.Error())
		return 1
	}
	newBytes, err := os.ReadFile(newPath)
	if err != nil {
		writeErr("fs-snap diff: read --new: " + err.Error())
		return 1
	}
	newSnap, err := snapx.ParseSnapshotBytes(newBytes)
	if err != nil {
		writeErr("fs-snap diff: parse --new: " + err.Error())
		return 1
	}

	rep := snapx.DiffSnapshots(oldSnap, newSnap)
	encoded, err := jsonx.EncodeCanonicalJCS(rep.ToJSON())
	if err != nil {
		writeErr("fs-snap diff: encode JSON: " + err.Error())
		return 1
	}
	_, _ = os.Stdout.Write(append(encoded, '\n'))
	return 0
}

func runVerify(args []string) int {
	var dir, snapPath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dir":
			if i+1 >= len(args) {
				writeErr("fs-snap verify: --dir requires a path")
				return 2
			}
			i++
			dir = args[i]
		case "--snap":
			if i+1 >= len(args) {
				writeErr("fs-snap verify: --snap requires a path")
				return 2
			}
			i++
			snapPath = args[i]
		default:
			writeErr("fs-snap verify: unknown flag: " + args[i])
			return 2
		}
	}
	if dir == "" || snapPath == "" {
		writeErr("fs-snap verify: --dir and --snap are required")
		return 2
	}

	snapBytes, err := os.ReadFile(snapPath)
	if err != nil {
		writeErr("fs-snap verify: read --snap: " + err.Error())
		return 1
	}
	snap, err := snapx.ParseSnapshotBytes(snapBytes)
	if err != nil {
		writeErr("fs-snap verify: parse --snap: " + err.Error())
		return 1
	}

	rep, err := snapx.VerifySnapshot(dir, snap)
	if err != nil {
		writeErr("fs-snap verify: " + err.Error())
		return 1
	}
	encoded, err := jsonx.EncodeCanonicalJCS(rep.ToJSON())
	if err != nil {
		writeErr("fs-snap verify: encode JSON: " + err.Error())
		return 1
	}
	_, _ = os.Stdout.Write(append(encoded, '\n'))
	if !rep.OK {
		writeErr("fs-snap verify: verification failed (merkle mismatch)")
		return 1
	}
	return 0
}
