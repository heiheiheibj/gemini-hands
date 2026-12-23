package runtime

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/internal/toolerr"
)

const (
	approvalTTL       = 5 * time.Minute
	maxApprovals      = 128
	maxAuditFileBytes = 5 * 1024 * 1024
)

// Activity is one row on the audit page.
type Activity struct {
	At, SessionID, Tool, Args, Output string
	IsError                           bool
}

// Approval is a destructive command waiting for the owner.
type Approval struct {
	ID, SessionID, Command, Reason, Created string
	Expires                                 time.Time
	Approved                                bool
}

// RequireWebApproval makes destructive commands wait for the audit page.
func (rt *Runtime) SetWebApproval(required bool, approvalURL string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.requireWeb = required
	rt.approvalURL = approvalURL
}

// WebApproval reports whether remote approval is required.
func (rt *Runtime) WebApproval() (bool, string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.requireWeb, rt.approvalURL
}

// SetAuditLog enables or disables appending JSONL audit records to path.
func (rt *Runtime) SetAuditLog(path string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.auditPath = strings.TrimSpace(path)
}

// Record appends an audit row.
func (rt *Runtime) Record(sessionID, tool, args, output string, isError bool) {
	clippedArgs := clip(args, 500)
	clippedOut := clip(output, 1500)
	rt.mu.Lock()
	rt.activity = append(rt.activity, Activity{
		At: time.Now().Format("15:04:05"), SessionID: sessionID, Tool: tool,
		Args: clippedArgs, Output: clippedOut, IsError: isError,
	})
	if len(rt.activity) > 200 {
		rt.activity = rt.activity[len(rt.activity)-200:]
	}
	auditPath := rt.auditPath
	rt.mu.Unlock()
	if auditPath != "" {
		rt.appendAuditLine(auditPath, sessionID, tool, clippedArgs, clippedOut, isError)
	}
}

type auditRecord struct {
	TS      string `json:"ts"`
	Session string `json:"session"`
	Tool    string `json:"tool"`
	Args    string `json:"args"`
	Output  string `json:"output"`
	IsError bool   `json:"isError"`
}

func (rt *Runtime) appendAuditLine(path, sessionID, tool, args, output string, isError bool) {
	line, err := json.Marshal(auditRecord{
		TS:      time.Now().Format(time.RFC3339),
		Session: sessionID,
		Tool:    tool,
		Args:    args,
		Output:  output,
		IsError: isError,
	})
	if err != nil {
		return
	}
	line = append(line, '\n')
	rt.auditFileMu.Lock()
	defer rt.auditFileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() >= maxAuditFileBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}

// Activity returns the newest calls last.
func (rt *Runtime) Activity() []Activity {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]Activity, len(rt.activity))
	copy(out, rt.activity)
	return out
}

// SetApprovalObserver registers a callback invoked whenever a new web approval is queued.
func (rt *Runtime) SetApprovalObserver(fn func(Approval)) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.approvalObserver = fn
}

// RequestApproval stores a command the owner must approve.
func (rt *Runtime) RequestApproval(sessionID, command, reason string) Approval {
	rt.mu.Lock()
	rt.pruneApprovalsLocked()
	for _, item := range rt.approvals {
		if item.SessionID == sessionID && item.Command == command && !item.Approved {
			rt.mu.Unlock()
			return item
		}
	}
	item := Approval{
		ID: secret(9), SessionID: sessionID, Command: command, Reason: reason,
		Created: time.Now().Format("15:04:05"), Expires: time.Now().Add(approvalTTL),
	}
	if rt.approvals == nil {
		rt.approvals = map[string]Approval{}
	}
	for len(rt.approvals) >= maxApprovals {
		var oldestKey string
		var oldestExp time.Time
		for key, existing := range rt.approvals {
			if oldestKey == "" || existing.Expires.Before(oldestExp) {
				oldestKey = key
				oldestExp = existing.Expires
			}
		}
		if oldestKey == "" {
			break
		}
		delete(rt.approvals, oldestKey)
	}
	rt.approvals[item.ID] = item
	obs := rt.approvalObserver
	rt.mu.Unlock()
	if obs != nil {
		obs(item)
	}
	return item
}

