package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/supervisex"
)

func main() {
	os.Exit(supervisex.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
