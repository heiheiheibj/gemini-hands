package runtime

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/internal/guard"
	"github.com/luckfu/gemini-hands/internal/toolerr"
)

const (
	maxReturnBytes = 10_240
	maxOutputBytes = 1_000_000
	maxDoneTasks   = 20
)

// Task is one run_command process.
type Task struct {
	ID      string
	Command string
	seq     int

	mu         sync.Mutex
	Status     string
	ExitCode   int
	background bool
	output     []byte
	done       chan struct{}
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	once       sync.Once
}

func (t *Task) finished() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func (t *Task) snapshot() (status string, output []byte, exitCode int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status, append([]byte(nil), t.output...), t.ExitCode
}

// RunCommand starts a shell command in the workspace.
func RunCommand(rt *Runtime, session *Session, command string, daemon bool, waitMs int, confirm bool) (string, error) {
	return RunCommandContext(context.Background(), rt, session, command, daemon, waitMs, confirm)
}

// RunCommandContext starts a shell command in the workspace and stops waiting if ctx is canceled.
// When ctx is canceled while waiting, the running process stays tracked as a background task so it
// can still be listed or killed via manage_task, /web, or KillAll.
func RunCommandContext(ctx context.Context, rt *Runtime, session *Session, command string, daemon bool, waitMs int, confirm bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(command) == "" {
		return "", toolerr.New("CommandLine is required")
	}
	if err := approveCommand(rt, session, command, confirm); err != nil {
		return "", err
	}
	workspace, err := ensureWorkspace(rt.Workspace)
	if err != nil {
		return "", err
	}
	clamped := waitMs
	if clamped < 500 {
		clamped = 500
	}
	if clamped > 10_000 {
		clamped = 10_000
	}
	hold := clamped
	if !daemon && waitMs > 500 && rt.HoldMs > hold {
		hold = rt.HoldMs
	}
	step := rt.NextStep(session)
	taskID := fmt.Sprintf("%s/task-%d", session.ID, step)
	cmd := shellCommand(command)
	sandboxHome := ""
	hideSecrets := false
	if rt.SandboxActive() {
		hideSecrets = rt.SandboxHideSecrets()
		sandboxHome = rt.SandboxHome()
		wrapped, sErr := wrapSandboxCommand(cmd, workspace, sandboxHome, rt.SandboxReadOnly(), rt.auditDeniedPaths(), hideSecrets, rt.Workspaces...)
		if sErr != nil {
			return "", toolerr.Newf("run_command sandbox failed: %s", sErr.Error())
		}
		cmd = wrapped
	}
	cmd.Dir = workspace
	cmd.Env = commandEnv(workspace, sandboxHome, hideSecrets, rt.SandboxReadOnly())
	setSysProcAttr(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", toolerr.Newf("run_command failed: %s", err.Error())
	}
	task := &Task{
		ID:       taskID,
		Command:  command,
		seq:      step,
		Status:   "RUNNING",
		ExitCode: 0,
		done:     make(chan struct{}),
		cmd:      cmd,
		stdin:    stdin,
	}
	cmd.Stdout = task
	cmd.Stderr = task
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return "", toolerr.Newf("run_command failed: %s", err.Error())
	}
	rt.remember(session, task)
	go task.wait(rt, session.ID)
	finished, canceled := waitDoneCtx(ctx, task, hold)
	if finished {
		rt.forget(session, task.ID)
		return task.finishedText(), nil
	}
	task.mu.Lock()
	if task.Status != "RUNNING" {
		task.mu.Unlock()
		rt.forget(session, task.ID)
		return task.finishedText(), nil
	}
	task.background = true
	task.mu.Unlock()
	if canceled {
		return "", ctx.Err()
	}
	_, output, _ := task.snapshot()
	return fmt.Sprintf(
		"Tool is running as a background task with task id: %s\nLog output:\n%s\nCall manage_task with Action \"status\" and TaskId \"%s\" to wait for it.",
		task.ID, tailText(output, 1000), task.ID,
	), nil
}

// ManageTask lists, waits on, writes to, or kills a background command.
func ManageTask(rt *Runtime, session *Session, action, taskID string, data *string) (string, error) {
	return ManageTaskContext(context.Background(), rt, session, action, taskID, data)
}

