// Package runtime holds workspace checks, session claims, and background commands.
package runtime

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/guard"
	"github.com/luckfu/gemini-hands/internal/toolerr"
)

const sessionIdle = 2 * time.Hour

// Runtime is the process-wide tool state for one workspace.
type Runtime struct {
	HoldMs     int
	Workspace  string
	Workspaces []string // canonical extra roots, in addition to Workspace

	mu                 sync.Mutex
	sessions           map[string]*Session
	memories           map[string]map[string]MemoryEntry
	plans              map[string]*Plan
	locks              map[string]*pathLock
	requireWeb         bool
	approvalURL        string
	yolo               bool
	sandboxEnabled     bool
	sandboxHideSecrets bool
	sandboxHome        string
	sandboxRO          []string
	activity           []Activity
	approvals          map[string]Approval
	allowedPrefixes    map[string]map[string]struct{}
	approvalObserver   func(Approval)
	closers            []func()
	auditPath          string
	auditFileMu        sync.Mutex
	claimOwnerLookup   func(token string) string
}

// Session is one MCP client. A path it writes is claimed against other sessions,
// unless those sessions belong to the same OAuth client.
type Session struct {
	ID       string
	tasks    map[string]*Task
	notices  []notice
	claims   map[string]struct{}
	owner    string
	step     int
	lastSeen time.Time
}

type pathLock struct {
	mu   sync.Mutex
	refs int
}

type notice struct {
	taskID string
	text   string
}

// New returns a runtime for workspace. holdMs is how long a non-daemon command may block.
func New(holdMs int, workspace string, workspaces ...string) *Runtime {
	if holdMs <= 0 {
		holdMs = 45_000
	}
	roots := []string{Canonical(workspace)}
	for _, w := range workspaces {
		c := Canonical(w)
		dup := false
		for _, r := range roots {
			if SamePath(c, r) {
				dup = true
				break
			}
		}
		if !dup {
			roots = append(roots, c)
		}
	}
	return &Runtime{
		HoldMs:             holdMs,
		Workspace:          workspace,
		Workspaces:         roots[1:],
		sessions:           make(map[string]*Session),
		memories:           make(map[string]map[string]MemoryEntry),
		plans:              make(map[string]*Plan),
		locks:              make(map[string]*pathLock),
		yolo:               os.Getenv("GEMINI_HANDS_YOLO") == "1",
		sandboxEnabled:     sandboxAvailable(),
		sandboxHideSecrets: os.Getenv("GEMINI_HANDS_SANDBOX_HIDE_SECRETS") == "1",
	}
}

// Yolo reports whether unconditional YOLO mode (no client/server confirmations) is active.
func (rt *Runtime) Yolo() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.yolo
}

// SetYolo enables or disables YOLO mode while preserving OS sandboxing and workspace limits.
func (rt *Runtime) SetYolo(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.yolo = enabled
}

// SandboxActive reports whether OS-level command sandboxing (e.g. macOS Seatbelt) is enabled.
func (rt *Runtime) SandboxActive() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxEnabled
}

// SetSandbox enables or disables OS-level command sandboxing when supported on this platform.
func (rt *Runtime) SetSandbox(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxEnabled = enabled && sandboxAvailable()
}

// SandboxHideSecrets reports whether opt-in home hiding and secret-like
// environment filtering is requested. It takes effect only while the OS
// sandbox is active.
func (rt *Runtime) SandboxHideSecrets() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxHideSecrets
}

// SetSandboxHideSecrets enables or disables opt-in home hiding and
// secret-like environment filtering. The change applies to later commands
// only while the OS sandbox is active.
func (rt *Runtime) SetSandboxHideSecrets(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxHideSecrets = enabled
}

// SandboxMode returns the active sandbox backend name ("seatbelt" or "none").
func (rt *Runtime) SandboxMode() string {
	if rt.SandboxActive() {
		return sandboxName()
	}
	return "none"
}

func (rt *Runtime) auditDeniedPaths() []string {
	rt.mu.Lock()
	p := rt.auditPath
	rt.mu.Unlock()
	if p == "" {
		return nil
	}
	return []string{p, p + ".1"}
}

