//go:build windows

// Package winproc finds the UDP sockets owned by the game process.
package winproc

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi                = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedUdpTable = iphlpapi.NewProc("GetExtendedUdpTable")
)

// Proc is a running process that matched one of the wanted names.
type Proc struct {
	PID  uint32
	Name string
}

// FindProcesses returns running processes whose exe name matches (case-insensitively).
func FindProcesses(names []string) ([]Proc, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var out []Proc
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		exe := windows.UTF16ToString(e.ExeFile[:])
		for _, n := range names {
			if strings.EqualFold(exe, n) {
				out = append(out, Proc{PID: e.ProcessID, Name: exe})
				break
			}
		}
	}
	return out, nil
}

// UDPOwners returns local IPv4 UDP port -> owning PID for every bound socket.
func UDPOwners() (map[uint16]uint32, error) {
	const afInet = 2
	const udpTableOwnerPID = 1
	size := uint32(64 * 1024)
	var buf []byte
	ok := false
	for i := 0; i < 4; i++ {
		buf = make([]byte, size)
		r, _, _ := procGetExtendedUdpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0,
			afInet, udpTableOwnerPID, 0)
		if r == 0 {
			ok = true
			break
		}
		if r != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, windows.Errno(r)
		}
		size += 4096
	}
	if !ok {
		return nil, windows.ERROR_INSUFFICIENT_BUFFER
	}
	n := *(*uint32)(unsafe.Pointer(&buf[0]))
	out := make(map[uint16]uint32, n)
	for i := uint32(0); i < n; i++ {
		off := 4 + int(i)*12
		if off+12 > len(buf) {
			break
		}
		row := buf[off : off+12]
		port := uint16(row[4])<<8 | uint16(row[5]) // network byte order in the low word
		if port != 0 {
			out[port] = *(*uint32)(unsafe.Pointer(&row[8]))
		}
	}
	return out, nil
}
