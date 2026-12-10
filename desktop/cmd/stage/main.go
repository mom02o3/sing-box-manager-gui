// Stage the standalone manager binaries as MyGo platform resources.
package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
