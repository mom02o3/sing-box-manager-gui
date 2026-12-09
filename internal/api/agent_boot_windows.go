package api

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// readBootID is stable across manager restarts and changes on a new Windows boot.
// An unavailable identifier leaves recovery on its conservative path.
func readBootID() string {
	// Layout of SYSTEM_BOOT_ENVIRONMENT_INFORMATION on Windows.
	var info struct {
		bootIdentifier windows.GUID
		firmwareType   uint32
		_              uint32
		bootFlags      uint64
	}
	if err := windows.NtQuerySystemInformation(windows.SystemBootEnvironmentInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return ""
	}
	if info.bootIdentifier == (windows.GUID{}) {
		return ""
	}
	return info.bootIdentifier.String()
}