// ManageTaskContext lists, waits on, writes to, or kills a background command, respecting ctx cancellation while waiting.
func ManageTaskContext(ctx context.Context, rt *Runtime, session *Session, action, taskID string, data *string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if action == "list" {
		rt.mu.Lock()
		var rows []string
		for _, task := range session.tasks {
			status, _, _ := task.snapshot()
			cmdLine := strings.Join(strings.Fields(task.Command), " ")
			rows = append(rows, fmt.Sprintf("%s %s %s", task.ID, status, clip(cmdLine, 200)))
		}
		rt.mu.Unlock()
		if len(rows) == 0 {
			return "No tasks", nil
		}
		return strings.Join(rows, "\n"), nil
	}
	if taskID == "" {
		return "", toolerr.New("TaskId is required for this action")
	}
	task := rt.findTask(session, taskID)
	if task == nil {
		return "", toolerr.Newf("task %s was not found in this session", taskID)
	}
	switch action {
	case "kill":
		task.kill()
		return "Killed " + task.ID, nil
	case "send_input":
		if data == nil {
			return "", toolerr.New("Input is required for send_input")
		}
		task.mu.Lock()
		running := task.Status == "RUNNING"
		stdin := task.stdin
		task.mu.Unlock()
		if !running || stdin == nil {
			return "", toolerr.New("task is not accepting input")
		}
		if _, err := io.WriteString(stdin, *data); err != nil {
			return "", toolerr.New("task is not accepting input")
		}
		return "Sent input to " + task.ID, nil
	case "status":
		finished, canceled := waitDoneCtx(ctx, task, rt.HoldMs)
		if canceled {
			return "", ctx.Err()
		}
		if !finished {
			_, output, _ := task.snapshot()
			return fmt.Sprintf("%s is still running\n%s", task.ID, tailText(output, 1000)), nil
		}
		return task.finishedText(), nil
	default:
		return "", toolerr.Newf("unknown Action %s", action)
	}
}

// KillAll stops every command this runtime started and invokes registered close hooks.
func (rt *Runtime) KillAll() int {
	rt.mu.Lock()
	var tasks []*Task
	for _, session := range rt.sessions {
		for _, task := range session.tasks {
			tasks = append(tasks, task)
		}
	}
	closers := make([]func(), len(rt.closers))
	copy(closers, rt.closers)
	sbHome := rt.sandboxHome
	rt.sandboxHome = ""
	rt.mu.Unlock()
	n := 0
	for _, task := range tasks {
		if task.kill() {
			n++
		}
	}
	for _, fn := range closers {
		fn()
	}
	if sbHome != "" {
		_ = os.RemoveAll(sbHome)
	}
	return n
}

func (rt *Runtime) remember(session *Session, task *Task) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session.tasks[task.ID] = task
	rt.pruneDoneTasksLocked(session)
}

func (rt *Runtime) pruneSessionTasks(sessionID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session := rt.sessions[sessionID]
	if session == nil {
		return
	}
	rt.pruneDoneTasksLocked(session)
}

func (rt *Runtime) pruneDoneTasksLocked(session *Session) {
	var finished []*Task
	for _, item := range session.tasks {
		if !item.finished() {
			continue
		}
		item.mu.Lock()
		running := item.Status == "RUNNING"
		item.mu.Unlock()
		if !running {
			finished = append(finished, item)
		}
	}
	if len(finished) <= maxDoneTasks {
		return
	}
	sort.Slice(finished, func(i, j int) bool {
		if finished[i].seq != finished[j].seq {
			return finished[i].seq < finished[j].seq
		}
		return finished[i].ID < finished[j].ID
	})
	drop := len(finished) - maxDoneTasks
	for _, item := range finished[:drop] {
		delete(session.tasks, item.ID)
	}
}

func (rt *Runtime) forget(session *Session, taskID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	delete(session.tasks, taskID)
}

func (rt *Runtime) findTask(session *Session, taskID string) *Task {
	local := taskID
	if i := strings.LastIndex(taskID, "/"); i >= 0 {
		local = taskID[i+1:]
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for key, task := range session.tasks {
		if key == taskID || strings.HasSuffix(key, "/"+local) || task.ID == taskID {
			return task
		}
	}
	return nil
}

func (t *Task) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.output = append(t.output, p...)
	if len(t.output) > maxOutputBytes {
		t.output = append([]byte(nil), t.output[len(t.output)-maxOutputBytes:]...)
	}
	return len(p), nil
}

func (t *Task) wait(rt *Runtime, sessionID string) {
	err := t.cmd.Wait()
	_ = t.stdin.Close()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			code = -1
		}
	}
	t.mu.Lock()
	background := t.background
	if t.Status != "CANCELED" {
		t.Status = "DONE"
		t.ExitCode = code
	}
	status := t.Status
	t.mu.Unlock()
	if background {
		if status == "CANCELED" {
			rt.addNotice(sessionID, t.ID, fmt.Sprintf("Task %s was canceled.", t.ID))
		} else {
			rt.addNotice(sessionID, t.ID, fmt.Sprintf("Task %s finished with code %d.", t.ID, code))
		}
	}
	t.once.Do(func() { close(t.done) })
	rt.pruneSessionTasks(sessionID)
}

func (t *Task) kill() bool {
	t.mu.Lock()
	if t.Status != "RUNNING" {
		t.mu.Unlock()
		return false
	}
	t.Status = "CANCELED"
	cmd := t.cmd
	t.mu.Unlock()
	killProcess(cmd)
	return true
}

func (t *Task) finishedText() string {
	status, output, code := t.snapshot()
	body := formatOutput(output)
	if body == "" {
		body = "No output from the command."
	}
	if status == "CANCELED" {
		return "Command was canceled.\n\n" + body
	}
	return fmt.Sprintf("Command exited with code %d.\n\n%s", code, body)
}