// ConsumeApproval accepts a confirmed retry after the owner approved the same command.
func (rt *Runtime) ConsumeApproval(sessionID, command string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	for key, item := range rt.approvals {
		if item.SessionID == sessionID && item.Command == command && item.Approved {
			delete(rt.approvals, key)
			return true
		}
	}
	return false
}

// PendingApprovals lists commands still waiting.
func (rt *Runtime) PendingApprovals() []Approval {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	var out []Approval
	for _, item := range rt.approvals {
		if !item.Approved {
			out = append(out, item)
		}
	}
	return out
}

// DecideApproval approves or deletes a request.
func (rt *Runtime) DecideApproval(id string, approve bool) bool {
	return rt.DecideApprovalWithRemember(id, approve, false)
}

// DecideApprovalWithRemember approves or deletes a request, optionally remembering
// its safe command prefix for the remainder of the session.
func (rt *Runtime) DecideApprovalWithRemember(id string, approve, rememberPrefix bool) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	item, ok := rt.approvals[id]
	if !ok {
		return false
	}
	if approve {
		item.Approved = true
		item.Expires = time.Now().Add(approvalTTL)
		rt.approvals[id] = item
		if rememberPrefix {
			if prefix := SafeApprovalPrefix(item.Command); prefix != "" {
				if rt.allowedPrefixes == nil {
					rt.allowedPrefixes = map[string]map[string]struct{}{}
				}
				if rt.allowedPrefixes[item.SessionID] == nil {
					rt.allowedPrefixes[item.SessionID] = map[string]struct{}{}
				}
				rt.allowedPrefixes[item.SessionID][prefix] = struct{}{}
			}
		}
	} else {
		delete(rt.approvals, id)
	}
	return true
}

// HasAllowedPrefix reports whether command matches a safe prefix previously
// approved with "remember for this session" in sessionID.
func (rt *Runtime) HasAllowedPrefix(sessionID, command string) bool {
	prefix := SafeApprovalPrefix(command)
	if prefix == "" {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	set := rt.allowedPrefixes[sessionID]
	if len(set) == 0 {
		return false
	}
	_, ok := set[prefix]
	return ok
}

// SafeApprovalPrefix extracts a normalized 1-2 token command prefix eligible
// for session-scoped approval memory, returning "" for chained or high-risk shells.
func SafeApprovalPrefix(command string) string {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return ""
	}
	for _, forbidden := range []string{"&&", "||", ";", "|", ">", "<", "`", "$(", "\n", "\r"} {
		if strings.Contains(trimmed, forbidden) {
			return ""
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ""
	}
	head := strings.ToLower(filepath.Base(strings.Trim(fields[0], `"'`)))
	switch head {
	case "rm", "del", "erase", "rd", "rmdir", "format", "diskpart",
		"shutdown", "reboot", "poweroff", "reg", "regedit",
		"taskkill", "kill", "cmd", "cmd.exe", "powershell", "powershell.exe",
		"pwsh", "pwsh.exe", "bash", "sh", "wsl", "wsl.exe":
		return ""
	}
	if len(fields) >= 2 && !strings.HasPrefix(fields[1], "-") && !strings.ContainsAny(fields[1], `/\:*?`) {
		return head + " " + strings.ToLower(fields[1])
	}
	return head
}

func (rt *Runtime) pruneApprovalsLocked() {
	now := time.Now()
	for key, item := range rt.approvals {
		if item.Expires.Before(now) {
			delete(rt.approvals, key)
		}
	}
}

func clip(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

func secret(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// ApprovalError is the tool error for a command that still needs the audit page.
func ApprovalError(reason, id, where, command string) error {
	return toolerr.Newf(
		"Refused a destructive command (%s). The owner must approve request %s on the audit page (%s), then retry the same command with Confirm set to true. Command: %s",
		reason, id, where, command,
	)
}
