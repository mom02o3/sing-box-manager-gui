//go:build windows

package tuncap

import "golang.org/x/sys/windows"

func detect(string) Capability {
	return Capability{
		Reason: "Windows 单机版暂不支持 TUN，只提供 HTTP/SOCKS5 混合代理",
	}
}

func DetectDesktop(string) Capability {
	if windows.GetCurrentProcessToken().IsElevated() {
		return Capability{Available: true}
	}
	return Capability{
		Reason: "Windows 需要管理员权限才能创建 TUN 虚拟网卡",
		Hint:   "在桌面应用中请求 Windows 授权",
	}
}
