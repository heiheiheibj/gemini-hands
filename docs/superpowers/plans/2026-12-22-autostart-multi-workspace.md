# 裸启动自动进服务 + 多工作目录支持 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让 `gemini-hands` 无参数裸启动在有配置时直接跑服务；让一个进程能平级授权多个工作目录（`workspace` 主目录 + `workspaces` 额外目录），并更新本机 exe 与 config。

**Architecture:** 配置层 `Config` 新增 `Workspaces []string`（`Parse`/`ToJSON`/`config set`/TUI 同步）；`Runtime` 持有 canonical 化的全部根目录，`EnsureAllowed` 遍历放行、cwd/技能索引仍用主目录；沙箱为每个根目录生成放行规则；`main()` 无参数分支改走 `runServe(nil)`。旧配置零迁移。

**Tech Stack:** Go 1.25，官方 MCP SDK、Bubble Tea/Lip Gloss、`encoding/json`、标准 `testing`。

## Global Constraints

- 出厂默认 `workspace` 仍是 `~`（HOME），**不写死盘符**；本机 `D:\`/`G:\` 只写入用户机器 `~/.gemini-hands/config.json`。
- `workspace` 是主目录（cwd、`$PWD`、技能索引基准）；`workspaces` 是额外目录；两者权限平级可读写。
- 旧 config（无 `workspaces` 字段）必须零迁移、行为不变。
- 路径校验复用 `config.ExpandWorkspace`（`~`/环境变量/引号/绝对路径/相对路径拒绝）；符号链接按 `runtime.Canonical` 判定；敏感路径全局拒绝。
- 参数沿用 PascalCase 工具约定；CLI 标志 kebab-case。
- 编译命令：`go build -o bin/gemini-hands ./cmd/gemini-hands`（Windows 本机目标产物 `bin/gemini-hands.exe`）。
- 全程 `go test ./...` 必须通过。

---

### Task 1: 配置模型 — `Config.Workspaces` 解析与序列化

**Files:**
- Modify: `internal/config/config.go:33-41` (struct), `:105-201` (Parse)
- Modify: `internal/config/ops.go:26-44` (ToJSON), `:154-188` (setKeys/coerce)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Consumes: `ExpandWorkspace(value string) (string, error)`（config.go:207）
- Produces: `Config.Workspaces []string`；`config set workspaces=a,b` → `[]string`；`Parse` 去重后写入。

- [ ] **Step 1: 写失败测试** — 在 `internal/config/config_test.go` 追加：

```go
func TestParseWorkspacesAndCompat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("HOME", home)
	cfg, err := Parse([]byte(`{"connect":"local","workspace":"~","workspaces":["D:\\", "~", "D:\\"],"listenPort":7676,"holdMs":45000}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != home {
		t.Fatalf("workspace %s, want %s", cfg.Workspace, home)
	}
	if len(cfg.Workspaces) != 1 || cfg.Workspaces[0] != home {
		t.Fatalf("workspaces %#v, want [%s] after dedup of ~ and duplicate", cfg.Workspaces, home)
	}
	old, err := Parse([]byte(`{"connect":"local","listenPort":7676}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Workspaces) != 0 {
		t.Fatalf("old config must have empty Workspaces, got %#v", old.Workspaces)
	}
	if _, err := Parse([]byte(`{"connect":"local","workspaces":["relative/path"]}`)); err == nil {
		t.Fatal("relative workspace must fail")
	}
}

