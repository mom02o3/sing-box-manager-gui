package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const tunPipePrefix = `\\.\pipe\sbm-tun-`

type tunPipeListener struct {
	name   string
	handle windows.Handle
}

func listenTunPipe() (*tunPipeListener, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	name := tunPipePrefix + rand.Text()
	handle, err := windows.CreateNamedPipe(windows.StringToUTF16Ptr(name),
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED,
		windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 64<<10, 64<<10, 0, &sa)
	if err != nil {
		return nil, err
	}
	return &tunPipeListener{name: name, handle: handle}, nil
}

func (p *tunPipeListener) close() {
	if p.handle != 0 {
		_ = windows.CloseHandle(p.handle)
	}
}

func (p *tunPipeListener) accept(ctx context.Context, pid uint32) (*os.File, error) {
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(event)
	overlapped := windows.Overlapped{HEvent: event}
	err = windows.ConnectNamedPipe(p.handle, &overlapped)
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		err = waitTunPipeConnect(ctx, p.handle, &overlapped)
	}
	if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return nil, err
	}
	var peer uint32
	if err := windows.GetNamedPipeClientProcessId(p.handle, &peer); err != nil {
		return nil, err
	}
	if peer != pid {
		return nil, fmt.Errorf("无法确认 TUN 助手身份")
	}
	conn := os.NewFile(uintptr(p.handle), p.name)
	p.handle = 0 // The file owns the accepted handle.
	return conn, nil
}

func waitTunPipeConnect(ctx context.Context, handle windows.Handle, overlapped *windows.Overlapped) error {
	var transferred uint32
	// Keep OVERLAPPED and its event valid until cancellation completes.
	defer func() {
		_ = windows.CancelIoEx(handle, overlapped)
		_ = windows.GetOverlappedResult(handle, overlapped, &transferred, true)
	}()
	for ctx.Err() == nil {
		state, err := windows.WaitForSingleObject(overlapped.HEvent, 100)
		if err != nil {
			return err
		}
		if state == windows.WAIT_OBJECT_0 {
			return windows.GetOverlappedResult(handle, overlapped, &transferred, false)
		}
	}
	return ctx.Err()
}

func openTunPipe(name string, pid uint32, asynchronous bool) (*os.File, error) {
	suffix, ok := strings.CutPrefix(name, tunPipePrefix)
	if !ok || len(suffix) < 26 || len(suffix) > 64 || strings.ContainsFunc(suffix, func(c rune) bool {
		return (c < 'A' || c > 'Z') && (c < '2' || c > '7')
	}) {
		return nil, fmt.Errorf("无效的 TUN 控制管道")
	}
	// The lower-integrity pipe server must not impersonate the elevated client.
	flags := uint32(windows.SECURITY_SQOS_PRESENT | windows.SECURITY_IDENTIFICATION)
	if asynchronous {
		flags |= windows.FILE_FLAG_OVERLAPPED
	}
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(name),
		windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, err
	}
	var peer uint32
	if err := windows.GetNamedPipeServerProcessId(handle, &peer); err != nil || pid != peer {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("无法确认 TUN 管理进程身份")
	}
	return os.NewFile(uintptr(handle), name), nil
}
