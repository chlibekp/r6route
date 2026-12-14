//go:build windows

// Package divert is a minimal, cgo-free binding for WinDivert 2.2
// (https://reqrypt.org/windivert.html), loaded dynamically at runtime.
package divert

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	LayerNetwork = 0

	FlagSniff    = 0x0001
	FlagDrop     = 0x0002
	FlagRecvOnly = 0x0004
	FlagSendOnly = 0x0008

	ParamQueueLength = 0
	ParamQueueTime   = 1
	ParamQueueSize   = 2

	ShutdownBoth = 3
)

// Address mirrors WINDIVERT_ADDRESS (80 bytes).
type Address struct {
	Timestamp int64
	Flags     uint32 // Layer:8 Event:8 Sniffed Outbound Loopback Impostor IPv6 IPChecksum TCPChecksum UDPChecksum
	reserved2 uint32
	IfIdx     uint32
	SubIfIdx  uint32
	_         [56]byte
}

const (
	bitOutbound    = 1 << 17
	bitLoopback    = 1 << 18
	bitImpostor    = 1 << 19
	bitIPv6        = 1 << 20
	bitIPChecksum  = 1 << 21
	bitUDPChecksum = 1 << 23
)

func (a *Address) Outbound() bool { return a.Flags&bitOutbound != 0 }
func (a *Address) Loopback() bool { return a.Flags&bitLoopback != 0 }
func (a *Address) IPv6() bool     { return a.Flags&bitIPv6 != 0 }

// InboundNetwork returns an address for injecting an inbound IPv4 packet on
// the given interface with valid (already computed) checksums.
func InboundNetwork(ifIdx, subIfIdx uint32) Address {
	return Address{Flags: LayerNetwork | bitIPChecksum | bitUDPChecksum, IfIdx: ifIdx, SubIfIdx: subIfIdx}
}

var _ [80]byte = [unsafe.Sizeof(Address{})]byte{}

var (
	loadOnce sync.Once
	loadErr  error
	dllPath  string

	pOpen, pRecvEx, pSend, pShutdown, pClose, pSetParam, pCompile *windows.Proc
)

// Load locates (or extracts) WinDivert.dll + WinDivert64.sys and loads them.
func Load() error {
	loadOnce.Do(func() { loadErr = load() })
	return loadErr
}

// Path returns the DLL path in use (after Load).
func Path() string { return dllPath }

func load() error {
	dir, err := locate()
	if err != nil {
		return err
	}
	dllPath = filepath.Join(dir, "WinDivert.dll")
	dll, err := windows.LoadDLL(dllPath)
	if err != nil {
		return fmt.Errorf("load %s: %w", dllPath, err)
	}
	for _, p := range []struct {
		dst  **windows.Proc
		name string
	}{
		{&pOpen, "WinDivertOpen"}, {&pRecvEx, "WinDivertRecvEx"}, {&pSend, "WinDivertSend"},
		{&pShutdown, "WinDivertShutdown"}, {&pClose, "WinDivertClose"}, {&pSetParam, "WinDivertSetParam"},
		{&pCompile, "WinDivertHelperCompileFilter"},
	} {
		if *p.dst, err = dll.FindProc(p.name); err != nil {
			return err
		}
	}
	return nil
}

func locate() (string, error) {
	// A WinDivert.dll/.sys pair next to the exe (or in the working dir)
	// always wins, so the bundled library can be swapped out.
	var cands []string
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Dir(exe))
	}
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, wd)
	}
	for _, d := range cands {
		if fileExists(filepath.Join(d, "WinDivert.dll")) && fileExists(filepath.Join(d, "WinDivert64.sys")) {
			return d, nil
		}
	}
	if len(embeddedDLL) > 0 {
		base, err := os.UserCacheDir()
		if err != nil {
			base = os.TempDir()
		}
		dir := filepath.Join(base, "r6route", "windivert-"+embeddedVersion)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if err := extract(filepath.Join(dir, "WinDivert.dll"), embeddedDLL); err != nil {
			return "", err
		}
		if err := extract(filepath.Join(dir, "WinDivert64.sys"), embeddedSys); err != nil {
			return "", err
		}
		return dir, nil
	}
	return "", errors.New("WinDivert.dll / WinDivert64.sys not found next to r6route.exe")
}

