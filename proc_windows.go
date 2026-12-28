//go:build windows

package main

import (
	"bytes"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

// hideConsole 让子进程不弹黑色控制台窗口。
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

// fatalBox 双击启动失败时弹中文提示（无控制台窗口也不能静默失败）。
func fatalBox(msg string) {
	user32 := syscall.NewLazyDLL("user32.dll")
	messageBox := user32.NewProc("MessageBoxW")
	t, _ := syscall.UTF16PtrFromString(AppName)
	m, _ := syscall.UTF16PtrFromString(msg)
	messageBox.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x00000010) // MB_ICONERROR
}

// pickFolder 用 Windows 自带的文件夹选择窗口让用户选保存位置。
func pickFolder() (string, error) {
	script := "Add-Type -AssemblyName System.Windows.Forms; " +
		"$d = New-Object System.Windows.Forms.FolderBrowserDialog; " +
		"$d.Description = -join ([char[]](36873,19968,20010,25991,20214,22841,65292,25163,26426,20256,36807,26469,30340,25991,20214,20197,21518,23601,23384,22312,36825,37324)); " +
		"$d.ShowNewFolderButton = $true; " +
		"if ($d.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { [Console]::Out.Write($d.SelectedPath) }"
	cmd := exec.Command("powershell", "-NoProfile", "-STA", "-Command", script)
	hideConsole(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// shellOpen 用 Windows 的 ShellExecute 打开文件、文件夹或网址，
// 走系统默认软件。之前用 rundll32 打开照片在真机上点了没反应，换这个。
func shellOpen(target string) {
	shell32 := syscall.NewLazyDLL("shell32.dll")
	shellExecute := shell32.NewProc("ShellExecuteW")
	verb, _ := syscall.UTF16PtrFromString("open")
	file, _ := syscall.UTF16PtrFromString(target)
	shellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, 1) // SW_SHOWNORMAL
}

func openURL(url string)    { shellOpen(url) }
func openFolder(dir string) { shellOpen(dir) }
func openFile(path string)  { shellOpen(path) }
