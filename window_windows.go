//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows/registry"
)

// Windows 独立窗口：用系统 WebView2 Runtime 在自己的窗口里显示面板，
// 不打开 Edge 浏览器，没有地址栏、搜索框、头像和热搜。
// 关掉窗口就是退出软件；重复双击会把已有窗口唤到前面。

const (
	wmMove         = 0x0003
	wmSize         = 0x0005
	wmClose        = 0x0010
	wmSetIcon      = 0x0080
	wmExitSizeMove = 0x0232
	sizeRestored   = 0
	swHide         = 0
	swShow         = 5
	swRestore      = 9
	iconSmall      = 0
	iconBig        = 1
	smCXScreen     = 0
	smCYScreen     = 1
	wsThickFrame   = 0x00040000
	wsMaximizeBox  = 0x00010000
)

var (
	user32                = syscall.NewLazyDLL("user32.dll")
	shell32               = syscall.NewLazyDLL("shell32.dll")
	procSetWindowLongPtrW = user32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW = user32.NewProc("GetWindowLongPtrW")
	procCallWindowProcW   = user32.NewProc("CallWindowProcW")
	procShowWindow        = user32.NewProc("ShowWindow")
	procSetForegroundWin  = user32.NewProc("SetForegroundWindow")
	procIsIconic          = user32.NewProc("IsIconic")
	procIsZoomed          = user32.NewProc("IsZoomed")
	procGetSystemMetrics  = user32.NewProc("GetSystemMetrics")
	procDestroyWindow     = user32.NewProc("DestroyWindow")
	procGetWindowRect     = user32.NewProc("GetWindowRect")
	procSetWindowPos      = user32.NewProc("SetWindowPos")
	procSendMessageW      = user32.NewProc("SendMessageW")
	procExtractIconExW    = shell32.NewProc("ExtractIconExW")
)

type panelWindow struct {
	url      string
	dataDir  string
	view     webview2.WebView
	hwnd     uintptr
	orig     uintptr
	pending  atomic.Bool
	lastSave time.Time
}

func webView2RuntimeInstalled() bool {
	const client = `{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`
	paths := []string{
		`SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\` + client,
		`SOFTWARE\Microsoft\EdgeUpdate\Clients\` + client,
	}
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		for _, path := range paths {
			key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			version, _, err := key.GetStringValue("pv")
			_ = key.Close()
			if err == nil && version != "" && version != "0.0.0.0" {
				return true
			}
		}
	}
	return false
}

// runPanelWindow 打开独立窗口并阻塞到窗口关闭；registerShow 把
// 「唤回窗口」的函数交给单实例接口，重复双击时用。
func runPanelWindow(url, dataDir string, registerShow func(func())) error {
	if !webView2RuntimeInstalled() {
		return fmt.Errorf("这台电脑缺少 Microsoft WebView2 Runtime，独立窗口打不开")
	}
	w := &panelWindow{url: url, dataDir: dataDir}
	if registerShow != nil {
		registerShow(w.Show)
	}
	return w.run()
}

func (w *panelWindow) run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	dataPath := filepath.Join(w.dataDir, "webview2")
	if err := os.MkdirAll(dataPath, 0o700); err != nil {
		return fmt.Errorf("准备独立窗口数据目录失败：%v", err)
	}
	screenW, _, _ := procGetSystemMetrics.Call(smCXScreen)
	screenH, _, _ := procGetSystemMetrics.Call(smCYScreen)
	size := loadWindowSize(w.dataDir, int(screenW), int(screenH))
	hasPos := size.X != nil && size.Y != nil
	view := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  dataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  AppName,
			Width:  uint(size.Width),
			Height: uint(size.Height),
			Center: !hasPos,
		},
	})
	if view == nil {
		return fmt.Errorf("独立窗口创建失败")
	}
	w.view = view
	w.hwnd = uintptr(view.Window())
	if hasPos {
		_, _, _ = procSetWindowPos.Call(w.hwnd, 0,
			uintptr(int64(*size.X)), uintptr(int64(*size.Y)),
			uintptr(size.Width), uintptr(size.Height), 0x0004|0x0040)
	}
	w.setExeIcon()
	styleIndex := int64(-16) // GWL_STYLE
	style, _, _ := procGetWindowLongPtrW.Call(w.hwnd, uintptr(styleIndex))
	_, _, _ = procSetWindowLongPtrW.Call(w.hwnd, uintptr(styleIndex),
		style|wsThickFrame|wsMaximizeBox)
	view.SetSize(minWindowWidth, minWindowHeight, webview2.HintMin)

	callback := syscall.NewCallback(w.windowProc)
	orig, _, _ := procSetWindowLongPtrW.Call(w.hwnd, uintptr(^uintptr(3)), callback)
	w.orig = orig

	view.Navigate(w.url)
	if w.pending.Swap(false) {
		w.showNow()
	}
	view.Run()
	if w.hwnd != 0 {
		_, _, _ = procDestroyWindow.Call(w.hwnd)
	}
	return nil
}

func (w *panelWindow) setExeIcon() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exePtr, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return
	}
	var large, small uintptr
	_, _, _ = procExtractIconExW.Call(
		uintptr(unsafe.Pointer(exePtr)), 0,
		uintptr(unsafe.Pointer(&large)), uintptr(unsafe.Pointer(&small)), 1)
	if large != 0 {
		_, _, _ = procSendMessageW.Call(w.hwnd, wmSetIcon, iconBig, large)
	}
	if small != 0 {
		_, _, _ = procSendMessageW.Call(w.hwnd, wmSetIcon, iconSmall, small)
	}
}

func (w *panelWindow) windowProc(hwnd, msg, wp, lp uintptr) uintptr {
	if (msg == wmSize && wp == sizeRestored) || msg == wmMove {
		if time.Since(w.lastSave) > 500*time.Millisecond {
			w.saveCurrentSize()
		}
	}
	if msg == wmExitSizeMove || msg == wmClose {
		w.saveCurrentSize()
	}
	if w.orig != 0 {
		r, _, _ := procCallWindowProcW.Call(w.orig, hwnd, msg, wp, lp)
		return r
	}
	return 0
}

func (w *panelWindow) saveCurrentSize() {
	if w.hwnd == 0 {
		return
	}
	if zoomed, _, _ := procIsZoomed.Call(w.hwnd); zoomed != 0 {
		return
	}
	if iconic, _, _ := procIsIconic.Call(w.hwnd); iconic != 0 {
		return
	}
	var rect struct{ Left, Top, Right, Bottom int32 }
	r, _, _ := procGetWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&rect)))
	if r == 0 {
		return
	}
	x, y := int(rect.Left), int(rect.Top)
	size := windowSize{
		Width:  int(rect.Right - rect.Left),
		Height: int(rect.Bottom - rect.Top),
		X:      &x,
		Y:      &y,
	}
	if err := saveWindowSize(w.dataDir, size); err == nil {
		w.lastSave = time.Now()
	}
}

func (w *panelWindow) Show() {
	if w.view == nil {
		w.pending.Store(true)
		return
	}
	w.view.Dispatch(w.showNow)
}

func (w *panelWindow) showNow() {
	if w.hwnd == 0 {
		return
	}
	if iconic, _, _ := procIsIconic.Call(w.hwnd); iconic != 0 {
		_, _, _ = procShowWindow.Call(w.hwnd, swRestore)
	} else {
		_, _, _ = procShowWindow.Call(w.hwnd, swShow)
	}
	_, _, _ = procSetForegroundWin.Call(w.hwnd)
}
