// Stage the standalone manager binaries as MyGo platform resources.
package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func main() {
	frontend := exec.Command("npm", "run", "build")
	if runtime.GOOS == "windows" {
		frontend = exec.Command("cmd.exe", "/d", "/c", "npm", "run", "build")
	}
	frontend.Dir = "../web"
	frontend.Stdout, frontend.Stderr = os.Stdout, os.Stderr
	if err := frontend.Run(); err != nil {
		log.Fatalf("构建管理面板: %v", err)
	}

	for _, targetOS := range []string{"darwin", "linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			if err := buildManager(targetOS, arch); err != nil {
				log.Fatalf("构建内置 sbm（%s/%s）: %v", targetOS, arch, err)
			}
			if targetOS != "linux" {
				continue
			}
			if err := buildJailRun(arch); err != nil {
				log.Fatalf("构建内置 jail-run（linux/%s）: %v", arch, err)
			}
		}
	}
}

func buildManager(targetOS, arch string) error {
	name := "sbm"
	ldflags := "-s -w"
	if version := os.Getenv("VERSION"); version != "" {
		ldflags += " -X main.Version=" + version
	}
	if targetOS == "windows" {
		name += ".exe"
		ldflags += " -H=windowsgui"
	}
	output := filepath.Join("desktop", "resources", targetOS+"-"+arch, name)
	if err := os.MkdirAll(filepath.Join("..", filepath.Dir(output)), 0o755); err != nil {
		return err
	}
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", ldflags, "-o", output, "./cmd/sbm")
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+targetOS, "GOARCH="+arch)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	fmt.Printf("构建内置 sbm（%s/%s）\n", targetOS, arch)
	return cmd.Run()
}

// buildJailRun 编译随 Linux 桌面版分发的 jail-run（单线程 C，零外部依赖）。
func buildJailRun(arch string) error {
	output := filepath.Join("desktop", "resources", "linux-"+arch, "jail-run")
	if err := os.MkdirAll(filepath.Join("..", filepath.Dir(output)), 0o755); err != nil {
		return err
	}
	cc, prefix, err := jailRunCompiler(arch)
	if err != nil {
		return err
	}
	// 优先静态链接，避免目标系统 glibc 版本差异；静态库缺失时退回动态链接。
	for _, extra := range [][]string{{"-static"}, nil} {
		args := append([]string{}, prefix...)
		args = append(args, "-O2", "-Wall", "-Wextra")
		args = append(args, extra...)
		args = append(args, "-o", output, "cmd/jail-run/jailrun.c")
		cmd := exec.Command(cc, args...)
		cmd.Dir = ".."
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		fmt.Printf("构建内置 jail-run（linux/%s）: %s %s\n", arch, cc, strings.Join(args, " "))
		runErr := cmd.Run()
		if runErr == nil {
			return nil
		}
		if len(extra) == 0 {
			return runErr
		}
		fmt.Printf("静态链接失败，改用动态链接重试（linux/%s）\n", arch)
	}
	return nil
}

// jailRunCompiler 选一个能编译目标架构的 C 编译器；JAIL_RUN_CC 可直接指定命令（可带参数）。
func jailRunCompiler(arch string) (string, []string, error) {
	if custom := strings.Fields(os.Getenv("JAIL_RUN_CC")); len(custom) > 0 {
		return custom[0], custom[1:], nil
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == arch {
		for _, cc := range []string{"cc", "gcc"} {
			if _, err := exec.LookPath(cc); err == nil {
				return cc, nil, nil
			}
		}
	}
	if zig, err := exec.LookPath("zig"); err == nil {
		triple := "x86_64-linux-musl"
		if arch == "arm64" {
			triple = "aarch64-linux-musl"
		}
		return zig, []string{"cc", "-target", triple}, nil
	}
	cross := map[string]string{"amd64": "x86_64-linux-gnu-gcc", "arm64": "aarch64-linux-gnu-gcc"}[arch]
	if cross != "" {
		if _, err := exec.LookPath(cross); err == nil {
			return cross, nil, nil
		}
	}
	return "", nil, fmt.Errorf("找不到可编译 linux/%s 的 C 编译器：安装 gcc-aarch64-linux-gnu 或 zig，或用 JAIL_RUN_CC 指定编译器命令", arch)
}
