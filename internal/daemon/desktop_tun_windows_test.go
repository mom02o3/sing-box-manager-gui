package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsTunHelperStartsStopsAndRelaysKernelOutput(t *testing.T) {
	listener, err := listenTunPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.close()
	pid := uint32(os.Getpid())
	helperConn, err := openTunPipe(listener.name, pid, true)
	if err != nil {
		t.Fatal(err)
	}
	defer helperConn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := listener.accept(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	session := &windowsTunSession{conn: conn, peer: pid}
	defer session.close()
	binary, err := os.Executable() // TestMain stands in for sing-box without changing routes.
	if err != nil {
		t.Fatal(err)
	}
	systemDir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	runner := &windowsTunRunner{dir: t.TempDir(), binary: binary, systemDir: systemDir}
	done := make(chan error, 1)
	go func() {
		err := runner.serve(helperConn, pid)
		runner.stop()
		_ = helperConn.Close()
		done <- err
	}()
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer output.Close()
	config := []byte(`{"inbounds":[{"type":"tun"}],"emit_log":true,"password":"fixture"}`)
	launched, err := session.start(config, output)
	if err != nil {
		t.Fatalf("TUN helper startup: pid=%d, error=%v", launched, err)
	}
	if current, pidErr := session.pid(); launched <= 0 || pidErr != nil || current != launched {
		t.Fatalf("TUN helper startup: pid=%d, session pid=%d, session error=%v", launched, current, pidErr)
	}
	_ = output.Close() // The relay holds its own handle until the core exits.
	line := make(chan string, 1)
	go func() {
		text, _ := bufio.NewReader(input).ReadString('\n')
		line <- text
	}()
	select {
	case text := <-line:
		if !strings.Contains(text, "tick fixture") {
			t.Fatalf("unexpected log: %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("core output was not relayed")
	}
	if err := session.stop(); err != nil {
		t.Fatalf("TUN helper stop: %v", err)
	}
	if stoppedPID, pidErr := session.pid(); pidErr != nil || stoppedPID != 0 {
		t.Fatalf("TUN helper stop: pid=%d, error=%v", stoppedPID, pidErr)
	}
	session.close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper did not exit after the manager disconnected")
	}
}

func TestWindowsTunPipeRejectsDifferentClientPID(t *testing.T) {
	listener, err := listenTunPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.close()
	client, err := openTunPipe(listener.name, uint32(os.Getpid()), true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := listener.accept(ctx, uint32(os.Getpid())+1)
	if conn != nil {
		conn.Close()
	}
	if err == nil {
		t.Fatal("control pipe accepted an unexpected client process")
	}
}

func TestWindowsTunKernelTransferRejectsChangedBinary(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sing-box.exe")
	approved := fmt.Sprintf("%x", sha256.Sum256([]byte("original")))
	if err := receiveWindowsTunCore(strings.NewReader("modified"), file, 8, approved); err == nil {
		t.Fatal("TUN helper accepted a different executable")
	}
	if err := receiveWindowsTunCore(strings.NewReader("short"), file+".partial", 8, approved); err != io.EOF {
		t.Fatalf("short transfer returned %v", err)
	}
}
