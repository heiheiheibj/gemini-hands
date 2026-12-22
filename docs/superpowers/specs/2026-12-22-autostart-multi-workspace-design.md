# 裸启动自动进服务 + 多工作目录支持 — 设计文档

日期：2026-12-22
状态：设计已确认，待写实施计划

## 1. 背景与目标

`gemini-hands` 是给网页版 Gemini / 本机 Gemini 用的单文件 Go MCP 服务端。用户提出两个改动：

1. **裸启动自动进服务**：双击 exe 或运行 `gemini-hands`（无参数）时，只要已有 `config.json` 就直接启动服务，不再弹出 TUI 菜单让用户手点 "Start server"。
2. **多工作目录支持**：目前一个进程只绑定一个 `workspace` 目录，用户想同时授权多个目录（例如 `D:\` 和 `G:\`），这些目录在权限上**平级、都可读写**。

### 1.1 已确认的决策

- 功能 A 采用 **A1**：裸启动复用 `runServe` 逻辑，有配置直接 `serveConfig`；无配置回落 TUI。
- 功能 B 采用 **B1**：`workspace` 保留为主目录（兼容旧配置、作 cwd 与技能索引基准），新增 `workspaces []` 存额外目录；有效根目录 = `[workspace] + workspaces`，权限平级。
- 多目录配置入口：三种都做——`config.json` 的 `workspaces` 数组、`config set workspaces=...`（逗号分隔）+ 可重复 `--workspace`、TUI 表单加"额外目录"输入框。
- 当前机器配置成 `workspace=D:\`、`workspaces=[G:\]`；**代码出厂默认仍是 `~`，不写死盘符**。
- 技能索引仍只扫主目录，跨目录技能不索引（保持现有取舍，有需要再改）。

## 2. 现状分析（代码证据）

### 2.1 启动流程

- `cmd/gemini-hands/main.go:33-75` `main()`：无参数且 TTY → `runTUI(false, false, ...)`，`startIfSaved=false`。
- `main.go:118-140` `runTUI(edit, startIfSaved, auditPath)`：跑 TUI，`result.Start || startIfSaved` 才 `serveConfig`。
- `main.go:720-775` `runServe(args)`：`--setup` → TUI；无配置且 TTY → `runTUI(false, true, ...)`；有配置 → 直接 `serveConfig`。
- `main.go:777-915` `serveConfig(...)`：实例检查、隧道、`runtime.New`、`server.HandlerWith`、`server.Listen`。
- TUI 按钮：`internal/tui/tui.go:635-637` home "Start server" / `:660-663` form "Save and start" → `Result.Start=true` → 唯一消费点 `main.go:136-137`。
- 结论：无参数裸启动强制进 TUI，`serve` 已有配置时已能跳过。缺少"裸启动直接进服务"的分支。

### 2.2 单目录落点

- 定义/解析/序列化：`internal/config/config.go:33-41` `Config.Workspace string`；`:105-201` `Parse`；`:207-224` `ExpandWorkspace`；`internal/config/ops.go:26-44` `ToJSON`。
- 白名单判定核心：`internal/runtime/runtime.go:206-209` `Runtime.Root()` 返回 `Canonical(rt.Workspace)`；`:336-353` `Allowed` / `EnsureAllowed` 只判一条 root。
- Runtime 构造：`runtime.go:17-20` `Runtime{HoldMs, Workspace}`；`:63-86` `New(holdMs, workspace)`。
- 命令：`internal/runtime/command.go:65-105` 用 `rt.Workspace` 作 cwd / PWD / 沙箱目录 / 守卫基准。
- 守卫：`internal/guard/check.go:84-106` `Refuse/DestructiveReason(command, confirm, workspace)`，`workspace` 单串贯穿；`internal/guard/path.go:205-244` `$PWD` 展开、`:383-478` `../` 相对解析。
- 沙箱：`internal/runtime/sandbox_seatbelt.go` 一条 `subpath`；`sandbox_bwrap.go` 一个 `--bind`/`--chdir`；`sandbox_home.go` 路径展开与个人目录遮蔽。
- 工具：`internal/tools/tools.go:338-481` 所有文件/搜索工具经 `allowed(rt, raw)` → `rt.EnsureAllowed`；`:74-84`、`:306-321` 技能索引用 `rt.Root()`。
- 下游：`internal/skills/skills.go:235-282` `Load/Render(root)` 输出 `Workspace root:`、扫 `<root>/.agents/skills`。
- 服务注入：`internal/server/server.go:69-103` `httpInfo`/`Options` 带 `Workspace`；`:234-245` healthz 输出 `workspace`；`main.go:831,876-879,961-991` 构造。
- 配置入口：`config/ops.go:154-188` `setKeys`/`ParseSetPairs`；`main.go` 的 `--workspace`（init/config set/stdio/serve）为单值；`main.go:570-578` 已有可重复参数范式 `stringSliceFlag`（用于 `--sandbox-ro`）。
- 当前机器 `~/.gemini-hands/config.json`：`connect=tailscale`、`workspace=d:\`、`language=zh`（未含 `workspaces`）。

## 3. 详细设计

### 3.1 功能 A：裸启动直接进服务

**改动点**：`cmd/gemini-hands/main.go` 的 `main()` 无参数分支。

- 无参数分支（TTY 与非 TTY 统一）不再无条件 `runTUI(false, false, ...)`，改为调用 `runServe(nil)`，由 `runServe` 现有逻辑分流：
  - `config.Load()` 成功且有配置 → 走 `serveConfig(cfg, ...)` 直接启动（含启动横幅、主人密码打印），无论是否 TTY。
  - `ErrNotFound` 且 TTY → `runTUI(false, true, auditPath)`（首次配置，保存后自动启动，保持现有行为）。
  - `ErrNotFound` 且非 TTY → 打印 `err.no_config` 并退出码 1（从原 usage 行为变更，属预期）。
  - 其他加载错误 → 打印错误退出。
- `serve`、`setup`、`serve --setup` 行为不变。
- 新增 `main_test.go` 用例：无参数 + 有效配置 → 直接启动（不等待 TUI 输入）。

**不做**：不改 `runTUI` 内部状态机，不新增 `autoStart` 配置字段，不改 `startIfSaved` 语义。

### 3.2 功能 B：配置模型与兼容

**数据结构**（`internal/config/config.go`）：

```go
type Config struct {
    // ... 现有字段不变 ...
    Workspace  string
    Workspaces []string // 额外工作目录，权限与 Workspace 平级
}
```

**`Parse`**（`config.go:105-201`）：
- `raw` 增 `Workspaces *[]string json:"workspaces"`。
- 主目录解析保持：`Workspace`（缺省 `~`）→ `ExpandWorkspace`。
- 额外目录：逐个 `ExpandWorkspace`（复用 `~`、环境变量、引号、"Copy as path" 处理、绝对路径校验、相对路径拒绝）。
- 去重：与 `Workspace` 相同的项丢弃；`workspaces` 内部重复项丢弃（按 `SamePath` 语义，Windows 忽略大小写）。
- 空/缺省 → `Workspaces` 为空切片（等价旧行为）。
- 不做存在性校验（目录可后建，`ExpandWorkspace` 本就不查存在）。

**`ToJSON`**（`ops.go:26-44`）：写入 `workspaces`（非 nil 时写数组；空时省略字段，保持旧配置外观）。

**`ApplyUpdates` / `setKeys`**（`ops.go:124-188`）：
- `setKeys` 增加 `"workspaces"`、`"workspace-extra"` 别名。
- `coerce` 对 `workspaces` 用逗号分隔拆成 `[]string`，逐项交给 `Parse` 的 `ExpandWorkspace` 校验。

**`--workspace` 可重复**：
- 复用 `main.go:570-578` 的 `stringSliceFlag`，把 `init`/`config set`/`stdio`/`serve` 的 `--workspace` 从 `fs.String` 改为 `fs.Var`。
- 语义：第一个值作主目录（覆盖 `Workspace`），其余作额外目录（覆盖 `Workspaces`）。单值与旧行为一致。
- 环境变量：新增 `GEMINI_HANDS_WORKSPACES`（`filepath.SplitList` 合并，与 `GEMINI_HANDS_SANDBOX_RO` 同范式），在 `resolve` / `runServe` 中并入。

**`setup` / `tui`**：
- `setup.FromForm` 增加 `workspaces []string` 参数（或新增 `FromFormMulti` 保持旧签名兼容测试），写入 raw map 的 `workspaces`。
- `setup.DefaultWorkspaceText` 保持；新增 `DefaultExtraWorkspacesText(cfg)` 用逗号拼接 `cfg.Workspaces`。
- `setup.Preview` / `ClientLines` 增加额外目录展示行（新增 i18n key `preview.workspaces`）。
- TUI `Model.inputs` 从 `[3]` 扩到 `[4]`，新输入框放"额外工作目录"，focus 索引顺延（port=0, workspace=1, extra=2, url=3）；按钮区不变。新增 i18n key `form.workspaces` / `form.workspaces_placeholder`（中英两表）。
- TUI 测试同步更新字段索引与新增用例。

### 3.3 功能 B：运行时白名单与沙箱

**Runtime**（`internal/runtime/runtime.go`）：
- `Runtime` 增字段 `WorkspaceDirs []string`（canonical 化后的全部根目录，含主目录）。
- `New(holdMs int, workspace string, workspaces ...string)`：兼容旧两参调用（可变参数）；把 `workspace + workspaces` 逐个 `Canonical` 存入 `WorkspaceDirs`。
- `Root()` 保持返回 `Canonical(rt.Workspace)`（主目录，cwd/技能索引基准不变）。
- 新增 `Roots() []string` 返回 `WorkspaceDirs` 副本。
- `EnsureAllowed`（`:342-353`）：遍历 `WorkspaceDirs`，任一 `SamePath(cleaned, root) || Within(cleaned, root)` 即放行；敏感路径检查不变。错误信息带上"configured workspaces"列表。

**命令与守卫**：
- `command.go` 的 `cmd.Dir`、`PWD`、`wrapSandboxCommand` 仍用主目录 `rt.Workspace`（cwd 基准）。
- `command.go:400-411` 的 `guard.Refuse/DestructiveReason` 仍传主目录（`$PWD` / `../` 基准）。
- 结论：命令执行语义不变，只扩展文件工具的白名单。

**沙箱**（多 root 放行，Windows 无沙箱不受影响但保持跨平台正确）：
- `sandbox_seatbelt.go`：`seatbeltOptions` 增 `Workspaces []string`；为每个 root 生成 `allow file-write* (subpath ws)`；隐藏 home 时对每个 root 重新放行。
- `sandbox_bwrap.go`：`buildBwrapArgs` 为每个 root 生成 `--bind ws ws`；`--chdir` 仍用主目录。
- `sandbox_home.go`：`expandSandboxPaths` / `personalDenyPaths` / `sandboxEnvOverrides` 传入全部 roots，避免把额外目录误判为个人目录遮蔽。
- 传参链：`runtime.go` → `command.go:98` → 各 `sandbox_*.go`。

**服务与工具**：
- `server.go` 的 `httpInfo` / `Options` 增 `Workspaces`；healthz 输出 `workspaces` 数组（保留 `workspace` 字段兼容）。
- `tools.go` 的 `InstructionsFor` / `workspace_context` / `list_skills` 仍以 `rt.Root()` 为技能索引基准；在指令文本里补充"Additional workspaces:"列出额外目录（让模型知道有权限）。
- `skills.go` 不改（索引仍单根）。

### 3.4 错误处理

- 额外目录含相对路径 / 坏环境变量 → `Parse` 返回 `config.Error`，TUI 显示在 `errText`，CLI 打印退出。
- 敏感目录（如 `~/.ssh`、`~/.gemini-hands`）即使写入 `workspaces` 也被 `EnsureAllowed` 全局拒绝（沙箱同样遮蔽）。
- 重复目录去重；符号链接按 `Canonical` 判定。
- 逗号分隔解析：Windows 路径本身不含逗号，逗号作分隔符安全；TUI 输入框同样按逗号拆分。

### 3.5 当前机器配置

实现完成后，把 `~/.gemini-hands/config.json` 改为：

```json
{
  "connect": "tailscale",
  "holdMs": 45000,
  "language": "zh",
  "listenHost": null,
  "listenPort": 7676,
  "publicBaseUrl": "https://ai-worker.tail457d48.ts.net",
  "workspace": "d:\\",
  "workspaces": ["g:\\"]
}
```

保留现有 tailscale 地址等字段，只新增 `workspaces`。

## 4. 测试计划

- `internal/config/config_test.go`：Parse/ToJSON 多目录；旧配置无 `workspaces` 兼容；相对路径/重复/环境变量展开。
- `internal/runtime/runtime_test.go`：`EnsureAllowed` 对主目录与额外目录下的路径放行、越界拒绝、符号链接、敏感路径。
- `internal/server/server_test.go`：healthz 输出 `workspaces`；initialize 指令包含额外目录。
- `internal/tools/tools_test.go`：跨目录读写/搜索成功。
- `internal/tui/tui_test.go`：新增输入框、字段索引顺延、Save and start 写入多目录。
- `cmd/gemini-hands/main_test.go`：无参数 + 有效配置直接启动；可重复 `--workspace` 解析。
- 沙箱测试（`sandbox_*_test.go`）：多 root 规则生成（Seatbelt/bwrap，跨平台守卫）。
- 全量 `go test ./...` 通过。

## 5. 影响文件清单

- `cmd/gemini-hands/main.go`、`main_test.go`
- `internal/config/config.go`、`ops.go`、`config_test.go`
- `internal/setup/setup.go`、`setup_test.go`
- `internal/tui/tui.go`、`tui_test.go`
- `internal/i18n/tables.go`（中英）
- `internal/runtime/runtime.go`、`runtime_test.go`、`command.go`、`sandbox_seatbelt.go`、`sandbox_bwrap.go`、`sandbox_home.go` 及对应测试
- `internal/guard/check.go`、`guard_test.go`（如守卫签名扩展）
- `internal/server/server.go`、`server_test.go`
- `internal/tools/tools.go`、`tools_test.go`
- `README.md` / `README.zh.md`（工具与命令说明补多目录）
- 用户机器 `~/.gemini-hands/config.json`（加 `workspaces: ["g:\\"]`）

## 6. 部署更新（本机）

- 旧版可执行文件：`C:\Users\Administrator\.dotnet\tools\gemini-hands.exe`（当前 `v0.1.15`），旁边有备份包 `gemini-hands.7z`（内含单个 exe，2026-12-13）。
- 新版本编译：`make build` 产出 `bin/gemini-hands.exe`（Windows 交叉编译或本机构建，目标是 Windows x86_64 单文件 exe）。
- 更新步骤：先停掉正在运行的实例（`gemini-hands stop`），把旧 exe 备份为 `gemini-hands.exe.bak`，再用新构建的 exe 覆盖 `C:\Users\Administrator\.dotnet\tools\gemini-hands.exe`。
- 配置合并：本机只有 `C:\Users\Administrator\.gemini-hands\config.json` 一份配置（`.dotnet` 目录无其它 config）。旧内容（tailscale 模式 + `workspace=d:\`）全部保留，仅新增 `workspaces: ["g:\\"]`，合并结果见 3.5 节。若还有其它 `config.json` 也按"保留原字段、只补 `workspaces`"处理。
- 验证：新 exe `version` 命令、`gemini-hands url` / `doctor`、确认 config 被正确解析且多目录生效。

## 7. 非目标

- 不做开机自启（本次只做裸启动跳过 TUI）。
- 不新增 `autoStart` 配置字段。
- 技能索引仍只扫主目录。
- 不改出厂默认目录（仍 `~`）。
- 不做每目录独立权限（多目录完全平级可读写）。