// SetSandboxReadOnly replaces the list of extra host paths mounted or allowed read-only inside the sandbox.
func (rt *Runtime) SetSandboxReadOnly(paths []string) {
	norm := normalizeReadOnlyPaths(paths)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxRO = norm
}

// SandboxReadOnly returns a copy of extra read-only host paths configured for the sandbox.
func (rt *Runtime) SandboxReadOnly() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]string, len(rt.sandboxRO))
	copy(out, rt.sandboxRO)
	return out
}

// SandboxHome lazily creates and returns the isolated writable virtual $HOME for sandboxed commands.
// Returns "" when sandboxing is inactive.
func (rt *Runtime) SandboxHome() string {
	rt.mu.Lock()
	if !rt.sandboxEnabled {
		rt.mu.Unlock()
		return ""
	}
	if rt.sandboxHome != "" {
		existing := rt.sandboxHome
		rt.mu.Unlock()
		return existing
	}
	rt.mu.Unlock()

	realHome, _ := os.UserHomeDir()
	created, err := prepareSandboxHome(realHome)
	if err != nil {
		return ""
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.sandboxEnabled {
		_ = os.RemoveAll(created)
		return ""
	}
	if rt.sandboxHome == "" {
		rt.sandboxHome = created
		return created
	}
	_ = os.RemoveAll(created)
	return rt.sandboxHome
}

// OnClose registers a callback invoked when KillAll shuts down the runtime.
func (rt *Runtime) OnClose(fn func()) {
	if fn == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.closers = append(rt.closers, fn)
}

// Root is the canonical workspace directory file tools are confined to.
func (rt *Runtime) Root() string {
	return Canonical(rt.Workspace)
}

// Roots returns all canonical workspace directories (main first).
func (rt *Runtime) Roots() []string {
	out := []string{Canonical(rt.Workspace)}
	out = append(out, rt.Workspaces...)
	return out
}

// Session returns the session for an MCP session id, creating it when needed.
// owner, when non-empty, names the authenticated OAuth client behind the
// request. Sessions with the same owner share write claims. An empty owner
// leaves claims on this session alone, which is how local and stdio behave.
func (rt *Runtime) Session(id string, owner ...string) *Session {
	if id == "" {
		id = "stateless"
	}
	now := time.Now()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.dropIdle(now, id)
	found := rt.sessions[id]
	if found == nil {
		found = &Session{
			ID:     id,
			tasks:  make(map[string]*Task),
			claims: make(map[string]struct{}),
		}
		rt.sessions[id] = found
	}
	if len(owner) > 0 {
		if name := strings.TrimSpace(owner[0]); name != "" {
			found.owner = name
		}
	}
	found.lastSeen = now
	return found
}

// SetClaimOwnerLookup registers how an OAuth access token maps to a claim owner.
// The HTTP server sets this. Local and stdio leave it unset, so claims stay per session.
func (rt *Runtime) SetClaimOwnerLookup(fn func(token string) string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.claimOwnerLookup = fn
}

// ClaimOwnerForToken returns the OAuth claim owner for a bearer token.
// It is empty when the token is not an OAuth access token, including static
// bearer tokens and requests with no lookup registered.
func (rt *Runtime) ClaimOwnerForToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" || rt == nil {
		return ""
	}
	rt.mu.Lock()
	fn := rt.claimOwnerLookup
	rt.mu.Unlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn(token))
}

// ClaimOwner is who a write claim belongs to.
// An OAuth client owner is returned as stored. A missing owner is namespaced
// by session id so it cannot match a client owner or another session.
func (s *Session) ClaimOwner() string {
	if s == nil {
		return ""
	}
	if s.owner != "" {
		return s.owner
	}
	return "session:" + s.ID
}

