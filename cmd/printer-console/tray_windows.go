//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procLoadImageW          = user32.NewProc("LoadImageW")
	procLoadIconW           = user32.NewProc("LoadIconW")
	procDestroyIcon         = user32.NewProc("DestroyIcon")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procRegisterWindowMsgW  = user32.NewProc("RegisterWindowMessageW")
	procOpenClipboard       = user32.NewProc("OpenClipboard")
	procCloseClipboard      = user32.NewProc("CloseClipboard")
	procEmptyClipboard      = user32.NewProc("EmptyClipboard")
	procSetClipboardData    = user32.NewProc("SetClipboardData")
	procGlobalAlloc         = kernel32.NewProc("GlobalAlloc")
	procGlobalLock          = kernel32.NewProc("GlobalLock")
	procGlobalUnlock        = kernel32.NewProc("GlobalUnlock")
	procRtlMoveMemory       = kernel32.NewProc("RtlMoveMemory")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmCommand     = 0x0111
	wmUser        = 0x0400
	wmTrayIcon    = wmUser + 1
	wmLButtonUp   = 0x0202
	wmLButtonDbl  = 0x0203
	wmRButtonUp   = 0x0205
	wmContextMenu = 0x007B
	ninBalloonUsr = wmUser + 5

	nimAdd     = 0x00000000
	nimModify  = 0x00000001
	nimDelete  = 0x00000002
	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010
	niifInfo   = 0x00000001

	mfString    = 0x00000000
	mfChecked   = 0x00000008
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020

	imageIcon      = 1
	lrDefaultSize  = 0x00000040
	lrShared       = 0x00008000
	idiApplication = 32512
	cfUnicodeText  = 13
	gmemMoveable   = 0x0002
	mbOK           = 0x00000000
	mbIconError    = 0x00000010

	cmdHeader  = 1001
	cmdOpen    = 1002
	cmdCopyURL = 1003
	cmdDataDir = 1004
	cmdAutoRun = 1005
	cmdExit    = 1006

	runRegPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	runRegName = "PrinterConsole"
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type point struct {
	x, y int32
}

type msg struct {
	hwnd    windows.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize            uint32
	hWnd              windows.Handle
	uID               uint32
	uFlags            uint32
	uCallbackMessage  uint32
	hIcon             windows.Handle
	szTip             [128]uint16
	dwState           uint32
	dwStateMask       uint32
	szInfo            [256]uint16
	uVersionOrTimeout uint32
	szInfoTitle       [64]uint16
	dwInfoFlags       uint32
}

type trayState struct {
	cfg           trayConfig
	hwnd          windows.Handle
	hIcon         windows.Handle
	taskbarCreate uint32
	exitOnce      sync.Once
}

var activeTray *trayState

func traySupported() bool {
	return true
}

func showErrorDialog(title, message string) {
	t, _ := windows.UTF16PtrFromString(title)
	m, _ := windows.UTF16PtrFromString(message)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), mbOK|mbIconError)
}

func runTray(ctx context.Context, cfg trayConfig) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInstRaw, _, _ := procGetModuleHandleW.Call(0)
	hInst := windows.Handle(hInstRaw)

	hIcon := loadTrayIcon(hInst)
	if hIcon != 0 {
		defer procDestroyIcon.Call(uintptr(hIcon))
	}

	className, _ := windows.UTF16PtrFromString("PrinterConsoleTrayWindow")
	taskbarMsgName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbCreated, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(taskbarMsgName)))

	state := &trayState{
		cfg:           cfg,
		hIcon:         hIcon,
		taskbarCreate: uint32(tbCreated),
	}
	activeTray = state
	defer func() { activeTray = nil }()

	wndProc := syscall.NewCallback(trayWndProc)
	wcx := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     hInst,
		lpszClassName: className,
	}
	if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcx))); atom == 0 {
		return fmt.Errorf("RegisterClassExW: %w", err)
	}

	winTitle, _ := windows.UTF16PtrFromString("Printer Console Tray")
	hwndRaw, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		0, 0, uintptr(hInst), 0,
	)
	if hwndRaw == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}
	state.hwnd = windows.Handle(hwndRaw)

	state.addIcon(true)
	defer state.deleteIcon()

	go func() {
		<-ctx.Done()
		procPostMessageW.Call(uintptr(state.hwnd), wmClose, 0, 0)
	}()

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func loadTrayIcon(hInst windows.Handle) windows.Handle {
	// Resource ID 1 is embedded by rsrc_windows_amd64.syso from web/public/favicon.ico.
	iconRaw, _, _ := procLoadImageW.Call(
		uintptr(hInst),
		uintptr(1),
		imageIcon,
		0, 0,
		lrDefaultSize|lrShared,
	)
	if iconRaw != 0 {
		return windows.Handle(iconRaw)
	}
	fallback, _, _ := procLoadIconW.Call(0, uintptr(idiApplication))
	return windows.Handle(fallback)
}

