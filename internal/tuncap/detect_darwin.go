//go:build darwin

package tuncap

import "os"

func detect(string) Capability {
	if os.Geteuid() == 0 {
		return Capability{Available: true}
	}
	return Capability{
		Reason: "macOS 创建 utun 虚拟网卡并修改路由需要 root 权限",
		Hint:   "以 root 运行管理器；用户级 LaunchAgent 不会获得该权限",
	}
}
