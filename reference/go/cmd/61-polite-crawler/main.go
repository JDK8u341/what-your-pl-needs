package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/crawlerx"
)

func main() {
	os.Exit(crawlerx.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
