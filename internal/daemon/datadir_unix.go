//go:build !windows

package daemon

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// CheckDataDirOwner 在数据目录属于其他用户时给出可执行的修复建议。
// 以 root 运行过一次再改用用户级服务（或反之）时，data.json 等文件会保留原属主，
// 后续写入会以“创建/写入失败”的形式出现，难以判断原因。
func CheckDataDirOwner(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return nil
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	euid := os.Geteuid()
	if int(stat.Uid) == euid {
		return nil
	}
	owner := strconv.Itoa(int(stat.Uid))
	if entry, err := user.LookupId(owner); err == nil && entry.Username != "" {
		owner = entry.Username
	}
	return fmt.Errorf("数据目录 %s 属于 %s，当前用户（uid %d）无法写入；请用同一用户运行管理器，或执行 sudo chown -R %d %s",
		dir, owner, euid, euid, dir)
}
