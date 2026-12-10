//go:build windows

package tuncap

func detect(string) Capability {
	return Capability{
		Reason: "Windows 单机版暂不支持 TUN，只提供 HTTP/SOCKS5 混合代理",
	}
}