func (s *trayState) addIcon(showBalloon bool) {
	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             s.hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTrayIcon,
		hIcon:            s.hIcon,
	}
	copyUTF16(nid.szTip[:], fmt.Sprintf("Printer Console v%s\n%s", s.cfg.Version, s.cfg.ListenURL))
	if showBalloon {
		nid.uFlags |= nifInfo
		nid.dwInfoFlags = niifInfo
		copyUTF16(nid.szInfoTitle[:], fmt.Sprintf("Printer Console v%s 已启动", s.cfg.Version))
		copyUTF16(nid.szInfo[:], fmt.Sprintf("服务正在后台运行 (%s)，点击托盘图标打开控制台。", s.cfg.ListenURL))
	}
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

func (s *trayState) deleteIcon() {
	nid := notifyIconDataW{
		cbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:   s.hwnd,
		uID:    1,
	}
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func trayWndProc(hwnd windows.Handle, uMsg uint32, wParam, lParam uintptr) uintptr {
	s := activeTray
	if s != nil && s.taskbarCreate != 0 && uMsg == s.taskbarCreate {
		s.addIcon(false)
		return 0
	}

	switch uMsg {
	case wmTrayIcon:
		switch uint32(lParam) {
		case wmLButtonUp, wmLButtonDbl, ninBalloonUsr:
			if s != nil && s.cfg.OnOpen != nil {
				s.cfg.OnOpen()
			}
		case wmRButtonUp, wmContextMenu:
			if s != nil {
				s.showContextMenu()
			}
		}
		return 0
	case wmCommand:
		if s != nil {
			s.handleCommand(uint16(wParam & 0xffff))
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(uMsg), wParam, lParam)
	return ret
}

func (s *trayState) showContextMenu() {
	menuRaw, _, _ := procCreatePopupMenu.Call()
	if menuRaw == 0 {
		return
	}
	hMenu := windows.Handle(menuRaw)
	defer procDestroyMenu.Call(uintptr(hMenu))

	appendMenuItem(hMenu, mfString|mfDisabled|mfGrayed, cmdHeader, fmt.Sprintf("Printer Console v%s", s.cfg.Version))
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfString, cmdOpen, "打开控制台")
	appendMenuItem(hMenu, mfString, cmdCopyURL, "复制访问地址")
	appendMenuItem(hMenu, mfString, cmdDataDir, "打开数据目录")
	autoFlags := uint32(mfString)
	if isAutoStartEnabled() {
		autoFlags |= mfChecked
	}
	appendMenuItem(hMenu, autoFlags, cmdAutoRun, "开机自启动")
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfString, cmdExit, "退出")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(uintptr(s.hwnd))
	procTrackPopupMenu.Call(
		uintptr(hMenu),
		tpmRightButton|tpmBottomAlign,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		uintptr(s.hwnd),
		0,
	)
}

func (s *trayState) handleCommand(id uint16) {
	switch id {
	case cmdOpen:
		if s.cfg.OnOpen != nil {
			s.cfg.OnOpen()
		}
	case cmdCopyURL:
		setClipboardText(s.cfg.ListenURL)
	case cmdDataDir:
		if s.cfg.DataDir != "" {
			_ = exec.Command("explorer.exe", filepath.Clean(s.cfg.DataDir)).Start()
		}
	case cmdAutoRun:
		if err := setAutoStartEnabled(!isAutoStartEnabled()); err != nil {
			showErrorDialog("Printer Console", fmt.Sprintf("设置开机自启动失败：%v", err))
		}
	case cmdExit:
		s.exitOnce.Do(func() {
			if s.cfg.OnExit != nil {
				s.cfg.OnExit()
			}
		})
	}
}

func appendMenuItem(hMenu windows.Handle, flags uint32, id uintptr, text string) {
	if flags&mfSeparator != 0 {
		procAppendMenuW.Call(uintptr(hMenu), uintptr(flags), 0, 0)
		return
	}
	ptr, _ := windows.UTF16PtrFromString(text)
	procAppendMenuW.Call(uintptr(hMenu), uintptr(flags), id, uintptr(unsafe.Pointer(ptr)))
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u := windows.StringToUTF16(s)
	n := len(u)
	if n > len(dst) {
		n = len(dst)
	}
	copy(dst[:n], u[:n])
	dst[len(dst)-1] = 0
}

func setClipboardText(text string) {
	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()

	u := windows.StringToUTF16(text)
	size := uintptr(len(u) * 2)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if hMem == 0 {
		return
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u[0])), size)
	procGlobalUnlock.Call(hMem)
	procSetClipboardData.Call(cfUnicodeText, hMem)
}

func isAutoStartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue(runRegName)
	return err == nil && strings.TrimSpace(val) != ""
}

func setAutoStartEnabled(enabled bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enabled {
		err := k.DeleteValue(runRegName)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := fmt.Sprintf(`"%s" --no-browser`, exe)
	return k.SetStringValue(runRegName, cmd)
}
