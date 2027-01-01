package harness

import _ "embed"

//go:embed rsslauncher/launcher-arm64.elf
var nativeRSSLauncher []byte

const memfdCreateSyscall = 279
