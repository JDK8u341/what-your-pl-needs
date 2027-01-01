package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/obsx"
)

func main() {
	os.Exit(obsx.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
