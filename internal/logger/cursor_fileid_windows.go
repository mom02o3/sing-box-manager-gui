package logger

import (
	"fmt"
	"os"
	"unsafe"

	"github.com/xiaobei/singbox-manager/internal/fileutil"
	"golang.org/x/sys/windows"
)

func openLogFile(path string, appendOnly bool) (*os.File, error) {
	name, err := fileutil.WindowsPath(path)
	if err != nil {
		return nil, err
	}
	access, disposition := uint32(windows.GENERIC_READ), uint32(windows.OPEN_EXISTING)
	if appendOnly {
		access = windows.FILE_APPEND_DATA | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
		disposition = windows.OPEN_ALWAYS
	}
	// The manager and relay may have the same log open during rotation.
	handle, err := windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, disposition, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func removeLogBackup(path string) error {
	name, err := fileutil.WindowsPath(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return &os.PathError{Op: "打开待清理日志", Path: path, Err: err}
	}
	// Remove the name when this handle closes while allowing active readers to finish.
	const dispositionDelete = 0x1
	const dispositionPOSIX = 0x2
	flags := uint32(dispositionDelete | dispositionPOSIX)
	err = windows.SetFileInformationByHandle(handle, windows.FileDispositionInfoEx,
		(*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags)))
	closeErr := windows.CloseHandle(handle)
	switch err {
	case nil:
		return closeErr
	case windows.ERROR_INVALID_PARAMETER, windows.ERROR_NOT_SUPPORTED, windows.ERROR_INVALID_FUNCTION:
		return os.Remove(path)
	default:
		return &os.PathError{Op: "清理日志备份", Path: path, Err: err}
	}
}

func logFileID(file *os.File, _ os.FileInfo) (string, error) {
	// FILE_ID_INFO 由卷序列号和 128 位文件 ID 组成。
	var info struct {
		volumeSerialNumber uint64
		fileID             [16]byte
	}
	err := windows.GetFileInformationByHandleEx(
		windows.Handle(file.Fd()), windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		return "", fmt.Errorf("获取日志文件身份: %w", err)
	}
	return fmt.Sprintf("%016x-%x", info.volumeSerialNumber, info.fileID), nil
}
