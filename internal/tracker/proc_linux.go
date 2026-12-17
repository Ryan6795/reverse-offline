package tracker

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type linuxProc struct {
	pid  int
	f    *os.File
	base uint64
}

func (p *linuxProc) Read(a uint64, n int) []byte {
	if a == 0 || a > 1<<47 {
		return nil
	}
	b := make([]byte, n)
	k, err := p.f.ReadAt(b, int64(a))
	if err != nil && k < n {
		return nil
	}
	return b
}

func (p *linuxProc) Alive() bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", p.pid))
	return err == nil
}

func (p *linuxProc) Close()       { p.f.Close() }
func (p *linuxProc) Base() uint64 { return p.base }
func (p *linuxProc) PID() int     { return p.pid }

// openGame finds Reverse.exe (running under Proton) and opens its memory (needs ptrace_scope=0).
func openGame() (process, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		if err != nil || strings.TrimSpace(string(comm)) != "Reverse.exe" {
			continue
		}
		f, err := os.Open(fmt.Sprintf("/proc/%d/mem", pid))
		if err != nil {
			return nil, fmt.Errorf("open game memory (set kernel.yama.ptrace_scope=0): %w", err)
		}
		return &linuxProc{pid: pid, f: f, base: moduleBase(pid)}, nil
	}
	return nil, nil
}

// moduleBase is the lowest mapping of Reverse.exe (Wine maps the image at its preferred base).
func moduleBase(pid int) uint64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasSuffix(strings.ToLower(line), "reverse.exe") {
			lo, _, _ := strings.Cut(strings.Fields(line)[0], "-")
			v, err := strconv.ParseUint(lo, 16, 64)
			if err == nil {
				return v
			}
		}
	}
	return 0
}
