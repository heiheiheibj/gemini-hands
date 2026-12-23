package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/diag"
	"github.com/luckfu/gemini-hands/internal/doctor"
	"github.com/luckfu/gemini-hands/internal/serverlog"
	"github.com/luckfu/gemini-hands/internal/version"
)

func runDiagBundle(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("diag-bundle", flag.ContinueOnError)
	fs.SetOutput(errOut)
	outPath := fs.String("out", "", "Output file path (default: gemini-hands-diag-YYYYMMDD-HHMMSS.txt)")
	noNet := fs.Bool("no-net", false, "Skip live network probes")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "Usage: gemini-hands diag-bundle [--out path] [--no-net]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	target := strings.TrimSpace(*outPath)
	if target == "" {
		target = fmt.Sprintf("gemini-hands-diag-%s.txt", time.Now().Format("20060102-150405"))
	}
	content := buildDiagBundle(!*noNet)
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		fmt.Fprintf(errOut, "写入诊断包失败：%v\n", err)
		return 1
	}
	abs, _ := filepath.Abs(target)
	if abs == "" {
		abs = target
	}
	fmt.Fprintf(out, "已生成脱敏诊断包：%s\n", abs)
	return 0
}

func buildDiagBundle(includeNet bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "=== Gemini Hands 脱敏诊断包 ===\n")
	fmt.Fprintf(&b, "生成时间: %s\n", time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "版本信息: gemini-hands %s\n\n", version.Display())

	b.WriteString("=== 1. Doctor 诊断 ===\n")
	_, docText := doctor.ReportWithOptions(includeNet)
	b.WriteString(sanitizeSecrets(docText))
	b.WriteString("\n\n")

	b.WriteString("=== 2. 脱敏配置 (config.json) ===\n")
	if raw, err := os.ReadFile(config.Path()); err == nil {
		b.WriteString(sanitizeConfigJSON(raw))
	} else {
		fmt.Fprintf(&b, "(未读取到 config.json: %v)\n", err)
	}
	b.WriteString("\n\n")

	b.WriteString("=== 3. 最近 50 行进程生命周期日志 (server.log) ===\n")
	if lines := serverlog.ReadTail(50); len(lines) > 0 {
		b.WriteString(strings.Join(lines, "\n"))
	} else {
		b.WriteString("(暂无 server.log)")
	}
	b.WriteString("\n\n")

	b.WriteString("=== 4. 最近 100 行 HTTP 请求日志 (requests.log) ===\n")
	if lines, _, exists, err := readLogTail(filepath.Join(config.Dir(), "requests.log"), 100, false); err == nil && exists && len(lines) > 0 {
		b.WriteString(strings.Join(lines, "\n"))
	} else {
		b.WriteString("(暂无 requests.log)")
	}
	b.WriteString("\n\n")

	b.WriteString("=== 5. 最近 50 条失败工具调用 (audit.jsonl) ===\n")
	toolErrs := diag.ReadRecentToolErrors(filepath.Join(config.Dir(), "audit.jsonl"), 50, 0)
	if len(toolErrs) == 0 {
		b.WriteString("(暂无失败工具调用)")
	} else {
		for _, e := range toolErrs {
			ts := e.RawTS
			if !e.Time.IsZero() {
				ts = e.Time.Local().Format("2006-01-02 15:04:05")
			}
			fmt.Fprintf(&b, "[%s] tool=%s args=%s err=%s\n", ts, e.Tool, e.Args, strings.ReplaceAll(e.Output, "\n", " "))
		}
	}
	b.WriteString("\n")
	return b.String()
}

func sanitizeConfigJSON(raw []byte) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return "(config.json 解析失败)"
	}
	for k := range m {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "token") || strings.Contains(lk, "secret") || strings.Contains(lk, "password") {
			m[k] = "***REDACTED***"
		}
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "(config.json 序列化失败)"
	}
	return string(out)
}

func sanitizeSecrets(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "bearer ") || strings.Contains(lower, "owner_token=") {
			lines[i] = "***REDACTED_LINE***"
		}
	}
	return strings.Join(lines, "\n")
}
