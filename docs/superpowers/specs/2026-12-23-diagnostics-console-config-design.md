# 调试诊断与交互重构 — 设计文档

日期：2026-12-23
状态：设计已确认，待写实施计划

## 1. 背景与目标

在保持 Go、保持 Tailscale 的前提下，对 `gemini-hands` 做一次**调试与交互**的架构级重构。动机来自 2026-12-22 夜间的 OAuth 排障：真正的故障只有一处（CORS 缺一行 `Access-Control-Expose-Headers`），却耗费数小时——因为服务端零日志、doctor 只做静态检查、Google 端报错语焉不详。

### 1.1 已确认的决策

- 不换语言（Python 重写不划算：痛点是可观测性而非实现语言）；不自建隧道（Tailscale Funnel 保持；将来若需要，项目已内置 Cloudflare Named Tunnel 支持可零代码切换）。
- 网络诊断 = CLI（`doctor --net`）+ 网页状态页（`/web/status`）双形态，探测逻辑共用 `internal/diag` 包。
- 交互四项痛点全做：错误提示带下一步建议、`logs` 命令、启动横幅增强、审批页优化。
- 可视化配置 = 网页控制台为主 + TUI 补齐多目录字段（补齐此前跳过的 Task 5）。
- "Google 是否通"的判定口径：本机无法主动测"Google→机器"入站链路，用两条等价证据——①分路径探测"本机→公网地址"（直连/系统代理/环境代理三条路分开）；②requests.log 里最近一次 `auth=bearer` 调用的时间。

### 1.2 实证依据（2026-12-22 夜间）

- CMD 与浏览器网络路径分裂：CMD curl 读了代理环境变量走 VPN，浏览器走 Windows 系统代理（当时未走 VPN），导致"以为网通，反复折腾"。
- Gemini 每约 7 秒做一次 `HEAD /mcp`（无 token）健康检查 → 401 → 元数据发现 → 继续用内存 token 调用。这是正常心跳，不是断线。
- 授权成功后 37 分钟 `POST /mcp -> 200 auth=bearer` 零断连；access token TTL 1 小时，refresh 30 天。

## 2. 现状分析

- `internal/doctor/doctor.go`：`checks()` 只做静态检查（tailscale/cloudflared 是否安装、Funnel 是否配置），**无任何真实网络探测**。
- `internal/web/web.go`：`Gate`（主人密码 + 会话 cookie + 失败限速）挂在 `/web`、`/web/approve`、`/web/deny`、`/web/kill`；无状态页、无配置页。
- `internal/server/requestlog.go`：每请求一行文本写 `~/.gemini-hands/requests.log` 并打印 stdout；无轮转、无内存缓冲、无查看命令。
- `internal/server/server.go`：`HandlerWith` 组装 mux；healthz 已输出 workspaces；remote 模式已有 CORS/OPTIONS/Expose-Headers 与 `/{$}` 根路径 200。
- 多目录：`Config.Workspaces` 已落地（runtime/guard/沙箱/healthz 均遍历多根），但 **TUI 表单无额外目录输入框**（此前 Task 5 跳过），网页无任何配置入口。

## 3. 详细设计

### 3.1 新增 `internal/diag` 诊断包

三个独立函数 + 一个结论生成器，全部纯函数化便于单测：

- `ProbePaths(publicURL string) []PathResult`：对 `GET {publicURL}/.well-known/oauth-authorization-server` 用三条 Transport 各测一次：
  1. `direct`——`Proxy: nil` 强制直连；
  2. `system`——Windows 读注册表 `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings` 的 `ProxyEnable`/`ProxyServer`/`AutoConfigURL`（Chrome/Edge 默认跟随），构造对应 `http.Transport.Proxy`；PAC（AutoConfigURL）无法本地执行，标注"脚本代理，结果按直连参考"；
  3. `env`——`http.ProxyFromEnvironment`（`HTTPS_PROXY`/`HTTP_PROXY`/`ALL_PROXY`）。
  每条记录：OK/FAIL、HTTP 状态码、耗时、错误文本。超时统一 8 秒。
- `BrowserProxy()`：返回"浏览器大概率走哪条路"的结论（Windows=注册表结果；其他平台=env 变量）。注册表读取抽成 `proxyReader` 接口，测试可 mock。
- `InboundActivity() (last time.Time, count24h int, err error)`：读 `requests.log`（含 `.1` 轮转文件），统计最近一次 `auth=bearer` 请求的时间与 24h 内次数。
- `Summarize(results) []string`：把结果翻译成人话 + 下一步动作。例如：直连 FAIL 而系统代理 OK →「CMD/直连不通、浏览器代理通：把 `*.ts.net` 加入代理直连规则，或在浏览器代理设置中放行该域名」；三条路全 FAIL 而 Funnel 状态正常 →「本机→公网地址不通：检查 VPN/Tailscale」；`auth=bearer` 超过 2 小时无记录 →「Google 已 2 小时未成功调用，去 Gemini 里重连并观察状态页」。

### 3.2 CLI 增强

- `gemini-hands doctor --net`：调 `diag` 输出报告（三条路径结果 + 浏览器代理结论 + 入站活动 + 建议）。退出码：全部关键检查通过=0，否则 1。现有静态 `doctor` 输出保留在其上方。
- `gemini-hands logs [--tail N] [--errors] [--follow]`：默认 tail 30 行；`--errors` 过滤 `-> 4xx/5xx`；`--follow` 每 500ms 轮询文件增量（Windows 无 tail -f，自实现：记录 offset，Seek 追读）。
- **启动横幅增强**（`serveConfig` 打印区）：MCP 地址、`/web/status` 状态页地址、主人密码来源提示（`gemini-hands password`）、工作目录列表（主+额外）、常用命令四行（`logs` / `doctor --net` / `config` / `stop`）。

