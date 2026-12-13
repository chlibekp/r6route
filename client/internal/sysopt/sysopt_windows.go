//go:build windows

package sysopt

import (
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winmm    = windows.NewLazySystemDLL("winmm.dll")
	ntdll    = windows.NewLazySystemDLL("ntdll.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	avrt     = windows.NewLazySystemDLL("avrt.dll")

	procTimeBeginPeriod       = winmm.NewProc("timeBeginPeriod")
	procNtSetTimerResolution  = ntdll.NewProc("NtSetTimerResolution")
	procSetProcessInformation = kernel32.NewProc("SetProcessInformation")
	procAvSetMmThreadChars    = avrt.NewProc("AvSetMmThreadCharacteristicsW")
	procAvSetMmThreadPriority = avrt.NewProc("AvSetMmThreadPriority")
	procSetThreadPriority     = kernel32.NewProc("SetThreadPriority")
)

// Tune applies process wide tweaks.
func Tune(highPriority, timerRes bool) {
	if timerRes {
		// 0.5 ms kernel timer resolution (default is 15.6 ms): shorter sleeps
		// and quicker wakeups everywhere, including Go's scheduler.
		var cur uint32
		if procNtSetTimerResolution.Find() == nil {
			r, _, _ := procNtSetTimerResolution.Call(5000, 1, uintptr(unsafe.Pointer(&cur)))
			if r == 0 {
				note("timer 0.5ms")
			}
		}
		if procTimeBeginPeriod.Find() == nil {
			procTimeBeginPeriod.Call(1)
		}
	}
	if highPriority {
		if windows.SetPriorityClass(windows.CurrentProcess(), windows.HIGH_PRIORITY_CLASS) == nil {
			note("high priority")
		}
	}
	// Opt out of EcoQoS / power throttling so Windows never parks our
	// threads on efficiency cores or lowers their clock.
	if procSetProcessInformation.Find() == nil {
		type throttling struct{ Version, ControlMask, StateMask uint32 }
		st := throttling{Version: 1, ControlMask: 0x1 | 0x4, StateMask: 0}
		const processPowerThrottling = 4
		r, _, _ := procSetProcessInformation.Call(uintptr(windows.CurrentProcess()), processPowerThrottling,
			uintptr(unsafe.Pointer(&st)), unsafe.Sizeof(st))
		if r != 0 {
			note("no power throttling")
		}
	}
}

// BoostThread registers the calling OS thread with MMCSS ("Games" task,
// critical priority) and falls back to THREAD_PRIORITY_TIME_CRITICAL. Call it
// from a goroutine that did runtime.LockOSThread().
func BoostThread() {
	if procAvSetMmThreadChars.Find() == nil {
		task, _ := syscall.UTF16PtrFromString("Games")
		var idx uint32
		h, _, _ := procAvSetMmThreadChars.Call(uintptr(unsafe.Pointer(task)), uintptr(unsafe.Pointer(&idx)))
		if h != 0 {
			procAvSetMmThreadPriority.Call(h, 2 /* AVRT_PRIORITY_CRITICAL */)
			return
		}
	}
	const threadPriorityTimeCritical = 15
	procSetThreadPriority.Call(uintptr(windows.CurrentThread()), threadPriorityTimeCritical)
}

func IsAdmin() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// Elevate relaunches the executable through UAC ("runas") with the same
// arguments, then the caller should exit.
func Elevate() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	args := make([]string, 0, len(os.Args)-1)
	for _, a := range os.Args[1:] {
		args = append(args, syscall.EscapeArg(a))
	}
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	params, _ := syscall.UTF16PtrFromString(strings.Join(args, " "))
	dir, _ := syscall.UTF16PtrFromString(cwd)
	return windows.ShellExecute(0, verb, file, params, dir, windows.SW_SHOWNORMAL)
}
