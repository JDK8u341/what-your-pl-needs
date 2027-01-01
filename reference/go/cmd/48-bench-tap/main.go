package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/benchx"
)

func main() {
	os.Exit(benchx.CLI(os.Args[1:], os.Stdout, os.Stderr))
}
