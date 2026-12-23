package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCanonicalFollowsSymlinkBeforeDotDot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dir"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	got := Canonical(root + "/link/../secret")
	want := Canonical(filepath.Join(outside, "secret"))
	if got != want {
		t.Fatalf("canonical %s, want %s", got, want)
	}
	rt := New(1000, root)
	if _, err := rt.EnsureAllowed(root + "/link/../secret"); err == nil {
		t.Fatal("symlink escape should be denied")
	}
	inside := filepath.Join(root, "note.txt")
	if _, err := rt.EnsureAllowed(inside); err != nil {
		t.Fatal(err)
	}
}

func TestSensitivePathInsideWorkspaceIsDenied(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	rt := New(1000, home)
	if _, err := rt.EnsureAllowed(filepath.Join(home, ".ssh", "id_rsa")); err == nil {
		t.Fatal("ssh key should be denied")
	}
}

func TestEnsureAllowedAcrossWorkspaces(t *testing.T) {
	main := t.TempDir()
	extra := t.TempDir()
	outside := t.TempDir()
	rt := New(1000, main, extra)
	if rt.Root() != Canonical(main) {
		t.Fatalf("root must stay the main workspace: %s", rt.Root())
	}
	roots := rt.Roots()
	if len(roots) != 2 || roots[0] != Canonical(main) || roots[1] != Canonical(extra) {
		t.Fatalf("roots %#v", roots)
	}
	for _, p := range []string{main, filepath.Join(main, "a.txt"), extra, filepath.Join(extra, "b.txt")} {
		if _, err := rt.EnsureAllowed(p); err != nil {
			t.Fatalf("path %s should be allowed: %v", p, err)
		}
	}
	if _, err := rt.EnsureAllowed(filepath.Join(outside, "c.txt")); err == nil {
		t.Fatal("outside path should be denied")
	}
	rt1 := New(1000, main)
	if len(rt1.Roots()) != 1 {
		t.Fatalf("single-arg New should yield one root, got %#v", rt1.Roots())
	}
}

func TestClaimBlocksTheOtherSession(t *testing.T) {
	root := t.TempDir()
	rt := New(1000, root)
	path := filepath.Join(root, "shared.txt")
	alpha := rt.Session("alpha")
	if err := rt.EnsureClaim(alpha, path); err != nil {
		t.Fatal(err)
	}
	beta := rt.Session("beta")
	if err := rt.EnsureClaim(beta, path); err == nil {
		t.Fatal("second session should be blocked")
	}
	if err := rt.EnsureClaim(alpha, path); err != nil {
		t.Fatal(err)
	}
}

func TestSameOAuthClientSharesClaims(t *testing.T) {
	root := t.TempDir()
	rt := New(1000, root)
	path := filepath.Join(root, "shared.txt")
	dir := filepath.Join(root, "proj")
	child := filepath.Join(dir, "note.txt")
	first := rt.Session("one", "client:gemini")
	if err := rt.EnsureClaim(first, path); err != nil {
		t.Fatal(err)
	}
	if err := rt.EnsureClaim(first, dir); err != nil {
		t.Fatal(err)
	}
	if first.ClaimOwner() != "client:gemini" {
		t.Fatalf("owner %q", first.ClaimOwner())
	}
	later := rt.Session("two", "client:gemini")
	if err := rt.EnsureClaim(later, path); err != nil {
		t.Fatal(err)
	}
	if err := rt.EnsureClaim(later, child); err != nil {
		t.Fatal(err)
	}
	stranger := rt.Session("three", "client:other")
	if err := rt.EnsureClaim(stranger, path); err == nil || !strings.Contains(err.Error(), "claimed") {
		t.Fatalf("different owner should be blocked, got %v", err)
	}
	if err := rt.EnsureClaim(stranger, child); err == nil || !strings.Contains(err.Error(), "claimed") {
		t.Fatalf("different owner should be blocked on a child path, got %v", err)
	}
}

func TestMissingOwnerDoesNotShareClaims(t *testing.T) {
	root := t.TempDir()
	rt := New(1000, root)
	path := filepath.Join(root, "solo.txt")
	// A session id that looks like a client owner must not share with that client.
	lookalike := rt.Session("client:gemini")
	if lookalike.ClaimOwner() != "session:client:gemini" {
		t.Fatalf("unowned claim owner %q", lookalike.ClaimOwner())
	}
	if err := rt.EnsureClaim(lookalike, path); err != nil {
		t.Fatal(err)
	}
	owned := rt.Session("owned", "client:gemini")
	if err := rt.EnsureClaim(owned, path); err == nil || !strings.Contains(err.Error(), "claimed") {
		t.Fatalf("oauth owner must not match an unowned session id, got %v", err)
	}
	plain := rt.Session("plain")
	if plain.ClaimOwner() != "session:plain" {
		t.Fatalf("claim owner %q", plain.ClaimOwner())
	}
	if err := rt.EnsureClaim(plain, path); err == nil {
		t.Fatal("two sessions without owners should conflict")
	}
	blank := rt.Session("blank", "  ")
	if blank.ClaimOwner() != "session:blank" {
		t.Fatalf("blank owner was stored: %q", blank.ClaimOwner())
	}
	if err := rt.EnsureClaim(blank, path); err == nil {
		t.Fatal("blank owner should not share claims")
	}
	none := rt.Session("none", "")
	if err := rt.EnsureClaim(none, path); err == nil {
		t.Fatal("empty owner should not share claims")
	}
	// A later authenticated call on an existing session may set the owner.
	// An empty owner must not clear one that was already recorded.
	stamped := rt.Session("kept", "client:gemini")
	rt.Session("kept", "")
	if stamped.ClaimOwner() != "client:gemini" {
		t.Fatalf("empty owner cleared the client: %q", stamped.ClaimOwner())
	}
}

