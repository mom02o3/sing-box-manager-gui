// Package tuncap 判断当前进程能否创建 TUN 虚拟网卡。
//
// 设置页只在能力可用时允许开启 TUN，但界面禁用不是安全边界：
// 保存设置和应用配置两个入口都要重新判断，否则旧数据、备份恢复或直接改
// 数据文件仍会写入一个内核无法启动的配置。
package tuncap

// Capability 描述当前进程创建 TUN 的能力。
// 不可用时用 Reason 说明原因，Hint 给出可执行的修复建议（可能为空）。
type Capability struct {
	Available    bool   `json:"available"`
	Reason       string `json:"reason,omitempty"`
	Hint         string `json:"hint,omitempty"`
	CanAuthorize bool   `json:"can_authorize,omitempty"`
}

// Detect 判断当前进程能否创建 TUN 并接管路由。
// kernelPath 仅用于生成带具体路径的修复提示，可以为空。
func Detect(kernelPath string) Capability {
	return detect(kernelPath)
}
