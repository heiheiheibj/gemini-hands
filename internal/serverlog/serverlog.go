// Package serverlog writes structured lifecycle, tunnel, and panic logs to ~/.gemini-hands/server.log.
package serverlog

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
)

const maxServerLogBytes = 5 * 1024 * 1024

var mu sync.Mutex

// Path returns the default server.log path inside config.Dir().
func Path() string {
	return filepath.Join(config.Dir(), "server.log")
}

// Write appends one timestamped lifecycle entry to ~/.gemini-hands/server.log.
func Write(level, format string, args ...any) {
	writeTo(Path(), maxServerLogBytes, level, fmt.Sprintf(format, args...))
}

func writeTo(path string, maxBytes int64, level, msg string) {
	level = strings.ToUpper(strings.TrimSpace(level))
	if level == "" {
		level = "INFO"
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	line := fmt.Sprintf("[%s] [%s] [pid=%d] %s\n", ts, level, os.Getpid(), msg)

	mu.Lock()
	defer mu.Unlock()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if maxBytes > 0 {
		if info, err := os.Stat(path); err == nil && info.Size() >= maxBytes {
			_ = os.Rename(path, path+".1")
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

// LogPanic records a recovered panic value and stack trace to server.log.
func LogPanic(r any) {
	if r == nil {
		return
	}
	stack := strings.TrimSpace(string(debug.Stack()))
	Write("PANIC", "unhandled panic: %v\n%s", r, stack)
}

// ReadTail returns up to limit recent lines from ~/.gemini-hands/server.log.
func ReadTail(limit int) []string {
	return readTailFrom(Path(), limit)
}

func readTailFrom(path string, limit int) []string {
	if limit <= 0 {
		limit = 50
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	ring := make([]string, 0, limit)
	for scanner.Scan() {
		line := scanner.Text()
		if len(ring) >= limit {
			copy(ring, ring[1:])
			ring[len(ring)-1] = line
		} else {
			ring = append(ring, line)
		}
	}
	return ring
}
