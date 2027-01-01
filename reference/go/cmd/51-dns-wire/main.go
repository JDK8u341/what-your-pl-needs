package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/dnsx"
)

func main() {
	os.Exit(dnsx.CLI(os.Args[1:], os.Stdout, os.Stderr))
}