// SessionScope returns the state/claim scope key for sessionID ("client:<id>"
// for OAuth sessions, or "session:<id>" for local, stdio, and static-bearer sessions).
func (rt *Runtime) SessionScope(sessionID string) string {
	if rt == nil {
		if sessionID == "" {
			sessionID = "stateless"
		}
		return "session:" + sessionID
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, _ := rt.scopeKeyLocked(sessionID)
	return scope
}

func (rt *Runtime) dropIdle(now time.Time, keep string) {
	dropped := false
	for id, session := range rt.sessions {
		if id == keep || session.busy() {
			continue
		}
		if now.Sub(session.lastSeen) > sessionIdle {
			delete(rt.sessions, id)
			dropped = true
		}
	}
	if !dropped {
		return
	}
	activeOwners := make(map[string]struct{}, len(rt.sessions))
	for _, s := range rt.sessions {
		activeOwners[s.ClaimOwner()] = struct{}{}
	}
	for owner := range rt.memories {
		if _, ok := activeOwners[owner]; !ok {
			delete(rt.memories, owner)
		}
	}
	for owner := range rt.plans {
		if _, ok := activeOwners[owner]; !ok {
			delete(rt.plans, owner)
		}
	}
}

func (s *Session) busy() bool {
	for _, task := range s.tasks {
		task.mu.Lock()
		running := task.Status == "RUNNING"
		task.mu.Unlock()
		if running {
			return true
		}
	}
	return false
}

// Allowed reports whether path is inside the workspace and not sensitive.
func (rt *Runtime) Allowed(path string) bool {
	_, err := rt.EnsureAllowed(path)
	return err == nil
}

// EnsureAllowed returns the canonical path or a tool error.
func (rt *Runtime) EnsureAllowed(path string) (string, error) {
	cleaned := Canonical(path)
	if guard.IsSensitive(cleaned) || guard.IsSensitive(path) {
		return "", toolerr.Newf("Access to sensitive path %s is denied", path)
	}
	for _, root := range rt.Roots() {
		if SamePath(cleaned, root) || Within(cleaned, root) {
			return cleaned, nil
		}
	}
	return "", toolerr.Newf("Path %s is outside the configured workspaces (%s)", path, strings.Join(rt.Roots(), ", "))
}

// WithPath runs fn while holding the lock for a canonical path.
func (rt *Runtime) WithPath(path string, fn func() error) error {
	key := pathKey(path)
	rt.mu.Lock()
	lk := rt.locks[key]
	if lk == nil {
		lk = &pathLock{}
		rt.locks[key] = lk
	}
	lk.refs++
	rt.mu.Unlock()
	lk.mu.Lock()
	defer func() {
		lk.mu.Unlock()
		rt.mu.Lock()
		lk.refs--
		if lk.refs == 0 && rt.locks[key] == lk {
			delete(rt.locks, key)
		}
		rt.mu.Unlock()
	}()
	return fn()
}

// EnsureClaim records path for this session, or refuses it when another session owns it or a parent or child.
// Sessions of the same OAuth client do not conflict. Sessions with no owner stay isolated from each other.
func (rt *Runtime) EnsureClaim(session *Session, path string) error {
	target := Canonical(path)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	owner := session.ClaimOwner()
	for _, other := range rt.sessions {
		if other.ID == session.ID || other.ClaimOwner() == owner {
			continue
		}
		for claimed := range other.claims {
			if SamePath(target, claimed) || Within(target, claimed) || Within(claimed, target) {
				return toolerr.Newf(
					"%s is claimed by another Gemini session (%s). Work in a different directory, or wait until that session finishes.",
					path, other.ID,
				)
			}
		}
	}
	session.claims[pathKey(target)] = struct{}{}
	return nil
}

// NextStep returns the next per-session task number.
func (rt *Runtime) NextStep(session *Session) int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session.step++
	return session.step
}

// TakeNotices returns pending background-task notices once.
// A notice for skipTask is dropped because the caller is already returning that task.
func (rt *Runtime) TakeNotices(sessionID, skipTask string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session := rt.sessions[sessionID]
	if session == nil || len(session.notices) == 0 {
		return ""
	}
	var lines []string
	for _, item := range session.notices {
		if item.taskID == skipTask {
			continue
		}
		lines = append(lines, item.text)
	}
	session.notices = nil
	if len(lines) == 0 {
		return ""
	}
	return "\n\n" + joinNotices(lines)
}

func (rt *Runtime) addNotice(sessionID, taskID, text string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session := rt.sessions[sessionID]
	if session == nil {
		return
	}
	session.notices = append(session.notices, notice{taskID: taskID, text: text})
}

func joinNotices(lines []string) string {
	out := lines[0]
	for _, line := range lines[1:] {
		out += "\n\n" + line
	}
	return out
}
