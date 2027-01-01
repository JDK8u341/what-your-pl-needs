package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pubgrubx"
)

func main() {
	os.Exit(pubgrubx.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
