package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tx2pcx"
)

func main() {
	os.Exit(tx2pcx.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
