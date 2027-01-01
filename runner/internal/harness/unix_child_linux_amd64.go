package harness

import _ "embed"

//go:embed rsslauncher/launcher-amd64.elf
var nativeRSSLauncher []byte

const memfdCreateSyscall = 319
