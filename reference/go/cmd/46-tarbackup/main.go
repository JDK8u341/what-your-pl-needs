package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/backupx"
)

func main() {
	os.Exit(backupx.CLI(os.Args[1:], os.Stdout, os.Stderr))
}