func TestToJSONIncludesWorkspaces(t *testing.T) {
	cfg := Config{Connect: "local", ListenPort: 7676, HoldMs: 45000, Workspace: "D:\\", Workspaces: []string{"G:\\"}}
	m := cfg.ToJSON()
	v, ok := m["workspaces"].([]string)
	if !ok || len(v) != 1 || v[0] != "G:\\" {
		t.Fatalf("workspaces %#v", m["workspaces"])
	}
	cfg.Workspaces = nil
	if _, ok := cfg.ToJSON()["workspaces"]; ok {
		t.Fatal("empty workspaces should be omitted")
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/config -run 'TestParseWorkspacesAndCompat|TestToJSONIncludesWorkspaces' -v`
Expected: FAIL（`Config` 无 `Workspaces` 字段，编译失败）。

- [ ] **Step 3: 实现**

`internal/config/config.go` 的 `Config` 结构体（:33-41）加字段：

```go
	Workspace  string
	Workspaces []string
```

`Parse`（:113-121）的 raw 结构体加：

```go
		Workspaces    *[]string `json:"workspaces"`
```

`Parse` 中，在 workspace 解析（:175-182）之后追加：

```go
	var workspaces []string
	if raw.Workspaces != nil {
		seen := map[string]bool{strings.ToLower(filepath.Clean(workspace)): true}
		for _, item := range *raw.Workspaces {
			expanded, err := ExpandWorkspace(item)
			if err != nil {
				return Config{}, err
			}
			key := strings.ToLower(filepath.Clean(expanded))
			if seen[key] {
				continue
			}
			seen[key] = true
			workspaces = append(workspaces, expanded)
		}
	}
```

`Parse` 返回结构体（:192-200）加 `Workspaces: workspaces,`。

`internal/config/ops.go` `ToJSON`（:35-43）在 map 字面量后加：

```go
	if len(c.Workspaces) > 0 {
		m["workspaces"] = append([]string(nil), c.Workspaces...)
	}
	return m
```

（把原来的 `return map[string]any{...}` 改为 `m := map[string]any{...}` 再接上面。）

`setKeys`（:154-160）加 `"workspaces": "workspaces"`；`coerce`（:190-203）在 `listenPort/holdMs` 分支后加：

```go
	if field == "workspaces" {
		var out []string
		for _, part := range strings.Split(text, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, nil
	}
```

`ParseSetPairs` 错误信息里的 known 列表（:178）改成含 `workspaces`。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/config -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/config/config.go internal/config/ops.go internal/config/config_test.go
git commit -m "feat(config): support multiple workspace directories"
```

---

### Task 2: Runtime 多根目录白名单

**Files:**
- Modify: `internal/runtime/runtime.go:17-20` (struct), `:63-79` (New), `:206-209` (Root), `:342-353` (EnsureAllowed)
- Test: `internal/runtime/runtime_test.go`

**Interfaces:**
- Consumes: `Canonical(path)`, `SamePath`, `Within`（runtime/path.go）
- Produces: `func New(holdMs int, workspace string, workspaces ...string) *Runtime`（可变参数向后兼容）；`func (rt *Runtime) Roots() []string`。

- [ ] **Step 1: 写失败测试** — 追加到 `internal/runtime/runtime_test.go`：

```go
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
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/runtime -run TestEnsureAllowedAcrossWorkspaces -v`
Expected: FAIL（`New` 不接受第三参、`Roots` 未定义）。

- [ ] **Step 3: 实现**

`runtime.go` struct（:17-20）加字段：

```go
	Workspace  string
	Workspaces []string // canonical extra roots, in addition to Workspace
```

`New`（:63-79）改签名并初始化：

```go
func New(holdMs int, workspace string, workspaces ...string) *Runtime {
	if holdMs <= 0 {
		holdMs = 45_000
	}
	roots := []string{Canonical(workspace)}
	for _, w := range workspaces {
		c := Canonical(w)
		if SamePath(c, roots[0]) {
			continue
		}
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
```

`Root()` 之后（:209）加：

```go
// Roots returns all canonical workspace directories (main first).
func (rt *Runtime) Roots() []string {
	out := []string{Canonical(rt.Workspace)}
	out = append(out, rt.Workspaces...)
	return out
}
```

`EnsureAllowed`（:342-353）改判定：

```go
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
```

（`runtime.go` 已 import `strings`，见 :6。）

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/runtime -v`
Expected: PASS（含原有 `TestCanonicalFollowsSymlinkBeforeDotDot`、`TestSensitivePathInsideWorkspaceIsDenied`）。

- [ ] **Step 5: 提交**

```bash
git add internal/runtime/runtime.go internal/runtime/runtime_test.go
git commit -m "feat(runtime): check file paths against all workspaces"
```

---

### Task 3: 启动入口注入多目录 + healthz/server info

**Files:**
- Modify: `internal/server/server.go:69-86` (httpInfo), `:90-103` (Options/Handler), `:234-248` (writeHealth)
- Modify: `cmd/gemini-hands/main.go:831,876-879,961-991` (runtime.New 与 Options)
- Test: `internal/server/server_test.go`

**Interfaces:**
- Consumes: `rt.Roots()`（Task 2）
- Produces: HTTP `/healthz` 与 server info 增 `workspaces` 数组；`runtime.New(..., cfg.Workspaces...)`。

- [ ] **Step 1: 写失败测试** — 追加到 `internal/server/server_test.go`（先参照现有 healthz 测试写法，文件 :48-68）：

```go
func TestHealthzIncludesWorkspaces(t *testing.T) {
	root := t.TempDir()
	extra := t.TempDir()
	rt := runtime.New(1000, root, extra)
	h := Handler(rt, "127.0.0.1", 7676)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	ws, ok := body["workspaces"].([]any)
	if !ok || len(ws) != 2 {
		t.Fatalf("workspaces %#v", body["workspaces"])
	}
	if body["workspace"] != root {
		t.Fatalf("workspace %#v", body["workspace"])
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/server -run TestHealthzIncludesWorkspaces -v`
Expected: FAIL（healthz 无 `workspaces` 字段）。

- [ ] **Step 3: 实现**

`server.go` 的 `httpInfo`（:78-85）在 `"workspace":` 之后加：

```go
		`"workspaces":` + jsontext.QuoteArray(rt.Roots()) + `,` +
```

`jsontext.QuoteArray` 若不存在则在 `internal/jsontext/jsontext.go` 增加：

```go
func QuoteArray(items []string) string {
	parts := make([]string, 0, len(items))
	for _, s := range items {
		parts = append(parts, Quote(s))
	}
	return "[" + strings.Join(parts, ",") + "]"
}
```

（需 import `strings`；若文件已有则复用。）

`Options`（:90-98）加 `Workspaces []string`；`Handler`（:101-103）传 `Workspaces: rt.Workspaces`。

`writeHealth`（:234-248）在 `local` 分支的 `workspace` 行后加：

```go
		body += `,"workspaces":` + jsontext.QuoteArray(rt.Roots())
```

`main.go` 三处 `runtime.New` 改为传多目录：
- `:831`：`rt := runtime.New(cfg.HoldMs, cfg.Workspace, cfg.Workspaces...)`
- `:963`（serveStdio）：`rt := runtime.New(cfg.HoldMs, cfg.Workspace, cfg.Workspaces...)`
- `:876-879` 的 `Options{...}` 加 `Workspaces: cfg.Workspaces,`

（若某处结构与上述行号略有出入，以 `runtime.New(cfg.HoldMs, cfg.Workspace)` 的实际文本为准做精确替换。）

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/server ./cmd/gemini-hands -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/server/server.go internal/jsontext/jsontext.go internal/server/server_test.go cmd/gemini-hands/main.go
git commit -m "feat(server): expose multiple workspaces in healthz and info"
```

---

### Task 4: 可重复 `--workspace` 与 `GEMINI_HANDS_WORKSPACES`

**Files:**
- Modify: `cmd/gemini-hands/main.go:142-186` (init), `:355-417` (config set), `:580-640` (stdio flags), `:642-702` (serve flags), `:720-775` (runServe), `:1039-1066` (resolve)
- Test: `cmd/gemini-hands/main_test.go`

**Interfaces:**
- Consumes: `stringSliceFlag`（main.go:570-578）、`config.ExpandWorkspace`
- Produces: `--workspace` 可重复；第一个值作主目录，其余作 `Workspaces`；环境变量 `GEMINI_HANDS_WORKSPACES`（OS path-list 分隔）。

- [ ] **Step 1: 写失败测试** — 追加到 `cmd/gemini-hands/main_test.go`：

```go
func TestResolveRepeatedWorkspace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", dir)
	cfg, err := config.Parse([]byte(`{"connect":"local","workspace":"~","listenPort":7676,"holdMs":45000}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(), []byte(`{"connect":"local","workspace":"~","listenPort":7676,"holdMs":45000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := applyWorkspaceFlags(cfg, []string{"D:\\", "G:\\"})
	if got.Workspace != "D:\\" || len(got.Workspaces) != 1 || got.Workspaces[0] != "G:\\" {
		t.Fatalf("applyWorkspaceFlags %#v / %#v", got.Workspace, got.Workspaces)
	}
}
```

（若 `main_test.go` 的 package 不是 `main`，保持与其现有 package 一致。）

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./cmd/gemini-hands -run TestResolveRepeatedWorkspace -v`
Expected: FAIL（`applyWorkspaceFlags` 未定义）。

- [ ] **Step 3: 实现**

新增 helper（放 `main.go` 的 `resolve` 附近）：

```go
func applyWorkspaceFlags(cfg config.Config, values []string) config.Config {
	if len(values) == 0 {
		return cfg
	}
	expanded := make([]string, 0, len(values))
	for _, v := range values {
		e, err := config.ExpandWorkspace(v)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return cfg
		}
		expanded = append(expanded, e)
	}
	cfg.Workspace = expanded[0]
	cfg.Workspaces = expanded[1:]
	return cfg
}
```

stdio/serve 的 `workspace *string` 改为 `workspaces stringSliceFlag`（复用 `stringSliceFlag` 的 `fs.Var`）：
- `stdioFlags.workspace` → `workspaces stringSliceFlag`，`newStdioFlagSet` 中改为 `fs.Var(&fl.workspaces, "workspace", "... (repeatable; first is main)")`。
- `serveFlags.workspace` → `workspaces stringSliceFlag`，`newServeFlagSet` 中同样改 `fs.Var`。
- `runStdio`（:712）：`cfg, code := resolve(nil, *fl.hold, 0)` 改 `resolve(fl.workspaces, *fl.hold, 0)`。
- `runServe`（:731）：`resolve(*fl.workspace, *fl.hold, 0)` → `resolve(fl.workspaces, *fl.hold, 0)`；`:752-759` 的 `if *fl.workspace != "" {...}` 改为 `cfg = applyWorkspaceFlags(cfg, fl.workspaces)`。
- `resolve`（:1039）签名改 `func resolve(workspaces []string, hold, port int)`，`:1048-1055` 的 `if workspace != "" {...}` 改为 `cfg = applyWorkspaceFlags(cfg, workspaces)`。
- 环境变量：在 `resolve` 中，`applyWorkspaceFlags` 前，若 `os.Getenv("GEMINI_HANDS_WORKSPACES")` 非空，用 `filepath.SplitList` 合并到 `workspaces`（CLI 显式值优先，放前面）。

`init` 与 `config set` 的 `--workspace` 保持单值（主目录），另加 `--workspaces` 逗号分隔字符串写入 `updates["workspaces"]`（复用 `coerce` 的逗号拆分）。`runInitWithOutput` 中 `setup.FromForm` 调用后加 `cfg.Workspaces` 赋值（由 `--workspaces` 经 `config.Parse` 得到，见下）。`runConfigSet` 中加 `--workspaces`：`updates["workspaces"] = strings.Split(v, ",")`（逐项 TrimSpace）。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./cmd/gemini-hands -v`
Expected: PASS（原有 `--workspace` 单值断言仍通过，因 `stringSliceFlag` 接受单值）。

- [ ] **Step 5: 提交**

```bash
git add cmd/gemini-hands/main.go cmd/gemini-hands/main_test.go
git commit -m "feat(cli): repeatable --workspace and GEMINI_HANDS_WORKSPACES"
```

---

### Task 5: TUI 与 setup 表单增加"额外目录"

**Files:**
- Modify: `internal/setup/setup.go:70-80` (DefaultWorkspaceText), `:93-122` (FromForm), `:124-166` (Preview/ClientLines)
- Modify: `internal/tui/tui.go:31-54` (Model), `:64-69` (NewModel), `:477-513` (openForm), `:529-566` (save), `:679-727` (form view)
- Modify: `internal/i18n/tables.go`（中英各加 2 key）
- Test: `internal/setup/setup_test.go`, `internal/tui/tui_test.go`

**Interfaces:**
- Consumes: `config.Config.Workspaces`
- Produces: `setup.FromFormMulti(connect, portText, publicURL, workspace, workspacesText, language string, hold int) (config.Config, error)`；TUI 第 4 个输入框（index 2）。

- [ ] **Step 1: 写失败测试** — 追加到 `internal/setup/setup_test.go`：

```go
func TestFromFormMultiWorkspaces(t *testing.T) {
	cfg, err := FromFormMulti("local", "7676", "", "D:\\", "G:\\,H:\\", "en", 45000)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Workspaces) != 2 || cfg.Workspaces[0] != "G:\\" || cfg.Workspaces[1] != "H:\\" {
		t.Fatalf("workspaces %#v", cfg.Workspaces)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/setup -run TestFromFormMultiWorkspaces -v`
Expected: FAIL（`FromFormMulti` 未定义）。

- [ ] **Step 3: 实现**

`setup.go` 新增：

```go
func FromFormMulti(connect, portText, publicURL, workspace, workspacesText, language string, hold int) (config.Config, error) {
	cfg, err := FromForm(connect, portText, publicURL, workspace, language, hold)
	if err != nil {
		return config.Config{}, err
	}
	var extra []string
	for _, part := range strings.Split(workspacesText, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			extra = append(extra, trimmed)
		}
	}
	raw := cfg.ToJSON()
	if len(extra) > 0 {
		raw["workspaces"] = extra
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return config.Config{}, err
	}
	return config.Parse(encoded)
}
```

（`setup.go` 已 import `encoding/json`、`strings`。）

`Preview`/`ClientLines` 增加额外目录展示：在 `Preview` 签名加 `workspaces []string` 参数并在 `lines` 中追加（有值时）：

```go
	if len(workspaces) > 0 {
		lines = append(lines, i18n.TLang(language, "preview.workspaces", map[string]any{"work": strings.Join(workspaces, ", ")}))
	}
```

`ClientLines` 调用改为 `Preview(..., cfg.Workspaces)`；`FromForm` 保留原签名供现有测试/调用。

TUI：`Model.inputs` 由 `[3]textinput.Model` 改为 `[4]`；`NewModel` 的 inputs 字面量加第 4 个 `newConfiguredInput(r, 512)`；`openForm` 用 `setup.DefaultWorkspacesText(m.existing)` 填 `inputs[2]`，原 `urlVal` 移到 `inputs[3]`；focus 索引与 `syncFocus`/`syncPlaceholders`/view 的字段命中区顺延（port=0, workspace=1, workspaces=2, url=3）；`save` 改调 `FromFormMulti(..., m.inputs[1].Value(), m.inputs[2].Value(), m.inputs[3].Value(), ...)`。

新增 `setup.DefaultWorkspacesText(cfg)`：

```go
func DefaultWorkspacesText(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.Join(cfg.Workspaces, ",")
}
```

i18n 中英表各加：`"form.workspaces": "额外工作目录（逗号分隔）" / "Extra workspaces (comma-separated)"`、`"form.workspaces_placeholder": "D:\\,G:\\"`、`"preview.workspaces": "额外目录: {work}" / "Extra workspaces: {work}"`。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/setup ./internal/tui -v`
Expected: PASS。若 TUI 测试因字段索引失败，按新索引（workspace=1, workspaces=2, url=3）更新 `tui_test.go` 的 `m.focus`/`m.inputs[i]` 断言。

- [ ] **Step 5: 提交**

```bash
git add internal/setup/setup.go internal/tui/tui.go internal/i18n/tables.go internal/setup/setup_test.go internal/tui/tui_test.go
git commit -m "feat(tui): add extra workspaces field to setup form"
```

---

### Task 6: 沙箱为每个根目录生成放行规则

**Files:**
- Modify: `internal/runtime/sandbox_seatbelt.go:8-21` (options), `:28-45` (profile)
- Modify: `internal/runtime/sandbox_bwrap.go:80-106` (buildBwrapArgs)
- Modify: `internal/runtime/sandbox_darwin.go:61-75`, `internal/runtime/sandbox_linux.go:57-85`, `internal/runtime/sandbox_other.go:11`
- Modify: `internal/runtime/command.go:98` (call site)
- Test: `internal/runtime/sandbox_seatbelt_test.go`, `internal/runtime/sandbox_bwrap_test.go`

**Interfaces:**
- Consumes: `rt.Roots()`
- Produces: `wrapSandboxCommand(cmd, workspace, workspaces []string, sandboxHome string, extraRO, auditDenied []string, hideSecrets bool)`。

- [ ] **Step 1: 写失败测试** — 追加到 `internal/runtime/sandbox_seatbelt_test.go`：

```go
func TestSeatbeltProfileAllowsExtraWorkspace(t *testing.T) {
	profile := seatbeltProfile(seatbeltOptions{
		Workspace:  "/work/main",
		Workspaces: []string{"/work/extra"},
	})
	if !strings.Contains(profile, `(subpath "/work/extra")`) {
		t.Fatalf("extra workspace must be writable:\n%s", profile)
	}
}
```

追加到 `internal/runtime/sandbox_bwrap_test.go`：

```go
func TestBuildBwrapArgsBindsExtraWorkspace(t *testing.T) {
	pinWSL(t, false)
	args := buildBwrapArgs("/work/main", []string{"/work/extra"}, "", "", nil, "/bin/sh", []string{"-c", "true"})
	joined := strings.Join(args, "\x00")
	if !strings.Contains(joined, "--bind\x00/work/extra\x00/work/extra") {
		t.Fatalf("extra workspace must be bound writable: %q", args)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/runtime -run 'TestSeatbeltProfileAllowsExtraWorkspace|TestBuildBwrapArgsBindsExtraWorkspace' -v`
Expected: FAIL（签名/字段不匹配）。

- [ ] **Step 3: 实现**

`seatbeltOptions` 加 `Workspaces []string`；`seatbeltProfile` 中在写主 ws 的 `(subpath ...)` 后遍历 `opts.Workspaces` 写同样的 `(subpath ...)` 并加入 `seenAllow`。注意 `HideHome` 逻辑中对每个 root 都用 `homeCoveredByWSLMnt`/`coveredByHiddenHome` 等价判断，避免额外目录被遮蔽——复用现有 `seenAllow` 机制。

`buildBwrapArgs` 签名改为 `buildBwrapArgs(workspace string, workspaces []string, sandboxHome, hideHome string, masks []bwrapMask, cmdPath string, cmdArgs []string)`；在 `--bind ws ws` 之后循环 `workspaces` 追加 `--bind root root`；`--chdir` 仍用主 `ws`。

`wrapSandboxCommand` 三个平台实现加 `workspaces []string` 参数（放在 `workspace` 之后），内部传给 `seatbeltProfile`/`buildBwrapArgs`；`sandbox_other.go` 的签名同步加参数但忽略。`personalDenyPaths(home, workspace)` 改为对每个 root 调用后合并结果（避免额外目录被个人目录规则遮蔽）。

`command.go:98` 调用改为：

```go
		wrapped, sErr := wrapSandboxCommand(cmd, workspace, rt.Workspaces, sandboxHome, rt.SandboxReadOnly(), rt.auditDeniedPaths(), hideSecrets)
```

现有沙箱测试中 `buildBwrapArgs(ws, ...)` 的调用统一在第二个参数插入 `nil`，`seatbeltOptions` 字面量不变（新字段可选，测试仍通过）。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/runtime -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/runtime/sandbox_*.go internal/runtime/command.go
git commit -m "feat(sandbox): allow all workspace roots in OS sandbox"
```

---

### Task 7: 裸启动直接进服务

**Files:**
- Modify: `cmd/gemini-hands/main.go:39-45` (main no-arg branch)
- Test: `cmd/gemini-hands/main_test.go`

**Interfaces:**
- Consumes: `runServe([]string) int`
- Produces: 无参数启动行为变更；`func launchBare() int`（委托给可注入的 `serveRunner`）。

- [ ] **Step 1: 写失败测试** — 追加到 `cmd/gemini-hands/main_test.go`：

```go
func TestLaunchBareDelegatesToServe(t *testing.T) {
	orig := serveRunner
	defer func() { serveRunner = orig }()
	called := false
	serveRunner = func(args []string) int {
		called = true
		if len(args) != 0 {
			t.Fatalf("bare launch should pass no args, got %#v", args)
		}
		return 7
	}
	if code := launchBare(); code != 7 || !called {
		t.Fatalf("launchBare code=%d called=%v, want 7/true", code, called)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./cmd/gemini-hands -run TestLaunchBareDelegatesToServe -v`
Expected: FAIL（`serveRunner` / `launchBare` 未定义）。

- [ ] **Step 3: 实现**

`main.go` 加可注入 seam 与辅助函数：

```go
var serveRunner = runServe

func launchBare() int { return serveRunner(nil) }
```

`main()` 无参数分支（:39-45）改为：

```go
	if len(os.Args) < 2 {
		os.Exit(launchBare())
	}
```

这样：有配置 → `runServe` 直接 `serveConfig`；无配置且 TTY → `runServe` 内部 `runTUI(false, true, ...)`；无配置且非 TTY → `runServe` 打印 `err.no_config` 退出 1（设计文档已确认的行为变更）。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./cmd/gemini-hands -v`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add cmd/gemini-hands/main.go cmd/gemini-hands/main_test.go
git commit -m "feat(cli): bare launch starts server when config exists"
```

---

### Task 8: 文档、全量测试与本机部署

**Files:**
- Modify: `README.md`, `README.zh.md`（工具/命令/配置表补 `workspaces`、可重复 `--workspace`、裸启动说明）
- Modify: 本机 `C:\Users\Administrator\.gemini-hands\config.json`（加 `workspaces`）
- Replace: 本机 `C:\Users\Administrator\.dotnet\tools\gemini-hands.exe`

- [ ] **Step 1: 更新 README**

在 `README.md` / `README.zh.md` 的配置字段表（约 :335-343）加一行 `workspaces`；在命令/`config set` 说明加 `workspaces=a,b`；在"五分钟上手"说明裸启动有配置时直接启动；在环境变量表加 `GEMINI_HANDS_WORKSPACES`。

- [ ] **Step 2: 全量测试**

Run: `go test ./...`
Expected: 全部 PASS，0 失败。

- [ ] **Step 3: 编译 Windows exe**

Run（PowerShell，`d:/gemini-hands`）：

```powershell
$env:GOOS="windows"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"; go build -o bin/gemini-hands.exe ./cmd/gemini-hands
```

Expected: 生成 `bin/gemini-hands.exe`，无编译错误。

- [ ] **Step 4: 合并本机 config.json**

用 PowerShell 读取旧 config 并合并（保留全部原字段，只加 `workspaces`）：

```powershell
$p = "$env:USERPROFILE\.gemini-hands\config.json"
$j = Get-Content -LiteralPath $p -Raw | ConvertFrom-Json
$j | Add-Member -NotePropertyName workspaces -NotePropertyValue @('g:\') -Force
($j | ConvertTo-Json -Depth 10) | Set-Content -LiteralPath $p -Encoding utf8
Get-Content -LiteralPath $p -Raw
```

Expected: 输出含 `"connect": "tailscale"`、`"workspace": "d:\\"`、`"workspaces": ["g:\\"]`。

- [ ] **Step 5: 备份并替换 exe**

```powershell
$tools = "$env:USERPROFILE\.dotnet\tools"
$ghs = "$env:USERPROFILE\.gemini-hands"
if (Test-Path "$ghs\http.json") { & "$tools\gemini-hands.exe" stop 2>$null }
Copy-Item -LiteralPath "$tools\gemini-hands.exe" -Destination "$tools\gemini-hands.exe.bak" -Force
Copy-Item -LiteralPath "d:\gemini-hands\bin\gemini-hands.exe" -Destination "$tools\gemini-hands.exe" -Force
& "$tools\gemini-hands.exe" version
```

Expected: 打印版本号；新 exe 就位，旧 exe 备份为 `.bak`。

- [ ] **Step 6: 验证新行为**

```powershell
& "$tools\gemini-hands.exe" doctor
& "$tools\gemini-hands.exe" config show
```

Expected: config show 含 `workspaces: g:\`；doctor 显示 tailscale 地址正常。再裸启动（双击 exe 或 `& "$tools\gemini-hands.exe"`）确认直接进入服务、不再弹 TUI。

- [ ] **Step 7: 提交文档**

```bash
git add README.md README.zh.md
git commit -m "docs: document multi-workspace and bare-launch behavior"
```

---

## Self-Review

- **Spec coverage:** A1（Task 7）、B1 配置模型（Task 1）、白名单（Task 2）、注入/healthz（Task 3）、CLI（Task 4）、TUI（Task 5）、沙箱（Task 6）、部署与 config 合并（Task 8）均覆盖。非目标（开机自启、autoStart、跨目录技能索引、出厂默认盘符、每目录独立权限）未实现。
- **Placeholder scan:** 无 TBD/TODO；每个代码步骤给出具体代码。
- **Type consistency:** `Config.Workspaces []string`、`New(holdMs, workspace string, workspaces ...string)`、`Roots() []string`、`FromFormMulti`、`wrapSandboxCommand(..., workspaces []string, ...)` 在各任务中名称一致。`buildBwrapArgs` 签名在 Task 6 变更，测试调用同步加 `nil` 第二参。
