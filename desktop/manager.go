package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

type managerReady struct {
	Address               string `json:"address"`
	Session               string `json:"session"`
	TunNeedsAuthorization bool   `json:"tun_needs_authorization"`
}

type managerProcess struct {
	cmd     *exec.Cmd
	control io.WriteCloser
	ready   chan managerReady
	done    chan struct{}
	stderr  startupOutput
	err     error
}

// Retain enough startup diagnostics for the dialog without buffering logs for
// the lifetime of the desktop app.
type startupOutput []byte

func (out *startupOutput) Write(p []byte) (int, error) {
	const limit = 8192
	*out = append(*out, p[:min(len(p), limit-len(*out))]...)
	return len(p), nil
}

func startManager(dataDir string) (*managerProcess, error) {
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return nil, err
	}
	name := "sbm"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(resources, name)
	if _, err := os.Stat(binary); os.IsNotExist(err) {
		// go run uses the source resources, before MyGo merges platform files.
		binary = filepath.Join(resources, runtime.GOOS+"-"+runtime.GOARCH, name)
	}
	cmd := exec.Command(binary, "--internal-desktop", dataDir)
	jailRun := filepath.Join(filepath.Dir(binary), "jail-run")
	if _, err := os.Stat(jailRun); os.IsNotExist(err) {
		jailRun = filepath.Join(resources, runtime.GOOS+"-"+runtime.GOARCH, "jail-run")
	}
	// 内置 sbm 用它定位随包分发的 jail-run（仅 Linux 桌面会用到）。
	cmd.Env = append(os.Environ(), "SBM_JAIL_RUN_SOURCE="+jailRun)
	control, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		control.Close()
		return nil, err
	}
	defer writer.Close()
	manager := &managerProcess{cmd: cmd, control: control, ready: make(chan managerReady, 1), done: make(chan struct{})}
	cmd.Stdout = writer
	cmd.Stderr = &manager.stderr
	if err := cmd.Start(); err != nil {
		control.Close()
		reader.Close()
		return nil, fmt.Errorf("启动内置 sbm: %w", err)
	}
	go func() {
		defer reader.Close()
		var ready managerReady
		if json.NewDecoder(io.LimitReader(reader, 4096)).Decode(&ready) == nil {
			manager.ready <- ready
		}
		_, _ = io.Copy(io.Discard, reader)
	}()
	go func() {
		manager.err = cmd.Wait()
		close(manager.done)
	}()
	return manager, nil
}

func (m *managerProcess) waitReady() (url.URL, managerReady, error) {
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case ready := <-m.ready:
		host, port, err := net.SplitHostPort(ready.Address)
		portNumber, portErr := strconv.Atoi(port)
		if err != nil || host != "127.0.0.1" || portErr != nil || portNumber < 1 || portNumber > 65535 || ready.Session == "" {
			return url.URL{}, managerReady{}, fmt.Errorf("内置 sbm 返回的桌面会话无效")
		}
		return url.URL{Scheme: "http", Host: ready.Address}, ready, nil
	case <-m.done:
		if detail := strings.TrimSpace(string(m.stderr)); detail != "" {
			return url.URL{}, managerReady{}, fmt.Errorf("%s", detail)
		}
		return url.URL{}, managerReady{}, fmt.Errorf("内置 sbm 在面板就绪前退出（%v）", m.err)
	case <-timer.C:
		return url.URL{}, managerReady{}, fmt.Errorf("等待内置 sbm 启动超时")
	}
}

func (m *managerProcess) stop() {
	_ = m.control.Close()
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case <-m.done:
	case <-timer.C:
		_ = m.cmd.Process.Kill()
		<-m.done
	}
}
