package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mqttx"
)

func main() {
	os.Exit(mqttx.CLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
