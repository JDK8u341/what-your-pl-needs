package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/noisex"
)

func main() {
	os.Exit(noisex.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
