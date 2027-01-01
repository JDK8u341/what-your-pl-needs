package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cdcx"
)

func main() {
	os.Exit(cdcx.CLI(os.Args[1:], os.Stdout, os.Stderr))
}
