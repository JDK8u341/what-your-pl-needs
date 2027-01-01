package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/procx"
)

func main() {
	os.Exit(procx.CLI(os.Args[1:], os.Stdout, os.Stderr))
}