// extract writes data to path unless an identical file is already there (the
// .sys is locked while the driver is loaded, so never rewrite needlessly).
func extract(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil {
		a, b := sha256.Sum256(old), sha256.Sum256(data)
		if hex.EncodeToString(a[:]) == hex.EncodeToString(b[:]) {
			return nil
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// Handle is an open WinDivert handle.
type Handle struct{ h uintptr }

func Open(filter string, layer int, priority int16, flags uint64) (*Handle, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	f, err := syscall.BytePtrFromString(filter)
	if err != nil {
		return nil, err
	}
	r, _, e := pOpen.Call(uintptr(unsafe.Pointer(f)), uintptr(layer), uintptr(priority), uintptr(flags))
	if r == uintptr(windows.InvalidHandle) {
		if en, ok := e.(syscall.Errno); ok && en == 87 {
			if ferr := CheckFilter(filter, layer); ferr != nil {
				return nil, ferr
			}
		}
		return nil, explain(e)
	}
	return &Handle{h: r}, nil
}

// CheckFilter compiles a filter in user mode and reports where it is wrong.
func CheckFilter(filter string, layer int) error {
	if err := Load(); err != nil {
		return err
	}
	f, err := syscall.BytePtrFromString(filter)
	if err != nil {
		return err
	}
	var errStr *byte
	var errPos uint32
	r, _, _ := pCompile.Call(uintptr(unsafe.Pointer(f)), uintptr(layer), 0, 0,
		uintptr(unsafe.Pointer(&errStr)), uintptr(unsafe.Pointer(&errPos)))
	if r != 0 {
		return nil
	}
	msg := "invalid"
	if errStr != nil {
		msg = windows.BytePtrToString(errStr)
	}
	near := filter
	if int(errPos) < len(filter) {
		near = filter[errPos:]
	}
	if len(near) > 40 {
		near = near[:40] + "…"
	}
	return fmt.Errorf("WinDivert filter error: %s at position %d (%q)", msg, errPos, near)
}

func explain(e error) error {
	if en, ok := e.(syscall.Errno); ok {
		switch en {
		case 5:
			return fmt.Errorf("WinDivert: access denied (run as Administrator): %w", e)
		case 2:
			return fmt.Errorf("WinDivert: driver file WinDivert64.sys not found: %w", e)
		case 577:
			return fmt.Errorf("WinDivert: driver signature rejected (Secure Boot / HVCI policy?): %w", e)
		case 87:
			return fmt.Errorf("WinDivert: invalid filter: %w", e)
		case 1275:
			return fmt.Errorf("WinDivert: driver blocked by the system (another program or anti-cheat may block it): %w", e)
		}
	}
	return fmt.Errorf("WinDivertOpen: %w", e)
}

// RecvEx receives up to len(addrs) packets (concatenated in buf). Returns the
// number of bytes and number of addresses filled.
func (h *Handle) RecvEx(buf []byte, addrs []Address) (int, int, error) {
	var n uint32
	alen := uint32(len(addrs)) * uint32(unsafe.Sizeof(Address{}))
	r, _, e := pRecvEx.Call(h.h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&n)),
		0, uintptr(unsafe.Pointer(&addrs[0])), uintptr(unsafe.Pointer(&alen)), 0)
	if r == 0 {
		return 0, 0, e
	}
	return int(n), int(alen / uint32(unsafe.Sizeof(Address{}))), nil
}

func (h *Handle) Send(pkt []byte, addr *Address) error {
	var n uint32
	r, _, e := pSend.Call(h.h, uintptr(unsafe.Pointer(&pkt[0])), uintptr(len(pkt)), uintptr(unsafe.Pointer(&n)),
		uintptr(unsafe.Pointer(addr)))
	if r == 0 {
		return e
	}
	return nil
}

func (h *Handle) SetParam(p int, v uint64) error {
	r, _, e := pSetParam.Call(h.h, uintptr(p), uintptr(v))
	if r == 0 {
		return e
	}
	return nil
}

func (h *Handle) Shutdown() { pShutdown.Call(h.h, ShutdownBoth) }

func (h *Handle) Close() error {
	r, _, e := pClose.Call(h.h)
	if r == 0 {
		return e
	}
	return nil
}
