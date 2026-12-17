package tracker

import (
	"strings"
	"syscall"
	"unsafe"
)

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procReadMemory     = kernel32.NewProc("ReadProcessMemory")
	procModule32FirstW = kernel32.NewProc("Module32FirstW")
	procGetExitCode    = kernel32.NewProc("GetExitCodeProcess")
)

const (
	processVMRead       = 0x0010
	processQueryLimited = 0x1000
	th32csSnapProcess   = 0x00000002
	th32csSnapModule    = 0x00000008
	th32csSnapModule32  = 0x00000010
	stillActive         = 259
)

type moduleEntry32 struct {
	Size         uint32
	ModuleID     uint32
	ProcessID    uint32
	GlblcntUsage uint32
	ProccntUsage uint32
	ModBaseAddr  uintptr
	ModBaseSize  uint32
	HModule      uintptr
	SzModule     [256]uint16
	SzExePath    [260]uint16
}

type winProc struct {
	pid  int
	h    syscall.Handle
	base uint64
}

func (p *winProc) Read(a uint64, n int) []byte {
	if a == 0 {
		return nil
	}
	b := make([]byte, n)
	var got uintptr
	r, _, _ := procReadMemory.Call(uintptr(p.h), uintptr(a), uintptr(unsafe.Pointer(&b[0])), uintptr(n), uintptr(unsafe.Pointer(&got)))
	if r == 0 || int(got) != n {
		return nil
	}
	return b
}

func (p *winProc) Alive() bool {
	var code uint32
	r, _, _ := procGetExitCode.Call(uintptr(p.h), uintptr(unsafe.Pointer(&code)))
	return r != 0 && code == stillActive
}

func (p *winProc) Close()       { syscall.CloseHandle(p.h) }
func (p *winProc) Base() uint64 { return p.base }
func (p *winProc) PID() int     { return p.pid }

func openGame() (process, error) {
	snap, err := syscall.CreateToolhelp32Snapshot(th32csSnapProcess, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(snap)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(snap, &e); err == nil; err = syscall.Process32Next(snap, &e) {
		if !strings.EqualFold(syscall.UTF16ToString(e.ExeFile[:]), "Reverse.exe") {
			continue
		}
		pid := int(e.ProcessID)
		h, err := syscall.OpenProcess(processVMRead|processQueryLimited, false, uint32(pid))
		if err != nil {
			return nil, err
		}
		return &winProc{pid: pid, h: h, base: moduleBase(pid)}, nil
	}
	return nil, nil
}

// moduleBase is where Windows loaded Reverse.exe (it is ASLR-enabled).
func moduleBase(pid int) uint64 {
	snap, err := syscall.CreateToolhelp32Snapshot(th32csSnapModule|th32csSnapModule32, uint32(pid))
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(snap)
	var me moduleEntry32
	me.Size = uint32(unsafe.Sizeof(me))
	r, _, _ := procModule32FirstW.Call(uintptr(snap), uintptr(unsafe.Pointer(&me)))
	if r == 0 {
		return 0
	}
	return uint64(me.ModBaseAddr)
}