func TestCommandStartsInTheWorkspace(t *testing.T) {
	root := t.TempDir()
	rt := New(2000, root)
	session := rt.Session("alpha")
	cmd := "pwd"
	if stdruntime.GOOS == "windows" {
		cmd = "cd"
	}
	text, err := RunCommand(rt, session, cmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(text), strings.ToLower(root)) || !strings.Contains(text, "code 0") {
		t.Fatalf("%s: %s", cmd, text)
	}
}

func TestCommandReturnsOutput(t *testing.T) {
	rt := New(2000, t.TempDir())
	cmd := "printf ready"
	if stdruntime.GOOS == "windows" {
		cmd = "echo ready"
	}
	text, err := RunCommand(rt, rt.Session("alpha"), cmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "ready") || !strings.Contains(text, "code 0") {
		t.Fatalf("%s: %s", cmd, text)
	}
}

func TestDestructiveCommandRequiresConfirmation(t *testing.T) {
	rt := New(2000, t.TempDir())
	rt.SetSandbox(false)
	if _, err := RunCommand(rt, rt.Session("alpha"), "rm -rf /", false, 5000, false); err == nil {
		t.Fatal("expected refusal")
	}
	text, err := RunCommand(rt, rt.Session("alpha"), "git reset --hard", false, 5000, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "Refused") {
		t.Fatalf("confirmed command was refused: %s", text)
	}
}