func waitDoneCtx(ctx context.Context, task *Task, ms int) (finished bool, canceled bool) {
	if task.finished() {
		return true, false
	}
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-task.done:
		return true, false
	case <-ctx.Done():
		if task.finished() {
			return true, false
		}
		return false, true
	case <-timer.C:
		return task.finished(), false
	}
}

func approveCommand(rt *Runtime, session *Session, command string, confirm bool) error {
	if rt != nil && rt.Yolo() {
		return nil
	}
	required, where := rt.WebApproval()
	if !required {
		if rt.SandboxActive() {
			return nil
		}
		return guard.Refuse(command, confirm, rt.Workspace)
	}
	reason := guard.DestructiveReason(command, rt.Workspace)
	if reason == "" {
		return nil
	}
	if rt.HasAllowedPrefix(session.ID, command) {
		return nil
	}
	if confirm && rt.ConsumeApproval(session.ID, command) {
		return nil
	}
	if where == "" {
		where = "/web"
	}
	approval := rt.RequestApproval(session.ID, command, reason)
	return ApprovalError(reason, approval.ID, where, command)
}

// RunningTask describes an in-flight background command shown on the web console.
type RunningTask struct {
	ID      string
	Command string
}

// RunningTasks lists active background commands sorted by ID.
func (rt *Runtime) RunningTasks() []RunningTask {
	rt.mu.Lock()
	var tasks []*Task
	for _, session := range rt.sessions {
		for _, item := range session.tasks {
			tasks = append(tasks, item)
		}
	}
	rt.mu.Unlock()

	var out []RunningTask
	for _, item := range tasks {
		status, _, _ := item.snapshot()
		if status == "RUNNING" {
			out = append(out, RunningTask{ID: item.ID, Command: item.Command})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// KillByID stops a background command from any session. The audit page uses this.
func KillByID(rt *Runtime, id string) bool {
	rt.mu.Lock()
	var task *Task
	for _, session := range rt.sessions {
		for _, item := range session.tasks {
			if item.ID == id {
				task = item
			}
		}
	}
	rt.mu.Unlock()
	if task == nil {
		return false
	}
	return task.kill()
}

func ensureWorkspace(path string) (string, error) {
	info, err := os.Stat(path)
	if err == nil && !info.IsDir() {
		return "", toolerr.Newf("Workspace is not a directory: %s", path)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", toolerr.Newf("run_command failed: %s", err.Error())
	}
	return path, nil
}

func commandEnv(workspace, sandboxHome string, dropSecrets bool, extraRO []string) []string {
	overrides := map[string]string{
		"PWD":       workspace,
		"TERM":      "dumb",
		"PAGER":     "cat",
		"GIT_PAGER": "cat",
		"COLUMNS":   "80",
		"LINES":     "24",
	}
	existing := map[string]string{}
	for _, kv := range os.Environ() {
		key, val, _ := strings.Cut(kv, "=")
		existing[key] = val
	}
	if sandboxHome != "" {
		realHome, _ := os.UserHomeDir()
		for k, v := range sandboxEnvOverrides(realHome, sandboxHome, workspace, existing, dropSecrets, extraRO) {
			overrides[k] = v
		}
	}
	currentPath := existing["PATH"]
	var out []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if key == "PATH" {
			continue
		}
		if _, skip := overrides[key]; skip {
			continue
		}
		if dropSecrets && secretLikeEnvName(key) {
			continue
		}
		out = append(out, kv)
	}
	if merged := mergeEnvPath(currentPath); merged != "" {
		out = append(out, "PATH="+merged)
	}
	baseKeys := []string{"PWD", "TERM", "PAGER", "GIT_PAGER", "COLUMNS", "LINES"}
	baseSet := map[string]struct{}{}
	for _, key := range baseKeys {
		baseSet[key] = struct{}{}
		out = append(out, key+"="+overrides[key])
	}
	var extraKeys []string
	for key := range overrides {
		if _, ok := baseSet[key]; !ok {
			extraKeys = append(extraKeys, key)
		}
	}
	sort.Strings(extraKeys)
	for _, key := range extraKeys {
		out = append(out, key+"="+overrides[key])
	}
	return out
}

func formatOutput(raw []byte) string {
	text := decodeConsoleOutput(raw)
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	if len([]byte(text)) <= maxReturnBytes {
		return text
	}
	encoded := []byte(text)
	head := encoded
	if len(head) > 4000 {
		head = head[:4000]
	}
	tail := encoded
	if len(tail) > 4000 {
		tail = tail[len(tail)-4000:]
	}
	return strings.ToValidUTF8(string(head), "") + "\n<truncated>\n" + strings.ToValidUTF8(string(tail), "")
}

func tailText(raw []byte, limit int) string {
	text := strings.ToValidUTF8(decodeConsoleOutput(raw), "\uFFFD")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[len(runes)-limit:])
}
