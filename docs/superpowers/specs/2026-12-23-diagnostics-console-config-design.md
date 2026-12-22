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

- `ProbePaths(publicURL string) []PathResult`：对 `GET {publicURL}/.well-known/oauth-authorization-server` 用三条 Transport **并发探测**（`sync.WaitGroup`，单条超时 8 秒，总耗时封顶 8 秒）：
  1. `direct`——`Proxy: nil` 强制直连；
  2. `system`——Windows 通过 `golang.org/x/sys/windows/registry`（已在 `go.mod` 中，无需调 `reg query`）读取 `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings` 的 `ProxyEnable`/`ProxyServer`/`ProxyOverride`/`AutoConfigURL`（Chrome/Edge 默认跟随），构造对应 `http.Transport.Proxy`：
     - `ProxyServer` 需同时兼容无 scheme 的 `host:port` 与分协议分号格式（`http=...;https=...;socks=...`）；
     - 需解析并匹配 `ProxyOverride` 绕过列表（如 `*.ts.net;<local>`），命中绕过规则时走直连，确保用户按建议加直连规则后探测结果同步转绿；
     - PAC（`AutoConfigURL`）无法本地执行，标注"脚本代理，结果按直连参考"；
  3. `env`——`http.ProxyFromEnvironment`（`HTTPS_PROXY`/`HTTP_PROXY`/`ALL_PROXY`）。
  每条记录：OK/FAIL、HTTP 状态码、耗时、错误文本。
- `BrowserProxy()`：返回"浏览器大概率走哪条路"的结论（Windows=注册表结果；其他平台=env 变量）。注册表读取抽成 `proxyReader` 接口，测试可 mock。
- `InboundActivity() (last time.Time, count24h int, err error)`：读 `requests.log`（含 `.1` 轮转文件），按新日志格式（含日期）统计最近一次 `auth=bearer` 请求的时间与 24h 内次数；对历史无日期旧行做容错跳过，避免升级后首次解析报错。
- `Summarize(results) []string`：把结果翻译成人话 + 下一步动作。例如：直连 FAIL 而系统代理 OK →「CMD/直连不通、浏览器代理通：把 `*.ts.net` 加入代理直连规则，或在浏览器代理设置中放行该域名」；三条路全 FAIL 而 Funnel 状态正常 →「本机→公网地址不通：检查 VPN/Tailscale」；`auth=bearer` 超过 2 小时无记录 →「Google 已 2 小时未成功调用，去 Gemini 里重连并观察状态页」。

### 3.2 CLI 增强

- `gemini-hands doctor --net`：`cmd/gemini-hands/main.go` 中 `doctor`/`status` 改为 `flag.NewFlagSet` 解析 `--net`，调 `diag` 输出报告（三条路径结果 + 浏览器代理结论 + 入站活动 + 建议）。退出码：全部关键检查通过=0，否则 1。现有静态 `doctor` 输出保留在其上方。同步更新 `runHelp` 与 `i18n` 的 `cli.help` 文案（补齐 `logs` 与 `doctor --net`）。
- `gemini-hands logs [--tail N] [--errors] [--follow]`：默认 tail 30 行；`--errors` 过滤 `-> 4xx/5xx`；`--follow` 每 500ms 轮询文件增量（Windows 无 tail -f，自实现：每次轮询采用**短时 Open → Stat → Seek → Read → Close**，不长持文件句柄以免阻塞服务端轮转 `os.Rename`；若检测到 `stat.Size() < offset` 说明发生轮转，自动将 `offset` 归零重读）。
- **启动横幅增强**（`serveConfig` 打印区）：MCP 地址、`/web/status` 状态页地址、主人密码来源提示（`gemini-hands password`）、工作目录列表（主+额外）、常用命令四行（`logs` / `doctor --net` / `config` / `stop`）。

### 3.3 日志基础设施

