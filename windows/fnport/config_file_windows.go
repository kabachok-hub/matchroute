//go:build windows

package main

import (
	"errors"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var dialogOLE = windows.NewLazySystemDLL("ole32.dll")
var dialogCoInit = dialogOLE.NewProc("CoInitializeEx")
var dialogCoUninit = dialogOLE.NewProc("CoUninitialize")
var dialogCreate = dialogOLE.NewProc("CoCreateInstance")
var dialogMemFree = dialogOLE.NewProc("CoTaskMemFree")

type configDialogCOM struct{ vt *[29]uintptr }

func (o *configDialogCOM) release() { syscall.SyscallN(o.vt[2], uintptr(unsafe.Pointer(o))) }
func dialogFailed(hr uintptr) bool  { return int32(uint32(hr)) < 0 }

func pickNativeFile(owner uintptr, save bool, filterName, filterPattern, titleText, defaultName string) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fail := func() (string, error) {
		return "", errors.New("не удалось открыть окно выбора файла")
	}
	hr, _, _ := dialogCoInit.Call(0, 2)
	if dialogFailed(hr) {
		return fail()
	}
	defer dialogCoUninit.Call()
	clsidStr := "{DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}"
	iidStr := "{D57C7288-D4AD-4768-BE02-9D969532D960}"
	opts := uintptr(0x40 | 0x800 | 0x1000 | 0x8 | 0x2000000) // FOS_FORCEFILESYSTEM | PATHMUSTEXIST | FILEMUSTEXIST | NOCHANGEDIR | DONTADDTORECENT
	if save {
		clsidStr = "{C0B4E2F3-BA21-4773-8DBA-335EC946EB8B}"
		iidStr = "{84BCCD23-5FDE-4CDB-AEA4-AF64B83D78AB}"
		opts = uintptr(0x2 | 0x40 | 0x800 | 0x8 | 0x2000000) // FOS_OVERWRITEPROMPT | FORCEFILESYSTEM | PATHMUSTEXIST | NOCHANGEDIR | DONTADDTORECENT
	}
	clsid, _ := windows.GUIDFromString(clsidStr)
	iid, _ := windows.GUIDFromString(iidStr)
	var dialog *configDialogCOM
	hr, _, _ = dialogCreate.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&dialog)))
	if dialogFailed(hr) || dialog == nil {
		return fail()
	}
	defer dialog.release()
	hr, _, _ = syscall.SyscallN(dialog.vt[9], uintptr(unsafe.Pointer(dialog)), opts)
	if dialogFailed(hr) {
		return fail()
	}
	name, _ := windows.UTF16PtrFromString(filterName)
	pattern, _ := windows.UTF16PtrFromString(filterPattern)
	filter := struct{ name, pattern *uint16 }{name, pattern}
	hr, _, _ = syscall.SyscallN(dialog.vt[4], uintptr(unsafe.Pointer(dialog)), 1, uintptr(unsafe.Pointer(&filter)))
	if dialogFailed(hr) {
		return fail()
	}
	if defaultName != "" {
		defPtr, _ := windows.UTF16PtrFromString(defaultName)
		_, _, _ = syscall.SyscallN(dialog.vt[15], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(defPtr)))
		runtime.KeepAlive(defPtr)
	}
	title, _ := windows.UTF16PtrFromString(titleText)
	hr, _, _ = syscall.SyscallN(dialog.vt[17], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(title)))
	if dialogFailed(hr) {
		return fail()
	}
	hr, _, _ = syscall.SyscallN(dialog.vt[3], uintptr(unsafe.Pointer(dialog)), owner)
	runtime.KeepAlive(filter)
	runtime.KeepAlive(title)
	if uint32(hr) == 0x800704c7 {
		return "", nil
	}
	if dialogFailed(hr) {
		return fail()
	}
	var item *configDialogCOM
	hr, _, _ = syscall.SyscallN(dialog.vt[20], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&item)))
	if dialogFailed(hr) || item == nil {
		return fail()
	}
	defer item.release()
	var path *uint16
	hr, _, _ = syscall.SyscallN(item.vt[5], uintptr(unsafe.Pointer(item)), 0x80058000, uintptr(unsafe.Pointer(&path)))
	if dialogFailed(hr) || path == nil {
		return fail()
	}
	defer dialogMemFree.Call(uintptr(unsafe.Pointer(path)))
	chosen := windows.UTF16PtrToString(path)
	if save && chosen != "" && !strings.HasSuffix(strings.ToLower(chosen), ".json") && strings.Contains(filterPattern, ".json") {
		chosen += ".json"
	}
	return chosen, nil
}

// Native IFileOpenDialog, on a dedicated STA thread. No shell/PowerShell or
// subprocess receives the chosen path or configuration contents.
func pickNativeAWGFile(owner uintptr) (string, error) {
	return pickNativeFile(owner, false, "AmneziaWG (*.conf)", "*.conf", "Импорт конфигурации AmneziaWG", "")
}

func pickPresetFile(owner uintptr) (string, error) {
	return pickNativeFile(owner, false, "Пресет MatchRoute (*.json)", "*.json", "Импорт пресета MatchRoute", "")
}

func savePresetFile(owner uintptr) (string, error) {
	return pickNativeFile(owner, true, "Пресет MatchRoute (*.json)", "*.json", "Экспорт пресета MatchRoute", "matchroute-preset.json")
}