### 3.3 日志基础设施

- 轮转：`requestlog.go` 写入前检查文件大小，超 5MB 时 rename 为 `requests.log.1`（覆盖旧 `.1`），与 audit.jsonl 同款单代策略。
- 内存环形缓冲：server 持有 `recent []Entry`（容量 200，mutex 保护），每请求 append；`Entry{Time, Method, Path, Status, DurMs, Auth}`。供状态页实时渲染，不依赖文件。

### 3.4 网页状态页 `/web/status`

- 复用 `Gate` 登录态（未登录跳 `/web/login`）。
- 内容区块：服务信息（版本/连接模式/MCP 地址/工作目录/OAuth：client 数、最近 token 签发时间）；Google 最近活动（最近一次 bearer 调用时间）；最近 20 条请求表（内存缓冲）；「运行诊断」按钮。
- 「运行诊断」：`POST /web/status/run-diag`，同步执行 `diag`（约 2-8 秒），结果缓存 60 秒（内存），页面展示三条路径表格与建议文本。
- 安全：不输出主人密码、token、`client_secret`；页面沿用 `setWebSecurityHeaders`；CSP 允许内联样式同现有页面。

### 3.5 网页配置控制台 `/web/config`

- 复用 `Gate` 登录。表单字段：连接模式（下拉 local/tailscale/cloudflare/public）、监听端口、publicBaseUrl、语言（zh/en）、holdMs、主目录 workspace、额外目录 workspaces（文本域，逗号分隔，与 CLI `config set` 同语义）。
- 保存：`POST /web/config/save` → 服务端用 `config.Parse` 校验（含 `ExpandWorkspace`）→ 写回 `config.json` → 页面显示"已保存，重启服务后生效"。
- 生效模型：**保存即写盘，不热更新运行实例**（避免运行中 runtime/沙箱/白名单的半更新状态）。页面显示"当前运行配置"与"已保存配置"的差异提示；提供「停止服务」按钮（`POST /web/stop` → server 优雅退出、清理 `http.json` 实例登记），用户再启动（双击 exe/启动项）。自动重启列为后续可选。
- 敏感项：cf-token 不入网页表单（CLI `config set cf-token=` 已覆盖），防误触。
- 错误处理：校验失败逐字段就地红字提示，不写盘。

### 3.6 TUI 补齐多目录字段（原跳过的 Task 5）

- `Model.inputs` `[3]` → `[4]`：新增"额外工作目录"输入框（逗号分隔），focus/命中区索引顺延（port=0, workspace=1, workspaces=2, url=3）。
- `setup.FromFormMulti(connect, port, url, workspace, workspacesText, lang, hold)`：新函数，内部复用 `FromForm` + `ToJSON`→`Parse`；`setup.DefaultWorkspacesText(cfg)` 回填。
- i18n 中英表加 `form.workspaces` / `form.workspaces_placeholder` / `preview.workspaces`。
- 现有 `FromForm` 签名不变（老调用/测试兼容）。

### 3.7 提示与审批页优化

- 约定：隧道/网络相关错误统一附「下一步：`gemini-hands doctor --net`」；`serve` 启动时 Funnel/cloudflared 失败处加同样提示。
- `/web` 审批页：待审批命令的 `Confirm` 上下文完整展示，破坏性类别（REBOOT/SHUTDOWN 类）红字高亮；批准/拒绝后停留并显示结果，不再跳空页。

## 4. 测试计划

- `diag`：`httptest` 起本地服务器模拟通/不通/慢响应；三条 Transport 各断言；`proxyReader` mock 断言 `BrowserProxy` 结论；`Summarize` 各分支文案断言。
- requestlog：轮转触发（写超 5MB 假文件）→ `.1` 生成；环形缓冲容量 200 截断。
- `/web/status`、`/web/config`：未登录 302/跳登录；登录后 200 含关键区块；`config/save` 合法/非法路径各自断言（非法不写盘）；`/web/stop` 清理 http.json。
- `logs` 命令：`--errors` 过滤、`--tail`、文件不存在时友好提示。
- TUI：新输入框 focus 顺延、保存多目录断言（原 Task 5 测试）。
- 全量 `go test ./...`：不新增失败（Windows 既有基线除外）。
- 收尾：重编译 exe 部署 `.dotnet\tools`，实测 `doctor --net`、状态页、配置页保存/重启链路。

## 5. 影响文件清单

- 新增：`internal/diag/diag.go`、`diag_windows.go`、`diag_other.go`、`diag_test.go`
- 修改：`internal/server/server.go`、`requestlog.go`、`internal/web/web.go`（+status/config 处理器，必要时拆 `status.go`/`configpage.go`）、`internal/doctor/doctor.go`、`cmd/gemini-hands/main.go`（doctor --net、logs、横幅）、`internal/setup/setup.go`、`internal/tui/tui.go`、`internal/i18n/tables.go`
- 测试：`diag_test.go`、`web_test.go`、`server_test.go`、`tui_test.go`、`setup_test.go`、`cmd/gemini-hands/main_test.go`
- 部署：`bin/gemini-hands.exe` → `~/.dotnet/tools/gemini-hands.exe`

## 6. 非目标

- 不换语言、不自建隧道、不做后台常驻探测。
- 不热更新运行配置（保存后需重启生效）。
- 网页不编辑 cf-token；不做多用户/权限体系（仍单一主人密码）。
- 不改变现有 OAuth/PKCE/沙箱行为。
