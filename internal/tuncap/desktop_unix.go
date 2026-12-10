//go:build !windows

package tuncap

// DetectDesktop uses the same TUN permissions as the CLI on Unix.
func DetectDesktop(kernelPath string) Capability { return Detect(kernelPath) }
