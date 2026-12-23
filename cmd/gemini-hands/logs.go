package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/diag"
)

var errStatusPattern = regexp.MustCompile(`->\s+[45]\d\d\b`)

func isErrorLogLine(line string) bool {
	return errStatusPattern.MatchString(line)
}

func parseLogLineTime(line string, loc *time.Location) (time.Time, bool) {
	rest := strings.TrimPrefix(line, "[HTTP] ")
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return time.Time{}, false
	}
	if ts, err := time.ParseInLocation("2006-01-02 15:04:05.000", fields[0]+" "+fields[1], loc); err == nil {
		return ts, true
	}
	if ts, err := time.Parse(time.RFC3339Nano, fields[0]); err == nil {
		return ts, true
	}
	return time.Time{}, false
}

func runLogs(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(errOut)
	tail := fs.Int("tail", 30, "Number of recent lines to display")
	onlyErrors := fs.Bool("errors", false, "Show only 4xx/5xx error lines")
	toolErrors := fs.Bool("tool-errors", false, "Show failed MCP tool calls from audit.jsonl")
	sinceStr := fs.String("since", "", "Only show entries newer than duration (e.g. 10m, 1h)")
	follow := fs.Bool("follow", false, "Follow new log lines (poll every 500ms)")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "Usage: gemini-hands logs [--tail N] [--errors] [--tool-errors] [--since 10m] [--follow]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var since time.Duration
	if s := strings.TrimSpace(*sinceStr); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			fmt.Fprintf(errOut, "无效的 --since 参数 %q（示例：10m、1h）\n", s)
			return 2
		}
		since = d
	}
	if *toolErrors {
		auditPath := filepath.Join(config.Dir(), "audit.jsonl")
		entries := diag.ReadRecentToolErrors(auditPath, *tail, since)
		if len(entries) == 0 {
			fmt.Fprintln(out, "没有符合条件的工具调用错误记录。")
			return 0
		}
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			ts := e.RawTS
			if !e.Time.IsZero() {
				ts = e.Time.Local().Format("2006-01-02 15:04:05")
			}
			fmt.Fprintf(out, "[TOOL-ERR] %s tool=%s args=%s err=%s\n", ts, e.Tool, e.Args, strings.ReplaceAll(e.Output, "\n", " "))
		}
		return 0
	}
	logPath := filepath.Join(config.Dir(), "requests.log")
	return runLogsFileSince(context.Background(), logPath, *tail, *onlyErrors, *follow, since, out, errOut)
}

func runLogsFile(parentCtx context.Context, logPath string, tail int, onlyErrors, follow bool, out, errOut io.Writer) int {
	return runLogsFileSince(parentCtx, logPath, tail, onlyErrors, follow, 0, out, errOut)
}

func runLogsFileSince(parentCtx context.Context, logPath string, tail int, onlyErrors, follow bool, since time.Duration, out, errOut io.Writer) int {
	if tail <= 0 {
		tail = 30
	}
	lines, offset, exists, err := readLogTailSince(logPath, tail, onlyErrors, since)
	if err != nil {
		fmt.Fprintf(errOut, "读取日志失败：%v\n", err)
		return 1
	}
	if !exists {
		if !follow {
			fmt.Fprintf(out, "日志文件尚不存在：%s\n提示：以远程模式启动服务并产生 HTTP 请求后会自动生成。\n", logPath)
			return 0
		}
		fmt.Fprintf(errOut, "等待日志文件生成：%s ...\n", logPath)
	} else {
		for _, line := range lines {
			fmt.Fprintln(out, line)
		}
	}
	if !follow {
		return 0
	}

	ctx, stop := signal.NotifyContext(parentCtx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var carry string
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
			chunk, nextOffset, rotated, ok := pollLogChunk(logPath, offset)
			if !ok {
				continue
			}
			if rotated {
				carry = ""
			}
			offset = nextOffset
			if chunk == "" {
				continue
			}
			text := carry + chunk
			parts := strings.Split(text, "\n")
			carry = parts[len(parts)-1]
			for _, line := range parts[:len(parts)-1] {
				line = strings.TrimRight(line, "\r")
				if line == "" {
					continue
				}
				if onlyErrors && !isErrorLogLine(line) {
					continue
				}
				fmt.Fprintln(out, line)
			}
		}
	}
}

func readLogTail(logPath string, tail int, onlyErrors bool) (lines []string, offset int64, exists bool, err error) {
	return readLogTailSince(logPath, tail, onlyErrors, 0)
}

func readLogTailSince(logPath string, tail int, onlyErrors bool, since time.Duration) (lines []string, offset int64, exists bool, err error) {
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, false, nil
		}
		return nil, 0, false, err
	}
	defer f.Close()
	if info, statErr := f.Stat(); statErr == nil {
		offset = info.Size()
	}
	var cutoff time.Time
	if since > 0 {
		cutoff = time.Now().Add(-since)
	}
	loc := time.Now().Location()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	ring := make([]string, 0, tail)
	for scanner.Scan() {
		line := scanner.Text()
		if onlyErrors && !isErrorLogLine(line) {
			continue
		}
		if !cutoff.IsZero() {
			if ts, ok := parseLogLineTime(line, loc); ok && ts.Before(cutoff) {
				continue
			}
		}
		if len(ring) >= tail {
			copy(ring, ring[1:])
			ring[len(ring)-1] = line
		} else {
			ring = append(ring, line)
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return ring, offset, true, scanErr
	}
	return ring, offset, true, nil
}

// pollLogChunk opens the log file briefly, handles rotation (size < offset),
// reads newly appended bytes, and closes the handle immediately so Windows
// rotation (os.Rename) is never blocked by a held handle.
func pollLogChunk(logPath string, offset int64) (chunk string, nextOffset int64, rotated bool, ok bool) {
	f, err := os.Open(logPath)
	if err != nil {
		return "", offset, false, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", offset, false, false
	}
	size := info.Size()
	if size < offset {
		// File was rotated/truncated; restart from beginning.
		offset = 0
		rotated = true
	}
	if size == offset {
		return "", offset, rotated, true
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return "", offset, rotated, false
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "", offset, rotated, false
	}
	return string(data), offset + int64(len(data)), rotated, true
}
