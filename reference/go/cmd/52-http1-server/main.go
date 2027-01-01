package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
)

func main() {
	os.Exit(http1x.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
