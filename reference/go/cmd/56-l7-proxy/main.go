package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/proxyx"
)

func main() {
	os.Exit(proxyx.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
