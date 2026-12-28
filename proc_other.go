//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

func hideConsole(cmd *exec.Cmd) {}

func fatalBox(msg string) {
	fmt.Fprintln(os.Stderr, AppName+": "+msg)
}

func pickFolder() (string, error) {
	return "", fmt.Errorf("unsupported")
}

func openTarget(target string) {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", target)
	} else {
		cmd = exec.Command("xdg-open", target)
	}
	_ = cmd.Start()
}

func openURL(url string)    { openTarget(url) }
func openFolder(dir string) { openTarget(dir) }
func openFile(path string)  { openTarget(path) }
