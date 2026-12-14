//go:build linux || darwin

package daemon

import (
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopTunControlRejectsMixedAndClosesOnDisconnect(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sbm-tun-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: filepath.Join(dir, "control")})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	session := &unixTunSession{conn: conn}
	defer session.close()
	peer, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	done := make(chan error, 1)
	go func() { done <- (&tunCoreRunner{}).serve(peer) }()
	if pid, err := session.pid(); err != nil || pid != 0 {
		t.Fatalf("unexpected initial PID %d (err %v)", pid, err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if _, err := session.start([]byte(`{"inbounds":[{"type":"mixed"}]}`), writer); err == nil {
		t.Fatal("privileged runner accepted a mixed-only configuration")
	}
	if pid, err := session.pid(); err != nil || pid != 0 {
		t.Fatalf("rejected configuration affected session: %d (err %v)", pid, err)
	}
	session.close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("helper did not exit on control connection close")
	}
}

func TestDesktopTunStagesOnlyApprovedKernel(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	original := []byte("approved kernel")
	if err := os.WriteFile(source, original, 0600); err != nil {
		t.Fatal(err)
	}
	checksum := fmt.Sprintf("%x", sha256.Sum256(original))
	if err := copyApprovedTunCore(source, filepath.Join(dir, "approved"), checksum); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("changed kernel"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := copyApprovedTunCore(source, filepath.Join(dir, "rejected"), checksum); err == nil {
		t.Fatal("helper accepted a binary changed during authorization")
	}
}
