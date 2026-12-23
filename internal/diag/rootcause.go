package diag

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
)

// ToolErrorEntry is a parsed error entry from audit.jsonl.
type ToolErrorEntry struct {
	Time    time.Time
	RawTS   string
	Session string
	Tool    string
	Args    string
	Output  string
}

// RootCause is a classified single-sentence diagnosis for why Google cannot connect or tools fail.
type RootCause struct {
	Level   string // "ok", "warn", "error"
	Title   string
	Summary string
	Action  string
}

// RootCauseInput holds the signals used to classify connection/runtime health.
type RootCauseInput struct {
	ServerRunning   bool
	Connect         string
	FunnelOK        bool
	RecentAuth4xx   int // recent 401/404 responses on /mcp
	Report          *Report
	RecentToolErrs  int
	LastToolErr     string
	PendingApproval int
}

// ClassifyRootCause produces a single prioritized diagnosis and next step.
func ClassifyRootCause(in RootCauseInput) RootCause {
	if !in.ServerRunning {
		return RootCause{
			Level:   "error",
			Title:   "服务未运行",
			Summary: "未检测到活跃的 gemini-hands 进程或本地端口未监听。",
			Action:  "运行 gemini-hands 或双击 scripts/start-bg.vbs 启动服务。",
		}
	}
	if in.Connect == "tailscale" && !in.FunnelOK {
		return RootCause{
			Level:   "error",
			Title:   "Tailscale Funnel 断开或未启用",
			Summary: "本地服务正常，但 Tailscale Funnel 当前不可用，Google 无法从公网访问本机。",
			Action:  "检查 Tailscale 客户端是否登录在线，或运行 tailscale funnel status 确认。",
		}
	}
	if in.Report != nil && len(in.Report.Paths) > 0 && !in.Report.Healthy() {
		return RootCause{
			Level:   "error",
			Title:   "公网地址三条路径均不可达",
			Summary: "直连、系统代理、环境变量代理均无法访问公网 MCP 端点。",
			Action:  "检查 VPN/代理规则、防火墙，或运行 gemini-hands doctor --net 查看各路径具体报错。",
		}
	}
	if in.RecentAuth4xx >= 3 {
		return RootCause{
			Level:   "warn",
			Title:   "近期连续出现 MCP 认证/会话错误 (401/404)",
			Summary: fmt.Sprintf("最近请求中出现 %d 次 /mcp 401/404，旧对话可能持有失效会话或 OAuth 令牌异常。", in.RecentAuth4xx),
			Action:  "在 Gemini 中新开一个对话，或在 gemini.google.com/customize/connectors 断开重连一次 Gemini Hands。",
		}
	}
	if in.PendingApproval > 0 {
		return RootCause{
			Level:   "warn",
			Title:   fmt.Sprintf("有 %d 条高危命令等待审批", in.PendingApproval),
			Summary: "Google 已连上，但敏感或高危命令正在等待你在审批页点击批准。",
			Action:  "打开 /web 审批页查看命令详情并决定批准或拒绝。",
		}
	}
	if in.RecentToolErrs > 0 {
		summary := fmt.Sprintf("网络与 Google 连接正常，但近期有 %d 条工具调用报错（HTTP 仍为 200）。", in.RecentToolErrs)
		if strings.TrimSpace(in.LastToolErr) != "" {
			summary += " 最近报错：" + in.LastToolErr
		}
		return RootCause{
			Level:   "warn",
			Title:   "公网连通正常，但工具调用层有报错",
			Summary: summary,
			Action:  "查看下方「最近失败的工具调用」或运行 gemini-hands logs --tool-errors 定位原因（常见：路径不在工作区、Target 未匹配、审批拦截）。",
		}
	}
	return RootCause{
		Level:   "ok",
		Title:   "链路与工具状态正常",
		Summary: "本地服务监听正常、隧道健康，未检测到连续认证错误或待审批阻塞。",
		Action:  "如 Gemini 仍报连不上，点击「运行诊断」做一次实时公网探测。",
	}
}

// ReadRecentToolErrors reads up to limit most recent isError=true entries from audit.jsonl (and .1), newest first.
// If since > 0, only entries newer than time.Now().Add(-since) are included.
func ReadRecentToolErrors(auditPath string, limit int, since time.Duration) []ToolErrorEntry {
	if limit <= 0 {
		limit = 20
	}
	if strings.TrimSpace(auditPath) == "" {
		auditPath = filepath.Join(config.Dir(), "audit.jsonl")
	}
	var cutoff time.Time
	if since > 0 {
		cutoff = time.Now().Add(-since)
	}
	var matched []ToolErrorEntry
	for _, p := range []string{auditPath + ".1", auditPath} {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			var raw struct {
				TS      string `json:"ts"`
				Session string `json:"session"`
				Tool    string `json:"tool"`
				Args    string `json:"args"`
				Output  string `json:"output"`
				IsError bool   `json:"isError"`
			}
			if json.Unmarshal(scanner.Bytes(), &raw) != nil || !raw.IsError {
				continue
			}
			ts, _ := time.Parse(time.RFC3339, raw.TS)
			if !cutoff.IsZero() && !ts.IsZero() && ts.Before(cutoff) {
				continue
			}
			matched = append(matched, ToolErrorEntry{
				Time:    ts,
				RawTS:   raw.TS,
				Session: raw.Session,
				Tool:    raw.Tool,
				Args:    raw.Args,
				Output:  raw.Output,
			})
		}
		_ = f.Close()
	}
	if len(matched) == 0 {
		return nil
	}
	if len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	// Reverse to newest first.
	for i, j := 0, len(matched)-1; i < j; i, j = i+1, j-1 {
		matched[i], matched[j] = matched[j], matched[i]
	}
	return matched
}
