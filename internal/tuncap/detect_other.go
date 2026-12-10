//go:build !linux && !darwin && !windows

package tuncap

func detect(string) Capability {
	return Capability{Reason: "当前平台不支持 TUN 虚拟网卡"}
}
