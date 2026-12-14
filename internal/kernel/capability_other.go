//go:build !linux

package kernel

// HasFileCapability 在其他平台没有文件能力概念，始终返回 false。
func HasFileCapability(string) bool { return false }

func preserveFileCapability(string, string) error { return nil }

// SetcapHint 与其他平台无关，保留统一签名以免调用方分平台处理。
func SetcapHint(string) string { return "" }