- 时间格式升级：`requestlog.go` 日志时间戳从 `15:04:05.000` 升级为 `2006-01-02 15:04:05.000`，确保跨午夜及跨日 `.1` 日志能被 `InboundActivity()` 精确计算 24h 统计。
- 轮转与并发保护：`requestlog.go` 用 `sync.Mutex` 保护"检查文件大小 + 轮转 + 追加写入"；超 5MB 时 rename 为 `requests.log.1`（覆盖旧 `.1`），与 audit.jsonl 同款单代策略。
- 内存环形缓冲：server 持有 `recent []Entry`（容量 200，mutex 保护），每请求 append；`Entry{Time, Method, Path, Status, DurMs, Auth}`。供状态页实时渲染，不依赖文件。内存缓冲中间件在**所有模式（含 `local`）**均挂载（不再仅限 `remote`），且跳过 `GET /web/status` 自身记录，避免刷新状态页把最近 20 条业务请求顶掉。

### 3.4 网页状态页 `/web/status`

- 复用 `Gate` 登录态（未登录跳 `/web/login?next=/web/status`，登录后校验 `next` 必须以 `/web` 开头且不含 `//` 再安全回跳）；`/web`、`/web/status`、`/web/config` 顶部统一导航栏，并在磁盘配置与运行中配置不一致时显示"待重启生效"徽标。
- 内容区块：服务信息（版本/连接模式/MCP 地址/工作目录/OAuth：client 数、最近 token 签发时间——在 `oauth.Provider` 新增只读加锁的 `Stats()` 方法并通过回调注入 `web.Gate`，避免包耦合且不暴露任何 secret）；Google 最近活动（最近一次 bearer 调用时间）；最近 20 条请求表（内存缓冲）；「运行诊断」按钮。
- 「运行诊断」：`POST /web/status/run-diag`，同步执行 `diag`（并发后最坏 8 秒），结果缓存 60 秒（内存）并加并发防重入（mutex/合并执行），页面展示三条路径表格与建议文本。
- 安全：不输出主人密码、token、`client_secret`；页面沿用 `setWebSecurityHeaders`；CSP 允许内联样式同现有页面；**所有 `/web/*` POST 写接口统一加 CSRF 防护**（校验 `Sec-Fetch-Site: same-origin` / `Origin` 与 `Host` 一致，或收紧为 `SameSite=Strict` + 每 session 绑定隐藏 CSRF token）。

### 3.5 网页配置控制台 `/web/config`

- 复用 `Gate` 登录（支持 `?next=/web/config` 回跳）与统一的 POST CSRF 防护。表单字段：连接模式（下拉 local/tailscale/cloudflare/public）、监听端口、publicBaseUrl、语言（zh/en）、holdMs、主目录 workspace、额外目录 workspaces（文本域，同时支持**逗号与换行**分隔，拆词后逐项过 `config.ExpandWorkspace`，便于从资源管理器多行粘贴）。
- 保存：`POST /web/config/save` → 先读取现有 `config.json` 保留未在表单暴露的字段（如 `ListenHost`，防止被静默清空）→ 用 `config.Parse` 校验（含 `ExpandWorkspace`）→ 写回 `config.json` → 页面显示"已保存，重启服务后生效"。
- 生效模型：**保存即写盘，不热更新运行实例**（避免运行中 runtime/沙箱/白名单的半更新状态）。页面显示"当前运行配置"与"已保存配置"的差异提示；提供「停止服务」按钮（`POST /web/stop` → 通过注入的 `onStop` 回调在写完 HTTP 响应后延迟 ~100ms 调用 `serveConfig` 的 `cancelServer()`，走既有优雅退出链路关闭 HTTP、杀子进程、关隧道句柄并自动清理 `http.json`，避免浏览器连接重置），用户再启动（双击 exe/启动项）。自动重启列为后续可选。
- 敏感项：cf-token 不入网页表单（CLI `config set cf-token=` 已覆盖），防误触。
- 错误处理：校验失败逐字段就地红字提示，不写盘。

### 3.6 TUI 补齐多目录字段（原跳过的 Task 5）

