//go:build windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// pauseIfDoubleClicked keeps the console open on errors when r6route was
// started from Explorer (we are the only process attached to the console).
func pauseIfDoubleClicked() {
	k := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")
	var ids [4]uint32
	n, _, _ := k.Call(uintptr(unsafe.Pointer(&ids[0])), 4)
	if n <= 1 {
		fmt.Print("\n press Enter to exit…")
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
}
