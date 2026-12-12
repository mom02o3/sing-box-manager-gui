//go:build !linux

package daemon

import "fmt"

// JailNetns 在非 Linux 平台不可用；进程管理器只在 Linux 桌面模式下构造它，
// 因此其他模式不会碰到 per-uid 的 jail pid 文件。
type JailNetns struct{}

func NewJailNetns() *JailNetns { return &JailNetns{} }

// JailSupported 在非 Linux 平台恒为不支持。
func JailSupported() error { return fmt.Errorf("jail 网络命名空间仅在 Linux 上可用") }

// JailPidFile 在非 Linux 平台没有意义。
func JailPidFile() string { return "" }

const jailPlatformSupported = false

func (j *JailNetns) Start() error { return JailSupported() }
func (j *JailNetns) Stop() error  { return nil }
func (j *JailNetns) Pid() int     { return 0 }
func (j *JailNetns) Path() string { return "" }

// CleanupStale 在非 Linux 平台没有 pid 文件需要清理。
func (j *JailNetns) CleanupStale() error { return nil }

// Disable 在非 Linux 平台没有持有者与标记需要处理。
func (j *JailNetns) Disable() error { return nil }

// SetDisabled 在非 Linux 平台没有标记需要处理。
func (j *JailNetns) SetDisabled(bool) error { return nil }

func (j *JailNetns) Netns() string { return "" }
func (j *JailNetns) Running() bool { return false }
