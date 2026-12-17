// Package logx is the shared logger: timestamped lines to stdout and logs/requests.log.
package logx

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	mu   sync.Mutex
	file io.Writer
	out  io.Writer = os.Stdout
)

// Open starts appending to <dir>/requests.log.
func Open(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "requests.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	mu.Lock()
	file = f
	mu.Unlock()
	return nil
}

// Log writes one (possibly multi-line) entry: "[time] [who] line", continuation lines indented.
func Log(who, format string, args ...any) {
	msg := strings.TrimRight(fmt.Sprintf(format, args...), "\n")
	ts := time.Now().Format("2006-01-02T15:04:05.000")
	lines := strings.Split(msg, "\n")
	var b strings.Builder
	for i, l := range lines {
		if i == 0 {
			fmt.Fprintf(&b, "[%s] [%s] %s\n", ts, who, l)
		} else {
			fmt.Fprintf(&b, "    %s\n", l)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if file != nil {
		io.WriteString(file, b.String())
	}
	io.WriteString(out, b.String())
}