func TestLongCommandReturnsATask(t *testing.T) {
	rt := New(3000, t.TempDir())
	session := rt.Session("alpha")
	cmd := "sleep 0.8; printf done"
	if stdruntime.GOOS == "windows" {
		cmd = "ping -n 2 127.0.0.1 >nul && echo done"
	}
	started, err := RunCommand(rt, session, cmd, false, 500, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(started, "task id:") {
		t.Fatalf("expected a task: %s", started)
	}
	taskID := strings.TrimSpace(strings.Split(strings.Split(started, "task id: ")[1], "\n")[0])
	finished, err := ManageTask(rt, session, "status", taskID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(finished, "done") || !strings.Contains(finished, "code 0") {
		t.Fatalf("status: %s", finished)
	}
	t.Cleanup(func() { rt.KillAll() })
}

func TestKilledBackgroundTaskReportsCanceled(t *testing.T) {
	rt := New(2000, t.TempDir())
	session := rt.Session("alpha")
	cmd := "sleep 30"
	if stdruntime.GOOS == "windows" {
		cmd = "ping -n 30 127.0.0.1 >nul"
	}
	started, err := RunCommand(rt, session, cmd, false, 500, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(started, "task id: ") {
		t.Fatalf("expected background task id, got: %s", started)
	}
	taskID := strings.TrimSpace(strings.Split(strings.Split(started, "task id: ")[1], "\n")[0])
	if _, err := ManageTask(rt, session, "kill", taskID, nil); err != nil {
		t.Fatal(err)
	}
	status, err := ManageTask(rt, session, "status", taskID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "canceled") {
		t.Fatalf("status: %s", status)
	}
}

func TestAuditLogJSONLAndUTF8Clip(t *testing.T) {
	longCN := strings.Repeat("中", 600)
	clipped := clip(longCN, 500)
	if !utf8.ValidString(clipped) || utf8.RuneCountInString(clipped) != 501 {
		t.Fatalf("clipped runes=%d valid=%v", utf8.RuneCountInString(clipped), utf8.ValidString(clipped))
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "sub", "audit.jsonl")
	rt := New(1000, dir)
	rt.SetAuditLog(logPath)
	rt.Record("sess-1", "read_file", `{"Path":"/a/中文"}`, "内容", false)

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d: %s", len(lines), string(data))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["tool"] != "read_file" || rec["session"] != "sess-1" || rec["isError"] != false {
		t.Fatalf("record %#v", rec)
	}
	if stdruntime.GOOS != "windows" {
		info, err := os.Stat(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", info.Mode().Perm())
		}
	}

	// Rotation when existing file meets maxAuditFileBytes.
	if err := os.WriteFile(logPath, make([]byte, maxAuditFileBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	rt.Record("sess-1", "write_file", `{}`, "ok", false)
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup: %v", err)
	}
	after, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `"tool":"write_file"`) {
		t.Fatalf("rotated file missing new entry: %s", string(after))
	}
}

func TestKillAllInvokesOnClose(t *testing.T) {
	rt := New(1000, t.TempDir())
	called := 0
	rt.OnClose(func() { called++ })
	rt.OnClose(nil)
	rt.KillAll()
	if called != 1 {
		t.Fatalf("OnClose called %d times, want 1", called)
	}
}

func TestMaxDoneTasksPruning(t *testing.T) {
	rt := New(1000, t.TempDir())
	session := rt.Session("alpha")
	total := maxDoneTasks + 5
	for i := 1; i <= total; i++ {
		ch := make(chan struct{})
		close(ch)
		task := &Task{
			ID:      session.ID + "/task-" + string(rune('a'+i-1)),
			Command: "echo",
			seq:     i,
			Status:  "DONE",
			done:    ch,
		}
		rt.remember(session, task)
	}
	if len(session.tasks) != maxDoneTasks {
		t.Fatalf("kept %d tasks, want %d", len(session.tasks), maxDoneTasks)
	}
	for i := 1; i <= 5; i++ {
		oldID := session.ID + "/task-" + string(rune('a'+i-1))
		if _, exists := session.tasks[oldID]; exists {
			t.Fatalf("oldest finished task %s should have been pruned", oldID)
		}
	}
	newestID := session.ID + "/task-" + string(rune('a'+total-1))
	if _, exists := session.tasks[newestID]; !exists {
		t.Fatalf("newest finished task %s should remain", newestID)
	}
}

func TestManageTaskListClipsLongCommand(t *testing.T) {
	rt := New(500, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	session := rt.Session("alpha")
	longCmd := "sleep 5\n# " + strings.Repeat("a", 400)
	if stdruntime.GOOS == "windows" {
		longCmd = "ping -n 5 127.0.0.1 & rem " + strings.Repeat("a", 400)
	}
	started, err := RunCommand(rt, session, longCmd, false, 200, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(started, "task id:") {
		t.Fatalf("expected background task: %s", started)
	}
	listed, err := ManageTask(rt, session, "list", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listed, "\n") {
		t.Fatalf("expected single line list output, got %q", listed)
	}
	if !strings.Contains(listed, "…") || len(listed) > 260 {
		t.Fatalf("expected clipped command in task list, got len=%d %q", len(listed), listed)
	}
}

func TestYoloModeSkipsConfirmationAndEnvVar(t *testing.T) {
	t.Setenv("GEMINI_HANDS_YOLO", "1")
	rt := New(2000, t.TempDir())
	if !rt.Yolo() {
		t.Fatal("GEMINI_HANDS_YOLO=1 should enable Yolo()")
	}
	rt.SetSandbox(false)
	cmd := "git init -q && git config user.email a@b.example && git config user.name T && git commit --allow-empty -qm init && git reset --hard"
	text, err := RunCommand(rt, rt.Session("alpha"), cmd, false, 5000, false)
	if err != nil {
		t.Fatalf("expected YOLO unsandboxed command to succeed without Confirm: %v", err)
	}
	if strings.Contains(text, "Refused") || !strings.Contains(text, "code 0") {
		t.Fatalf("unexpected YOLO output: %s", text)
	}
	rt.SetWebApproval(true, "https://example.test/web")
	remoteText, err := RunCommand(rt, rt.Session("alpha"), cmd, false, 5000, false)
	if err != nil {
		t.Fatalf("expected YOLO command to bypass SetWebApproval: %v", err)
	}
	if strings.Contains(remoteText, "Refused") || !strings.Contains(remoteText, "code 0") {
		t.Fatalf("unexpected remote YOLO output: %s", remoteText)
	}
	if pending := rt.PendingApprovals(); len(pending) != 0 {
		t.Fatalf("expected no pending approvals in YOLO mode, got %+v", pending)
	}
}

func TestRunCommandContextCancellationKeepsTaskTracked(t *testing.T) {
	rt := New(5000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	session := rt.Session("cancel-sess")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	cmd := "sleep 30"
	if stdruntime.GOOS == "windows" {
		cmd = "ping -n 30 127.0.0.1"
	}
	_, err := RunCommandContext(ctx, rt, session, cmd, false, 5000, false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("RunCommandContext did not abort promptly on ctx cancel")
	}
	running := rt.RunningTasks()
	if len(running) != 1 {
		t.Fatalf("expected canceled wait to keep task tracked, got %d", len(running))
	}
	if !KillByID(rt, running[0].ID) {
		t.Fatalf("failed to kill tracked task %s", running[0].ID)
	}
}

func TestApprovalsCapAndPathLockCleanup(t *testing.T) {
	rt := New(1000, t.TempDir())
	for i := 0; i < maxApprovals+20; i++ {
		rt.RequestApproval("sess", "rm -rf /tmp/test-"+strconv.Itoa(i), "test")
	}
	if pending := rt.PendingApprovals(); len(pending) > maxApprovals {
		t.Fatalf("approvals grew past cap: %d > %d", len(pending), maxApprovals)
	}

	path := filepath.Join(rt.Workspace, "locked.txt")
	if err := rt.WithPath(path, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	remaining := len(rt.locks)
	rt.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected rt.locks to clean up after release, got %d", remaining)
	}
}
