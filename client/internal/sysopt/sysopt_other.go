//go:build !windows

package sysopt

import "os"

func Tune(highPriority, timerRes bool) {}

// BoostThread is called from goroutines locked to their OS thread.
func BoostThread() {}

func IsAdmin() bool { return os.Geteuid() == 0 }

// Elevate relaunches the program with admin rights (Windows only).
func Elevate() error { return nil }
