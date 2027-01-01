//go:build windows

package shellx

// KeepShellAliveOnSIGPIPE is a no-op on Windows.
func KeepShellAliveOnSIGPIPE() {}
