package api

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winProxyOptions         = 75
	winProxySettingsChanged = 95
	winProxyRefresh         = 37
	winProxyFlags           = 1
	winProxyServer          = 2
	winProxyBypass          = 3
	winProxyFlagsUI         = 10
	winProxyDirectManual    = 1 | 2
)

var (
	winInet             = windows.NewLazySystemDLL("wininet.dll")
	queryInternetOption = winInet.NewProc("InternetQueryOptionW")
	setInternetOption   = winInet.NewProc("InternetSetOptionW")
	freeInternetOption  = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

type winProxyValue struct {
	_    [0]uintptr
	data [8]byte // WinINet's union also holds a FILETIME.
}

type winProxyOption struct {
	key   uint32
	value winProxyValue
}

type winProxyOptionList struct {
	size       uint32
	connection *uint16 // nil selects the user's default LAN connection.
	count      uint32
	errorIndex uint32
	options    *winProxyOption
}

type windowsDesktopProxy struct{}

func openDesktopProxyBackend(driver string) (desktopProxyBackend, error) {
	if driver != "" && driver != "wininet" {
		return nil, fmt.Errorf("原系统代理设置不属于 Windows")
	}
	return windowsDesktopProxy{}, nil
}

func (windowsDesktopProxy) name() string { return "wininet" }

func (windowsDesktopProxy) plan(_ context.Context, address string) ([]proxySetting, error) {
	return []proxySetting{
		{Key: "server", Value: address},
		{Key: "bypass", Value: "localhost;127.0.0.1;[::1];<local>"},
		{Key: "flags", Value: strconv.Itoa(winProxyDirectManual)},
	}, nil
}

func windowsProxyOptions(settings []proxySetting) ([]winProxyOption, error) {
	options := make([]winProxyOption, len(settings))
	for i, entry := range settings {
		switch entry.Key {
		case "flags":
			options[i].key = winProxyFlags
		case "server":
			options[i].key = winProxyServer
		case "bypass":
			options[i].key = winProxyBypass
		default:
			return nil, fmt.Errorf("未知的 Windows 代理选项 %q", entry.Key)
		}
	}
	return options, nil
}

func (windowsDesktopProxy) read(ctx context.Context, settings []proxySetting) ([]proxySetting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	options, err := windowsProxyOptions(settings)
	if err != nil {
		return nil, err
	}
	for i := range options {
		if options[i].key == winProxyFlags {
			options[i].key = winProxyFlagsUI
		}
	}
	list := winProxyOptionList{size: uint32(unsafe.Sizeof(winProxyOptionList{})), count: uint32(len(options)), options: &options[0]}
	size := list.size
	ok, _, callErr := queryInternetOption.Call(0, winProxyOptions, uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&size)))
	actual := make([]proxySetting, len(settings))
	for i, entry := range settings {
		option := &options[i]
		if option.key == winProxyFlagsUI {
			entry.Value = strconv.FormatUint(uint64(*(*uint32)(unsafe.Pointer(&option.value))), 10)
		} else if value := *(**uint16)(unsafe.Pointer(&option.value)); value != nil {
			entry.Value = windows.UTF16PtrToString(value)
			freeInternetOption.Call(uintptr(unsafe.Pointer(value)))
		} else {
			entry.Value = ""
		}
		actual[i] = entry
	}
	if ok == 0 {
		return nil, fmt.Errorf("读取 Windows 系统代理: %w", callErr)
	}
	return actual, nil
}

func (windowsDesktopProxy) write(ctx context.Context, settings []proxySetting) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	options, err := windowsProxyOptions(settings)
	if err != nil {
		return err
	}
	var keepStrings []*uint16
	for i, entry := range settings {
		option := &options[i]
		if option.key == winProxyFlags {
			flags, err := strconv.ParseUint(entry.Value, 10, 32)
			if err != nil {
				return err
			}
			*(*uint32)(unsafe.Pointer(&option.value)) = uint32(flags)
		} else {
			value, err := windows.UTF16PtrFromString(entry.Value)
			if err != nil {
				return err
			}
			keepStrings = append(keepStrings, value)
			*(**uint16)(unsafe.Pointer(&option.value)) = value
		}
	}
	list := winProxyOptionList{size: uint32(unsafe.Sizeof(winProxyOptionList{})), count: uint32(len(options)), options: &options[0]}
	ok, _, callErr := setInternetOption.Call(0, winProxyOptions, uintptr(unsafe.Pointer(&list)), uintptr(list.size))
	runtime.KeepAlive(keepStrings)
	if ok == 0 {
		return fmt.Errorf("写入 Windows 系统代理: %w", callErr)
	}
	for _, option := range []uintptr{winProxySettingsChanged, winProxyRefresh} {
		ok, _, err := setInternetOption.Call(0, option, 0, 0)
		if ok == 0 {
			return fmt.Errorf("刷新 Windows 系统代理: %w", err)
		}
	}
	return nil
}