- `Model.inputs` `[3]` → `[4]`：新增"额外工作目录"输入框（逗号分隔），focus/命中区索引顺延（port=0, workspace=1, workspaces=2, url=3）。
- `setup.FromFormMulti(connect, port, url, workspace, workspacesText, lang, hold)`：新函数，内部复用 `FromForm` + `ToJSON`→`Parse`（保存时透传已有配置的 `ListenHost` 防丢失）；`setup.DefaultWorkspacesText(cfg)` 回填。
- i18n 中英表加 `form.workspaces` / `form.workspaces_placeholder` / `preview.workspaces`。
- 现有 `FromForm` 签名不变（老调用/测试兼容）。

### 3.7 提示与审批页优化

- 约定：隧道/网络相关错误统一附「下一步：`gemini-hands doctor --net`」；`serve` 启动时 Funnel/cloudflared 失败处加同样提示。
- `/web` 审批页：待审批命令的 `Confirm` 上下文完整展示，破坏性类别（REBOOT/SHUTDOWN 类）红字高亮；批准/拒绝后停留并显示结果，不再跳空页。

## 4. 测试计划

- `diag`：`httptest` 起本地服务器模拟通/不通/慢响应；三条 Transport 并发执行与总耗时上限断言；`proxyReader` mock 断言 `BrowserProxy` 结论、Windows `ProxyServer` 分协议解析与 `ProxyOverride` 绕过匹配；`InboundActivity` 含日期行统计与旧无日期行容错；`Summarize` 各分支文案断言。
- requestlog：含日期格式输出、并发写入与轮转触发（写超 5MB 假文件）→ `.1` 生成；环形缓冲全模式生效、容量 200 截断且跳过 `/web/status` 自询。
- `/web/status`、`/web/config`：未登录 302 跳 `/web/login?next=...` 且拒绝非法 `next`（防开放重定向）；登录后 200 含关键区块；所有 POST 写接口 CSRF 拦截断言；`config/save` 合法/非法路径各自断言（非法不写盘、合法保存时保留既有 `ListenHost`、逗号/换行多目录均生效）；`/web/stop` 触发优雅退出回调并清理 `http.json`。
- `logs` 命令：`--errors` 过滤、`--tail`、文件轮转后 `--follow` offset 归零重读、文件不存在时友好提示。
- TUI：新输入框 focus 顺延、保存多目录断言（原 Task 5 测试）。
- 全量 `go test ./...`：不新增失败（Windows 既有基线除外）。
- 收尾：重编译 exe 部署 `.dotnet\tools`，实测 `doctor --net`、状态页、配置页保存/重启链路。

## 5. 影响文件清单

- 新增：`internal/diag/diag.go`、`diag_windows.go`、`diag_other.go`、`diag_test.go`
- 修改：`go.mod`（提升 `golang.org/x/sys` 为直接依赖）、`internal/oauth/oauth.go`（新增只读 `Stats()`）、`internal/server/server.go`、`requestlog.go`、`internal/web/web.go`（+status/config 处理器、CSRF 校验、安全回跳与导航，必要时拆 `status.go`/`configpage.go`）、`internal/doctor/doctor.go`、`cmd/gemini-hands/main.go`（doctor --net、logs、横幅、help、`onStop` 接线）、`internal/setup/setup.go`、`internal/tui/tui.go`、`internal/i18n/tables.go`
- 测试：`diag_test.go`、`web_test.go`、`server_test.go`、`tui_test.go`、`setup_test.go`、`cmd/gemini-hands/main_test.go`
- 部署：`bin/gemini-hands.exe` → `~/.dotnet/tools/gemini-hands.exe`

## 6. 非目标

- 不换语言、不自建隧道、不做后台常驻探测。
- 不热更新运行配置（保存后需重启生效）。
- 网页不编辑 cf-token；不做多用户/权限体系（仍单一主人密码）。
- 不改变现有 OAuth/PKCE/沙箱行为。
