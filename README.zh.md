<p align="center">
  <img src="docs/icon.svg" width="112" height="112" alt="Gemini Hands 图标：海军蓝底上的金色手和星星">
</p>

<h1 align="center">Gemini Hands</h1>

<p align="center">
  <a href="./README.md">English</a> · <a href="./README.zh.md">简体中文</a>
</p>

<p align="center">
  给<strong>网页版 Gemini</strong> 和本机 Gemini 应用用的本地 MCP。<br>
  以单文件 Go 二进制跑在你电脑上，让 Gemini 能读文件、搜代码、跑命令。
</p>

<p align="center">
  <img src="docs/gemini-hands-demo.gif" alt="Gemini Hands：启动本地服务，在 Gemini 中关联 MCP，并用网页操作本地文件" width="800" />
</p>

<p align="center"><img src="docs/architecture.svg" alt="网页版 Gemini 经 HTTPS 连到这台电脑。Gemini Hands 在本机监听，并操作文件和命令。"></p>

- 只监听本机端口。网页版 Gemini 经 **Tailscale Funnel**、**Cloudflare** 隧道或你自己的 HTTPS 反代进来
- 工具名和 PascalCase 参数沿用 Antigravity / 原版 agy（`Path`、`CommandLine`、`Confirm`）
- HTTP 提供 Streamable MCP（`/mcp`）和 OAuth；本机子进程可用 `stdio`，不必先配置
- 同一台机器只跑一份 HTTP。本机支持时，`run_command` 走操作系统沙箱（macOS Seatbelt 或 Linux bubblewrap）。没有沙箱时，破坏性命令默认拒绝，直到 `Confirm`。会话会认领写过的路径
- 零外部大模型 Key 的上下文减负与并发编排：内置确定性代码大纲 `code_outline`、纯 Go Code Mode（`execute` 支持 `await gather(...)` 并发扇出），以及服务端会话缓存 `session_memory`（`mem.*`）与计划检查点 `manage_plan`
- 界面语言默认 **English**；设置页或 `language=zh` 可改成中文

## 目录

- [要求](#要求)
- [安装](#安装)
- [五分钟上手](#五分钟上手)
- [接到网页版 Gemini](#接到网页版-gemini)
- [四种接法](#四种接法)
- [Tailscale 和 cloudflared](#tailscale-和-cloudflared)
- [命令](#命令)
- [配置](#配置)
- [工具](#工具)
- [行为约定](#行为约定)
- [本机 stdio](#本机-stdio)
- [审计页和图标](#审计页和图标)
- [进程和端口](#进程和端口)
- [排错](#排错)
- [环境变量](#环境变量)
- [开发](#开发)
- [许可证](#许可证)

## 要求

- Windows、macOS（Apple Silicon 或 Intel）或 Linux
- [GitHub Releases](https://github.com/luckfu/gemini-hands/releases) 上的单文件发布二进制（从源码构建需要 Go 1.25+）
- 网页版 Gemini：HTTPS 主机名（Tailscale Funnel 或 Cloudflare 即可）
- Tailscale 接法：已登录的 Tailscale，后台打开 Funnel 和 HTTPS 证书
- Cloudflare 接法：`cloudflared`（若 `PATH` 中未安装，首次 `serve` 时会自动下载并校验 SHA256；临时隧道不需要 Cloudflare 账号）

## 安装

[GitHub Releases](https://github.com/luckfu/gemini-hands/releases) 在 [releases/latest](https://github.com/luckfu/gemini-hands/releases/latest) 提供零运行依赖的单文件 Go 二进制。

| 机器 | 发布文件 |
|---|---|
| Linux x86_64 | `gemini-hands-linux-x86_64` |
| Linux aarch64 | `gemini-hands-linux-aarch64` |
| macOS Apple Silicon | `gemini-hands-macos-arm64` |
| macOS Intel | `gemini-hands-macos-amd64` |
| Windows x86_64 | `gemini-hands-windows-x86_64.exe` |

Linux、Apple Silicon 与 Intel Mac：

```bash
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) asset=gemini-hands-linux-x86_64 ;;
  Linux-aarch64) asset=gemini-hands-linux-aarch64 ;;
  Darwin-arm64) asset=gemini-hands-macos-arm64 ;;
  Darwin-x86_64) asset=gemini-hands-macos-amd64 ;;
  *) echo "没有适合 $(uname -s) $(uname -m) 的发布文件。" >&2; exit 1 ;;
esac
curl -fL -o gemini-hands "https://github.com/luckfu/gemini-hands/releases/latest/download/${asset}"
chmod +x gemini-hands
sudo mv gemini-hands /usr/local/bin/gemini-hands
gemini-hands serve
```

Windows x86_64：

```powershell
curl.exe -fL -o gemini-hands.exe "https://github.com/luckfu/gemini-hands/releases/latest/download/gemini-hands-windows-x86_64.exe"
.\gemini-hands.exe serve
```

Linux 二进制静态链接（`CGO_ENABLED=0`），不依赖系统 glibc。macOS 二进制没有签名；若被 Gatekeeper 拦住，执行 `xattr -d com.apple.quarantine "$(command -v gemini-hands)"`。Windows 上 `run_command` 使用 `cmd.exe /C`。

从源码构建：

```bash
git clone https://github.com/luckfu/gemini-hands.git
cd gemini-hands
make build
./bin/gemini-hands serve
```

## 五分钟上手

```bash
gemini-hands serve
```

还没有配置时会打开交互式终端界面。选别人怎么连到这台机器，填工作目录，选 **Save and start**（中文界面是「保存并启动」）。

启动日志会打印 MCP 地址和主人密码。也可以随时再看：

```bash
gemini-hands url         # 网页版 Gemini 要填的 https://…/mcp
gemini-hands password    # 主人密码，并复制到剪贴板
```

把地址填进 Gemini 自定义 Connector。Client ID / Secret 留空。授权页粘贴主人密码。

日常：

```bash
gemini-hands serve      # 启动
gemini-hands stop       # 停止
gemini-hands setup      # 改配置
gemini-hands doctor     # 自检
```

语言（默认英文）：

```bash
gemini-hands config set language=zh    # 中文
gemini-hands config set language=en    # English
```

## 接到网页版 Gemini

```mermaid
sequenceDiagram
    participant You as 你
    participant Hands as Gemini Hands
    participant Gemini as 网页版 Gemini
    You->>Hands: serve（Funnel 或 Cloudflare）
    Hands-->>You: https://主机/mcp + 主人密码
    You->>Gemini: 自定义 Connector 地址，ID/Secret 留空
    Gemini->>Hands: OAuth 注册并授权
    You->>Hands: 粘贴主人密码
    Hands-->>Gemini: code 和令牌
    Gemini->>Hands: 调用 MCP 工具
```

1. 服务必须在跑。
2. 打开 [gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors) → **+ Custom**。
3. MCP Server URL 填 `gemini-hands url` 的输出，例如：

   ```text
   https://macbook-air.你的tailnet.ts.net/mcp
   https://xxxx.trycloudflare.com/mcp
   ```

4. **Client ID**、**Client Secret** 留空。动态客户端注册会接受 Gemini 的 6 个 `oauth-redirect*.googleusercontent.com` 回调。
5. 批准页粘贴主人密码：启动日志里那一行，或 `gemini-hands password`。它在 `~/.gemini-hands/auth.json` 的 `ownerToken`，不是 Google 账号密码。
6. 连上之后，普通对话和 Gemini Task 都可以调工具。

Google 按**主机名**绑定 Connector。不要在同一个主机名下再挂第二个测试 Connector，否则会 401。并行测试请换主机名（例如 `*.ts.net` 和 `*.trycloudflare.com`）。

trycloudflare 每次启动主机名都会变，Gemini 里要改成新地址。Tailscale Funnel 或 Cloudflare Named Tunnel 可以长期使用固定地址。

## 四种接法

<p align="center"><img src="docs/modes.svg" alt="local、tailscale、cloudflare、public 四种接法"></p>

Gemini Hands 始终只监听本机（`public` 听 `0.0.0.0`）。远程接法把 HTTPS 转到这个端口。默认 `7676`。

| 接法 | `connect` | 网页版 Gemini | 谁开隧道 |
|---|---|---|---|
| 只给本机 | `local` | 连不过来 | 无。填 `http://127.0.0.1:7676/mcp` 或用 stdio |
| Tailscale Funnel | `tailscale` | `https://机器名.ts.net/mcp` | 启动时 `tailscale funnel --bg --yes <端口>` |
| Cloudflare 隧道 | `cloudflare` | `https://xxxx.trycloudflare.com/mcp` 或自定义域名 | 启动时 `cloudflared`（临时或命名隧道） |
| 已有公网 HTTPS | `public` | 你填的 `https://域名/mcp` | 你的反代把 443 转过来 |

### local

只给这台电脑上的客户端。不启用 OAuth。适合本机 Gemini、调试、`stdio`。

### tailscale

1. 安装并在本地客户端完成登录 Tailscale（[下载](https://tailscale.com/download)），确认桌面右下角托盘或顶部菜单栏图标处于已连接状态（不是未登录的 `Log in` 状态）。
2. 在 [Tailscale 管理后台 DNS](https://login.tailscale.com/admin/dns) 打开 **MagicDNS** 和 **HTTPS Certificates**。
3. **首次开通 Funnel 的网页授权确认（必看：为什么会一直停在「正在开通 Tailscale Funnel…」）**：Tailscale 管理后台的 DNS 页面并没有单独的 Funnel 开关；你的账号/节点**第一次**调用 `tailscale funnel` 时，Tailscale CLI 会输出一个一次性授权链接（`https://login.tailscale.com/f/funnel?node=...`），然后**一直挂起阻塞，直到你在浏览器打开该链接并点击 Enable**（点击后会自动写入 `funnel` ACL 权限）。
   - 如果启动时一直停在「正在开通 Tailscale Funnel…」，请打开终端打印出的 `https://login.tailscale.com/f/...` 授权链接；若旧版本终端未回显该链接，可在终端手动执行一次下面的命令查看并完成网页确认：

     ```bash
     # macOS / Linux（或 PATH 已生效的新 Windows 终端）：
     tailscale funnel --bg --yes 7676
     ```

     ```powershell
     # Windows PowerShell（刚装完 Tailscale、旧窗口尚未刷新 PATH 时可直接用完整路径）：
     & "C:\Program Files\Tailscale\tailscale.exe" funnel --bg --yes 7676
     ```

     把打印出的 `https://login.tailscale.com/f/...` 复制到浏览器点击 **Enable**，授权完成后本次及后续 `gemini-hands serve` 都会立即放行启动。
4. 执行 `gemini-hands config set connect=tailscale` 后 `gemini-hands serve`（地址留空，启动时自动开通 Funnel；未检测到 `tailscale` 时会打印安装说明并退出）。
5. 主机名一般是 `https://<机器名>.<tailnet>.ts.net`，重启也不会变。*（如果不想登录账号或配置 Tailscale 后台授权，可改选免账号零确认的 `cloudflare` 临时隧道。）*

### cloudflare

内置 `cloudflared` 管理：启动时会依次查找 `GEMINI_HANDS_CLOUDFLARED`、构建时可选内嵌二进制（`make build-bundled`）、`~/.gemini-hands/bin/cloudflared`、`PATH`，均未命中时自动下载官方版本并校验 SHA256：

- **临时隧道（`*.trycloudflare.com`，免账号）**：

  ```bash
  gemini-hands init --connect cloudflare
  gemini-hands serve
  ```

  启动后会醒目打印分配到的公网域名与 `/mcp` 地址；网页版 Gemini 必须使用**这次启动打印的**主机名。

- **固定域名 + Cloudflare Tunnel Token（长期稳定地址）**：

  1. 在 Cloudflare Zero Trust（**Networks → Tunnels**）建好隧道并配置 **Public Hostname** 指向 `http://127.0.0.1:7676`。
  2. 用现有命令写入 Token（安全保存在 `0600` 权限的 `~/.gemini-hands/cloudflare.json`，不混入 `config.json`）并启动：

     ```bash
     gemini-hands init --connect cloudflare --cf-token <CF_TUNNEL_TOKEN>
     # 也可以随时用 config set 增改或清空：
     gemini-hands config set cf-token=<CF_TUNNEL_TOKEN> cf-protocol=http2 bearer-token=auto
     gemini-hands serve
     ```

- **受限网络与通用 MCP 客户端**：`serve` 支持 `--protocol auto|http2|quic`（`GEMINI_HANDS_TUNNEL_PROTOCOL`）、`--proxy <url>`（`GEMINI_HANDS_TUNNEL_PROXY` / `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY`）、`--cf-token`（`CLOUDFLARE_TUNNEL_TOKEN`）与 `--bearer-token <token|auto>`（`GEMINI_HANDS_BEARER_TOKEN`，在保留 OAuth 2.1 的同时支持静态 Bearer Token）；`init` 与 `config set` 对应参数为 `cf-protocol`、`cf-proxy`、`cf-token`、`bearer-token`。执行 `gemini-hands config set cf-token=` 即可清除 Token 退回临时隧道。
- **外部手动隧道**：若你在外部自行运行了 `cloudflared`，不设 `--cf-token` 并把 `https://space.你的域名` 写入 `publicBaseUrl` 后，`serve` 不会再重复拉起 `cloudflared`。

Named Tunnel 把 HTTPS 转到 `http://127.0.0.1:7676` 时，`Host` 仍是公网主机名。服务听在回环地址上，MCP SDK 对这种连接上的非回环 Host 返回 HTTP 403。把公网根地址写入配置（本步）后，只放行这个主机名和 443 端口，其它非回环 Host 仍然拒绝。

若要保持 SDK 的原检查不变：在 Cloudflare Zero Trust 里编辑这条已发布的应用路由，打开 Additional application settings → HTTP Settings，把 **HTTP Host Header** 设为 `127.0.0.1:7676`（源站端口）。公网主机名和源站地址不要改。

### public

前面已经有 Nginx / Caddy / 云负载均衡终止 TLS。Gemini Hands 听 `0.0.0.0:<端口>`。配置里填浏览器已经能打开的 https 根地址，不要带 `/mcp`。

## Tailscale 和 cloudflared

只有网页版 Gemini 才需要隧道。`stdio` / `connect=local` 不用。

### Tailscale

| 系统 | 常见装法 |
|---|---|
| macOS | 官网 App，或 `brew install --cask tailscale` |
| Windows | 安装包，或 `winget install Tailscale.Tailscale` |
| Linux | 官网按发行版给的包，或 `curl -fsSL https://tailscale.com/install.sh \| sh` |

### cloudflared

| 系统 | 常见装法 |
|---|---|
| macOS | `brew install cloudflared` |
| Windows | `winget install Cloudflare.cloudflared`，或 `.msi` |
| Debian / Ubuntu | Cloudflare apt 源，或 GitHub Releases 的 `.deb` |
| 其他 Linux | GitHub Releases 里对应架构的二进制，放进 `PATH` |

不要假定每台机器都有 `brew`。终端里能跑 `cloudflared --version`、`tailscale status` 即可（Cloudflare 模式下若未安装 `cloudflared`，Gemini Hands 也会自动下载）。

## 命令

```text
gemini-hands                 打开界面。没有配置就新建；有配置则启动或修改
gemini-hands setup           直接进入修改
gemini-hands config          查看当前配置（同 config show）
gemini-hands config show
gemini-hands config path     打印 ~/.gemini-hands/config.json
gemini-hands config set …    改单项，不必重写全部
gemini-hands password        打印主人密码并复制到剪贴板
gemini-hands url             打印网页版 Gemini 要填的 MCP 地址
gemini-hands serve           按配置启动。没有配置就先打开界面
gemini-hands serve --setup   先改配置再启动
gemini-hands serve --stdio   同 stdio
gemini-hands stop            停掉正在跑的 HTTP
gemini-hands doctor          检查接法、地址、隧道
gemini-hands status          同 doctor
gemini-hands stdio           本机子进程，不必先配置
gemini-hands help            长帮助，或 `help stdio` / `help serve` / `help init`
gemini-hands version         打印版本
gemini-hands init            用参数写一整份配置（需要 --connect）
```

`config.json` 已经存在时，`gemini-hands serve` 直接启动，不打开设置界面。单独的 `gemini-hands` 或 `gemini-hands serve --setup` 才会打开。

`stdio` 和 `serve` 还可加 `--workspace`、`--hold-ms`、`--audit-log`（或 `--no-audit-log`）、`--no-sandbox`、`--sandbox-ro`、`--sandbox-hide-secrets` 和 `--yolo`。`serve` 还可加 `--port` 和 `--listen-host`。`gemini-hands stdio --help` 和 `gemini-hands serve --help` 会列出这些参数。`--no-sandbox` 和 `GEMINI_HANDS_NO_SANDBOX=1` 关掉操作系统沙箱，改回 Confirm / 拒绝拦截。`--yolo`（或 `GEMINI_HANDS_YOLO=1`）默认不开启，显式开启后可免除客户端 `destructiveHint` 弹窗、本地 `Confirm` 拦截和远端 `/web` 命令审批，同时保留操作系统沙箱与工作区路径限制。需要注意，MCP 的 ToolAnnotations 仅作为给客户端的参考提示，宿主客户端或其云端安全审查仍可能对个别高影响调用（如整文件覆盖）弹出一次性确认。`--sandbox-hide-secrets`（或 `GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1`）同样默认关闭。操作系统沙箱开启时，它会让 `run_command` 看不到真实家目录，并丢掉名字像密钥的环境变量。Windows 上或沙箱关闭时没有任何作用。详见下方「命令沙箱」。

```bash
gemini-hands setup
gemini-hands config set workspace ~/Documents/gemini-hands
gemini-hands config set connect=cloudflare
gemini-hands config set connect=tailscale
gemini-hands config set port=7676
gemini-hands config set public-url=https://space.example.com
gemini-hands config set workspace=~/项目 connect=local
gemini-hands config set language=zh
gemini-hands config set workspaces=D:\,G:\    # 额外工作目录（逗号分隔）
```

多个工作目录也可以用 `serve` / `stdio` 的可重复参数 `--workspace-extra <目录>` 追加，或设环境变量 `GEMINI_HANDS_WORKSPACES`（Windows 用 `;`，Unix 用 `:` 分隔）。主目录仍是 `workspace`，额外目录与它权限完全相同（读写、搜索、命令）。无参数裸启动时，只要已有配置就直接启动服务；改配置用 `gemini-hands setup` 或 `serve --setup`。

`config set` 可写：`connect`、`port`、`workspace`、`public-url`、`listen-host`、`hold-ms`、`language`、`cf-token`、`cf-protocol`、`cf-proxy`、`bearer-token`。切换接法会清掉旧公网地址，让 Tailscale / Cloudflare 重新开通。

正在跑的服务不会自己吃到新配置：

```bash
gemini-hands stop
gemini-hands serve
```

一次性写入（覆盖整份，不是合并）：

```bash
gemini-hands init --connect cloudflare --port 7676 --workspace ~
gemini-hands init --connect public --public-url https://space.example.com --port 7676
```

## 配置

文件在 `~/.gemini-hands/`（`GEMINI_HANDS_HOME` 可改）。若只有旧的 `~/.gemini-space`，第一次启动会改名。

| 文件 | 内容 |
|---|---|
| `config.json` | 接法、端口、工作目录、公网地址、语言 |
| `auth.json` | 主人密码 `ownerToken` |
| `oauth.json` | 持久化的 OAuth 客户端和令牌（重启不掉线，`0600` 权限） |
| `cloudflare.json` | 可选的 Cloudflare 命名隧道 Token、协议、代理与 Bearer Token（`0600` 权限） |
| `http.json` | 正在跑的 HTTP 进程（启动时写，退出时删） |
| `cloudflared.log` | Cloudflare 隧道日志 |
| `tailscale.log` | Funnel 日志 |
| `audit.jsonl` | 工具调用的 JSONL 审计，权限 `0600`。满 5 MiB 轮转到 `audit.jsonl.1`。默认开启 |

| 字段 | 含义 | 默认 |
|---|---|---|
| `connect` | `local` / `tailscale` / `cloudflare` / `public` | 必填 |
| `listenPort` | 本机端口 | `7676` |
| `listenHost` | 一般不用填。`public` 默认 `0.0.0.0`，其余 `127.0.0.1` | `null` |
| `publicBaseUrl` | https 根地址，不要带 `/mcp`。Tailscale / Cloudflare 可留空 | `null` |
| `workspace` | 主工作目录（也是 `run_command` 起始目录与技能索引基准） | 家目录 |
| `workspaces` | 额外工作目录数组，和 `workspace` 平级、都可读写；旧配置可省略 | `[]` |
| `holdMs` | 返回 task id 前最多等多少毫秒 | `45000`（500–55000） |
| `language` | 界面语言 `zh` 或 `en` | `en` |

界面（`gemini-hands` / `setup`）顶部可选 **中文 / English**。首页会显示主人密码。`serve` 每次启动也会打印。

## 工具

参数是 PascalCase。路径必须是绝对路径。没有单独的「打开工作区」步骤。

`initialize` 时，服务端会在 `instructions` 里附上一段短索引（新会话建立时动态刷新）：工作区根路径、存在的 `AGENTS.md` 和 `CLAUDE.md`，以及 `.agents/skills/*/SKILL.md` 里每个技能的 `name — description — 绝对路径`。由于 Gemini 等 MCP 客户端会跨变更缓存 `initialize` 的 `instructions` 与工具描述，建议会话连接时先调用 `workspace_context` 获取实时内联的 `AGENTS.md` / `CLAUDE.md` 正文与最新技能索引。`SKILL.md` 正文仍按需用 `read_file` 读取；如果只需技能索引，也可调用 `list_skills`。

| 工具 | 作用 |
|---|---|
| `read_file` | 读工作目录内文本（带 1-based 行号，单次最多 800 行 / 46080 字节）或内联 PNG/JPEG/GIF/WebP 图片（≤5MB）。被截断时，标题会写出下一次要用的 `ByteOffset`；若行窗口也截断了，还会写出下一个 `StartLine` |
| `write_file` | 在工作目录内创建或覆盖普通文件。已存在时要 `Overwrite` 或 `Append` |
| `edit_file` | 精确替换 `Target` 为 `Replacement`（默认要求唯一匹配，全部替换需 `ReplaceAll: true`） |
| `list_dir` | 列目录 |
| `grep_search` | 搜文件内容，可正则、可忽略大小写 |
| `find_by_name` | 按 glob 找文件名，例如 `*.go` |
| `code_outline` | 零 LLM 确定性代码结构大纲（Go AST + Python、TS/JS、Rust、C/C++/Java/Kotlin/C#/Swift、Ruby、PHP、Shell 与 Markdown 标题及行号范围），无需读完整文件即可定位（支持 `MaxDepth`、`MaxFiles`、`IncludePrivate`） |
| `run_command` | 在工作目录跑 zsh（无 zsh 时回退 `/bin/sh`），沙箱开启时包在操作系统沙箱里。Windows 上使用 `cmd.exe /C`，没有沙箱。非守护进程会先等；超时返回 task id |
| `manage_task` | `list` / `status` / `send_input` / `kill` 后台命令 |
| `execute` | Code Mode：在内置独立纯 Go worker 里调用 `await tools.*`、`await gather([...])`（单脚本最高 8 路并发工具调用）及 `mem.set` / `mem.get` / `mem.has` / `mem.delete` / `mem.keys` / `mem.clear`（服务端会话草稿区） |
| `poll_execution` | 等还在跑的 `execute` |
| `cancel_execution` | 取消 `execute` |
| `session_memory` | `get` / `set` / `delete` / `list` / `clear` 服务端内存草稿区（`Key`、`Value`，支持 JSON 或纯文本，单作用域上限 64 个键 / 单值 256 KB / 总计 2 MB），与 `execute` 内的 `mem.*` 互通 |
| `manage_plan` | `set` / `get` / `clear` 会话级分阶段计划（`Goal`、带 `pending`/`in_progress`/`done`/`skipped`/`failed` 状态的 `Steps` 及持久化关键结论 `Findings`，各最多 25 条），实时显示在 `/web` 审计页 |
| `workspace_context` | 返回工作区实时上下文 JSON：工作区根路径、内联的 `AGENTS.md` / `CLAUDE.md` 正文（单文件上限 16 KB，超出带 `truncated`），以及最新 `.agents/skills/*/SKILL.md` 索引（不含技能正文），整包控制在 56 KB 内。会话连接时优先调用，避免依赖客户端缓存 |
| `list_skills` | 返回工作区技能索引 JSON：每个 `.agents/skills/*/SKILL.md` 的名字、一行描述和绝对路径，以及存在的 `AGENTS.md` / `CLAUDE.md`。不含文件正文。JSON 控制在 56 KB 内，装不下的技能计入 `omitted` |
| `server_info` | 当前接法和 MCP 地址，并带 `sandbox`（`seatbelt`、`bwrap` 或 `none`）。不读文件 |

`run_command` 常用：`CommandLine`、`toolSummary`、`WaitMsBeforeAsync`、`IsDaemon`、`Confirm`。

没有网页搜索、浏览器、定时任务、子代理调度。那些不在范围内。

## 行为约定

**工作目录。** `workspace`（默认家目录）既是 `run_command` 的起始目录，也是所有文件与搜索工具的目录白名单。工作目录之外的路径（包括指向外部的符号链接）以及敏感凭据目录（`~/.gemini-hands`、`~/.ssh`、`~/.gnupg`、`~/.aws`、`~/.kube`、`~/.docker`、`~/.gemini`、`~/.config/gh`、`~/.config/gcloud`）对文件工具拒绝。当 `sandbox` 为 `none`（Seatbelt 或 bubblewrap 不可用、处于嵌套沙箱，或使用了 `--no-sandbox` / `GEMINI_HANDS_NO_SANDBOX=1`）时，`run_command` 也会拒绝命令里写出的这些路径。沙箱开启时，`run_command` 运行在可写的虚拟 `$HOME` 中，只允许只读 `~/.ssh/config` 和 `known_hosts`；SSH 私钥与其他凭据/个人目录仍然被拦截。见下方「命令沙箱」。

**初始化索引。** MCP `initialize` 下发的 `instructions` 以工具说明开头，接着是 `Workspace root:`，然后是工作区根下存在的 `AGENTS.md` 和 `CLAUDE.md`。每一行约定都带绝对路径，并说明动手前先读。技能只索引 `<workspace>/.agents/skills/*/SKILL.md`，不扫描 `.claude/skills`、`.opencode/skills`，也不扫描工作区根下的 `skills/`。每个技能一行，格式是 `name — description — 绝对路径`，取自 YAML frontmatter。这份 frontmatter 不可信：`name` 和 `description` 会清洗并限长，文件正文不会复制进 instructions。需要全文时再用 `read_file`。索引会在约定文件或 `SKILL.md` 的 mtime 变化时动态刷新给新发起的 `initialize` 会话，普通工具调用不会再次遍历技能目录。instructions 控制在 8 KB 以内。工作区根路径和约定文件排在最前。技能列不下时，保留按名称排在前面的条目，末尾加上 `… and M more skills, call list_skills`。`workspace_context` 会实时读取并内联 `AGENTS.md` / `CLAUDE.md` 正文（单文件上限 16 KB）及最新技能索引（整包 56 KB 上限），帮助带缓存的客户端一次拉取最新规则；`list_skills` 返回不含正文的 JSON 索引，最多 200 个技能，并把 JSON 控制在 56 KB 内，装不下的部分计入 `omitted`。

**等待。** 非守护命令在服务端等到结束，最长约 `holdMs`（默认 45 秒）。超时返回 task id，再用 `manage_task` + `Action=status` + `TaskId`。

**会话隔离。** 某个 Gemini 会话写过的路径会被认领。另一个会话不能写该路径或其子路径。使用 OAuth 时，同一客户端的各个会话共享认领：Gemini 每批工具调用都会新开一个 MCP 会话且不关闭旧会话，按会话认领会挡住它自己后续的编辑。因此同一 Gemini 账号下的两个对话可以写同一批文件。未使用 OAuth 时（本机连接或 stdio），认领仍按 MCP 会话隔离。`session_memory`（`mem.*`）、`manage_plan` 以及 Code Mode 执行句柄（`poll_execution` / `cancel_execution`）同样遵循这一作用域规则——OAuth 同客户端跨批重连时自动保持状态，本机 HTTP 或 `stdio` 下按 MCP 会话严格隔离，并在会话空闲 2 小时后自动回收。

**命令沙箱。** macOS 上会先做一次短试跑探测 `sandbox-exec` 是否可用，通过后将 `run_command` 包进 Seatbelt（若宿主桌面客户端本身已在 macOS 沙箱内导致 `sandbox_apply: Operation not permitted`，则自动降级为 `sandbox: none`，避免报错中断）。Linux 上，若 `PATH` 里有 `bwrap` 且短探测成功，会包进 bubblewrap。此时 `server_info` 的 `sandbox` 为 `seatbelt`、`bwrap` 或 `none`。这不是封闭容器：

- **工作目录与虚拟 `$HOME`。** 工作区与一个随服务生命周期创建的隔离可写虚拟 `$HOME` 可写（已把 `XDG_*`、`GOCACHE`、npm/uv 缓存指过去，并在启动时拷贝无害的 git / ssh 客户端配置副本、退出时自动清理）；宿主机已有工具链目录（`~/go`、`~/.cargo`、`~/.rustup`）默认仍只读可用；开启 `--sandbox-hide-secrets` 后不再自动暴露。Linux 上 `/tmp` 也是独立的 tmpfs（`TMPDIR=/tmp`）。
- **Linux（`bwrap`）。** 把 `/` 只读绑定进去（`--ro-bind / /`），网络仍开放（没有 `--unshare-net`），挂载可写虚拟 `$HOME`，并遮蔽敏感凭据目录（含 `~/.ssh`）、个人目录（`~/Documents`、`~/Desktop`、`~/Downloads`，除非工作区就在里面）、shell 历史和审计日志；仅重新只读绑定安全的 SSH 元数据文件（`~/.ssh/config`、`known_hosts`、`known_hosts2`）以及 `--sandbox-ro` 显式放行的路径，保证 SSH Host 别名与 `ssh-agent` 可用，同时私钥不可读。
- **WSL。** 仅当主机是 WSL 时，bubblewrap 会在绑定工作区之前多加一组参数：在 `/mnt` 上挂 tmpfs，并传入 `--unsetenv WSL_INTEROP`。若 `/mnt/wsl/resolv.conf` 存在，则把它只读绑定回去，这样当 `/etc/resolv.conf` 指向该文件时 DNS 仍然可用。若 `/run/WSL` 是目录，则用 tmpfs 盖住它。`/mnt` 上的 tmpfs 会藏起 Windows 盘符；清掉 `WSL_INTEROP` 并盖住 `/run/WSL` 会切断 Windows 互操作，沙箱里的命令不能再启动 Windows `.exe`。工作区绑定发生在 `/mnt` tmpfs 之后，因此位于 `/mnt` 下的工作区（例如 `/mnt/c/...`）仍然可用。普通 Linux 不会加上这些参数。
- **macOS（`seatbelt`）。** 拒绝向工作区、虚拟 `$HOME`（`.ssh` 除外）和临时目录之外写入，同时拒绝读写凭据路径（含 `~/.ssh`）、个人目录（除非工作区在其中）、shell 历史及审计日志；精准放行 `~/.ssh/config` / `known_hosts` 单文件只读与 `--sandbox-ro` 路径只读，确保 SSH 私钥不可被读取或列目录。
- **可选：隐藏家目录与密钥环境变量（`--sandbox-hide-secrets`、`GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1`）。** 默认关闭，只有传入该参数或把变量设为 `1` 才生效，并且只在操作系统沙箱开启时生效（Linux bubblewrap 或 macOS Seatbelt）。Windows 上，以及沙箱关闭时（`--no-sandbox`、`GEMINI_HANDS_NO_SANDBOX=1`，或 Seatbelt / bubblewrap 不可用），这个参数和变量会被接受，但不改变命令行为。开启后，`run_command` 读不到真实家目录里其余的文件，包括原本不在凭据黑名单上的文件，例如 `~/.config` 里的 token。Bubblewrap 会在绑定工作区之前在家目录上挂 tmpfs。在 WSL 上，如果家目录本来就在 `/mnt` 下面，则由那层 `/mnt` tmpfs 盖住，不再单独挂一次。Seatbelt 会拒绝读写该家目录，然后再把工作区重新放行。位于家目录里面的项目目录仍然可读可写。如果工作区*就是*家目录（这也是默认工作区），或者工作区包含家目录，则不会盖住家目录，否则工作区本身也不可用。虚拟 `$HOME`、拷进其中的 git / SSH 客户端文件、宿主机上只读的 `~/.ssh/config`、`known_hosts`、`known_hosts2`，以及每一条 `--sandbox-ro` / `GEMINI_HANDS_SANDBOX_RO` 路径都继续可用。SSH 私钥仍然不可读。家目录下的宿主机工具链目录（`~/go`、`~/.cargo`、`~/.rustup`）不再自动填进环境变量；命令还需要它们时请传 `--sandbox-ro`。若某条 `--sandbox-ro` 正好是家目录或家目录的上级，则这条显式放行优先，该目录树重新可读。同一模式还会在命令启动前丢掉从父进程继承的、名字看起来像密钥的环境变量。比较时不区分大小写，并按 `_` 分段。某一段等于或以这些词结尾时丢掉：`SECRET`、`SECRETS`、`TOKEN`、`TOKENS`、`PASSWORD`、`PASSWD`、`APIKEY`、`APIKEYS`、`CREDENTIAL`、`CREDENTIALS`（因此 `MYSECRET` 会丢掉，`TOKENIZERS` 不会）。某一段正好是 `PASS` 或 `PWD` 时也丢掉，但变量名本身是 `PWD` 或 `OLDPWD` 时保留。相邻两段构成 `API`+`KEY`/`KEYS`、`ACCESS`+`KEY`/`KEYS`、`PRIVATE`+`KEY`/`KEYS`、`ACCESS`/`SESSION`/`AUTH`+`TOKEN`/`TOKENS`，或 `CLIENT`+`SECRET`/`SECRETS` 时也丢掉。会被丢掉的例子：`OPENAI_API_KEY`、`AWS_SECRET_ACCESS_KEY`、`AWS_ACCESS_KEY_ID`、`AWS_SESSION_TOKEN`、`GITHUB_TOKEN`、`DATABASE_PASSWORD`。会保留的例子：`PATH`、`HOME`、`USER`、`SHELL`、`TERM`、`LANG`、`SSH_AUTH_SOCK`、`GOPATH`、`TOKENIZERS_PARALLELISM`。只看变量名，不看值，所以写在中性名字里的密码仍会保留。沙箱自己设置的变量（`HOME`、`PWD`、`PATH`、Linux 上的 `TMPDIR`，以及虚拟 `XDG_*` 目录）仍会设置。
- **降级与自定义只读。** Windows 以及 Seatbelt（含嵌套沙箱）或 `bwrap` 不可用的机器自动降级为 `sandbox: none` 并启用 `Confirm` 静态护栏。此时 `--sandbox-hide-secrets` 会被接受，但不改变命令行为。如需给特定工具额外放行宿主机只读配置目录，可重复传入 `--sandbox-ro <path>` 或设置 `GEMINI_HANDS_SANDBOX_RO`。

沙箱开着时，本机和 stdio 模式在破坏性命令之前不再要求 `Confirm`。命令会直接执行，只受上面的操作系统限制。远程 HTTP 即使开了沙箱，仍然要在 `/web` 上「批准一次」，再带 `Confirm: true`。`--no-sandbox` 或 `GEMINI_HANDS_NO_SANDBOX=1` 强制 `sandbox: none`。

如果服务进程自己的 `PATH` 只有系统目录（`/usr/bin`、`/bin`、`/usr/sbin`、`/sbin`），图形界面启动时常见这样，命令还会继承用户登录 shell 里的目录。`GEMINI_HANDS_NO_LOGIN_PATH=1` 跳过这次探测。

**破坏性命令。** 这条拦截只在 `sandbox` 为 `none` 时生效。`rm -rf` 打到 `/`、`/*`、`~`、`*`，根目录/家目录上的递归 `chmod`/`chown`/`find -delete`，`mkfs` / `shutdown` / `reboot` / `dd`，以及破坏性 `git`（`reset --hard`、`clean -f`、`push --force`）会先拒绝。远程模式下必须由主人在 `/web` 审计页点击「批准一次」后再带 `Confirm: true` 重试；本机 / stdio 模式在对话确认后带 `Confirm: true` 重试。`Confirm` 不能用来逃出沙箱。

**审计日志。** 工具调用追加到 `~/.gemini-hands/audit.jsonl`（可用 `--audit-log` 或 `GEMINI_HANDS_AUDIT_LOG` 改路径；`off` / `none` 或 `--no-audit-log` 关闭）。每行是 JSON，字段为 `ts`、`session`、`tool`、`args`、`output`、`isError`。文件权限 `0600`。满 5 MiB 改名为 `audit.jsonl.1` 再开新文件。参数截到 500 字，输出截到 1500 字。内存里的审计页仍只留最近 200 条。

**代码大纲。** `code_outline` 以零外部 LLM 调用的确定性方式提取文件或目录树符号结构，方便模型在读取整份大文件前先定位签名与行号区间。`.go` 文件使用标准库 `go/parser` AST 提取包名、类型/结构体/接口及函数/方法签名与 `Lstart-Lend` 行号范围（存在语法错误时自动回退行扫描）；Python、TypeScript/JavaScript、Rust、C/C++/Java/Kotlin/C#/Swift、Ruby、PHP、Shell 以及 Markdown 标题（自动跳过围栏代码块）均按确定性规则提取。单文件调用默认包含私有/未导出符号（`IncludePrivate: true`），目录遍历默认只展示导出/公开符号（`IncludePrivate: false`，`MaxDepth` 默认 4 / 上限 10，`MaxFiles` 默认 80 / 上限 300，自动跳过 `.git`、`node_modules`、`vendor`、`dist`、`build`、`target`、`.next`、`.venv`、`__pycache__`，单文件上限 2 MiB），并同样受工作区与敏感路径护栏约束。

**会话内存与计划。** `session_memory`（以及 `execute` 内的 `mem.*`）为每个会话作用域提供纯服务端内存草稿区（上限 64 个键、单值 256 KB、总计 2 MB；合法 JSON 原生保真存储，`mem.get` 可保留数值类型、布尔值、列表与字典键顺序），使大规模扫描的中间数据留在服务端，仅将精简摘要回传主对话上下文。`manage_plan` 用于在长对话中锚定分阶段计划（`Goal`、最多 25 个带 `pending` / `in_progress` / `done` / `skipped` / `failed` 状态与可选 `Note` 的 `Steps`，以及最多 25 条持久化关键结论 `Findings`）。两者均只驻留服务端内存、不污染工作区文件，并实时展示在 `/web` 审计页。

**输出上限。** 单次工具回复截到 64 KB，并注明收窄查询。`workspace_context` 和 `list_skills` 的 JSON 更早截断，上限 56 KB（其中 `workspace_context` 单份约定正文最多内联 16 KB）。`code_outline` 输出上限为 48 KB，超限时会在末尾注明省略的文件数量。Code Mode 的日志不超过 8 KB，完成时的 `result` 不超过 24 KB，`error` 不超过 4 KB。结果被截会带 `truncated` 和 `truncation_note`；日志被截会带 `logs_truncated`。

**Code Mode。** 需要跨多文件批量探测或修改时用 `execute`，在内置独立 worker 里调 `tools.*`（支持 `read_file`、`write_file`、`edit_file`、`run_command`、`manage_task`、`list_dir`、`grep_search`、`find_by_name`、`code_outline`、`session_memory`、`manage_plan`）。每次 `await tools.*` 返回 `{"text": str, "isError": bool}`。服务端最多同时运行 6 个 `execute` worker；单次执行最多 64 次工具调用、通过 `await gather(...)` 最多 8 路并发在途工具调用、最多 256 次 `mem.*` 草稿区读写、最长运行 120 秒；禁止 `import`、私有属性访问和 `Confirm: true`。`await gather([c1, c2, ...])`（或 `await gather(c1, c2, return_exceptions=True, max_concurrency=4)`）通过多路复用 IPC 管道并行扇出 `tools.*` 与 `sleep` 调用，而用户自定义的 `async def` 协程仍在解释器单协程内顺序求值，避免数据竞争。内置 `mem` 模块（`mem.set(key, val)`、`mem.get(key, default=None)`、`mem.has(key)`、`mem.delete(key)`、`mem.keys()`、`mem.clear()`）可直接读写该会话的服务端草稿区，不占用 64 次工具调用配额。worker 是纯 Go 实现的子集解释器（不依赖 CPython，保持发布构建 `CGO_ENABLED=0`），支持允许的内置函数、推导式、`for`、`try`、f-string、`def` / `async def`、`await tools.*`、`await gather(...)` 和 `mem.*`；`class`、`with`、`match`、`yield`、海象赋值和装饰器会被拒绝；`re` 使用 Go 的 RE2 引擎，不支持反向引用和环视。后台任务在两次调用之间结束时，完成通知单独成一块文本，不拼进工具的 JSON 或文件正文，避免把载荷弄坏。

**OAuth。** `local` 和 `stdio` 不要求 OAuth。远程接法启用动态客户端注册，并将客户端和令牌持久化在 `oauth.json`（`0600`）。主人密码只用于授权页。

## 本机 stdio

给本机 Gemini / 编辑器当子进程，不监听端口，也不必先写配置：

```bash
gemini-hands stdio
```

协议走 stdout，人看的日志在 stderr。若已有配置，会沿用 `workspace` 和 `holdMs`。stderr 还会打印工作目录、沙箱模式、审计日志路径，以及一段可直接复制的 `mcpServers` JSON。HTTP 启动时也会打印同样一块，里面是 MCP 地址。`gemini-hands help` 打印长命令说明；`help stdio` 和 `help serve` 打印参数。

## 审计页和图标

远程接法启动后：

- 审计页：`https://主机名/web/`（先用主人密码登录；展示待批准的破坏性命令、支持一键停止的运行中后台命令、`manage_plan` 活跃会话计划与关键结论、`session_memory` 会话内存占用摘要，以及最近 200 条工具调用记录）
- 图标：`https://主机名/icon.png`（还有 `/icon.svg`、`/favicon.png`）

MCP `initialize` 会带上 `title` 和 `icons`。网页版 Gemini 自定义应用目前多半仍显示默认图标；文件已经按协议挂上。

## 进程和端口

同一时间只跑一份 HTTP。再执行 `serve` 会打印已有 pid 和地址然后退出。

首选端口被别的程序占用时，会从该端口起往后找（最多 30 个），写入配置并打印换端口。若占用者就是自己这份进程，则不会再启一份。

`stop` 发 SIGTERM。Cloudflare 临时隧道随进程退出；Tailscale Funnel 是节点配置，下次 `serve` 会按新端口再开通。

## 排错

| 现象 | 处理 |
|---|---|
| Gemini 要填 Client ID / Secret | 动态注册失败。看日志 `POST /register`，确认服务在跑、隧道通、回调主机名被允许 |
| 授权页不知道填什么 | `gemini-hands password`，或启动日志 `Owner password:` /「主人密码:」 |
| 授权后 401 | 同一主机名下挂了第二个 Connector，或 trycloudflare 主机名已经变了 |
| 批准后 POST /token 返回 400 | 检查 OAuth 客户端凭据是否与已注册客户端一致（HTTP Basic 与表单字段均支持） |
| 命名隧道下 POST /mcp 返回 403 | 源站在回环地址，`Host` 却是公网主机名。把该根地址写入配置，或把隧道的 HTTP Host Header 设为 `127.0.0.1:<端口>` |
| 已连接但没有工具 | 在网页版 Gemini 的对话里显式选中这个已连接的应用 |
| `url` 只有 `http://127.0.0.1` | 远程接法还没启动，或还在申请隧道 |
| 一直卡在「正在开通 Tailscale Funnel…」 | Tailscale 正在后台等待首次网页授权确认：① 确认桌面托盘/菜单栏 Tailscale 客户端已登录；② 在 [管理后台 DNS](https://login.tailscale.com/admin/dns) 开启 **MagicDNS** 与 **HTTPS Certificates**；③ 在终端手动跑一次 `tailscale funnel --bg --yes 7676`（Windows PowerShell 可用 `& "C:\Program Files\Tailscale\tailscale.exe" funnel --bg --yes 7676`），把打印出的 `https://login.tailscale.com/f/funnel?node=…` 复制到浏览器点击 **Enable** 即可 |
| Tailscale Funnel 失败 | 已安装并登录？后台 Funnel / HTTPS 证书打开了？在 PATH 里？看 `~/.gemini-hands/tailscale.log` |
| 未找到 `tailscale` | Tailscale 模式需要安装 `tailscale`，装好后再 `serve` |
| trycloudflare 超时 | 看 `~/.gemini-hands/cloudflared.log`；网络要能连 Cloudflare |
| 改了配置但行为没变 | `gemini-hands stop && gemini-hands serve` |
| 端口被占 | 看启动日志换到的端口；或 `stop` 后再启动 |
| 破坏性命令被拒 | 沙箱是关的（`server_info` 为 `none`）。对话里确认后让模型带 `Confirm: true` 再调一次。Seatbelt 或 bubblewrap 开着时，本机模式不再询问；写到工作目录外会在命令自己的退出码里失败 |
| Linux 上 `sandbox` 为 `none` | 没有 `bwrap`，或探测失败（常见是用户命名空间被限制）。安装 bubblewrap，或继续用 Confirm 拦截。`--no-sandbox` 是故意关掉 |

```bash
gemini-hands doctor
curl -sS http://127.0.0.1:7676/healthz
curl -sS "$(gemini-hands url | sed 's|/mcp$||')/healthz"
```

## 环境变量

| 变量 | 含义 |
|---|---|
| `GEMINI_HANDS_HOME` | 配置目录，默认 `~/.gemini-hands` |
| `GEMINI_SPACE_HOME` | 同上（旧名） |
| `GEMINI_HANDS_LANG` | `zh` 或 `en`，覆盖配置里的语言 |
| `GEMINI_HANDS_NO_SANDBOX` | 设为 `1` 时关闭 Seatbelt / bubblewrap，改用 Confirm 拦截 |
| `GEMINI_HANDS_YOLO` | 设为 `1` 时显式开启 YOLO 模式（关闭 MCP 工具确认弹窗与命令审批拦截，保留 OS 沙箱与工作区限制） |
| `GEMINI_HANDS_SANDBOX_RO` | 额外只读放行给沙箱的宿主机路径（按路径分隔符拼接，等同 `--sandbox-ro`） |
| `GEMINI_HANDS_SANDBOX_HIDE_SECRETS` | 设为 `1` 时，在操作系统沙箱开启的前提下隐藏真实家目录并丢掉名字像密钥的环境变量（等同 `--sandbox-hide-secrets`）。默认关闭。Windows 上或沙箱关闭时无效。匹配规则和工作区例外见「命令沙箱」 |
| `GEMINI_HANDS_AUDIT_LOG` | 审计 JSONL 路径，或 `off` / `none` 关闭。默认 `~/.gemini-hands/audit.jsonl` |
| `GEMINI_HANDS_WORKSPACES` | 额外工作目录列表（路径分隔符分隔：Windows `;`，Unix `:`），覆盖配置里的 `workspaces` |
| `GEMINI_HANDS_NO_LOGIN_PATH` | 设为 `1` 时不为图形界面启动去探测 Unix 登录 shell 的 `PATH` |
| `GEMINI_HANDS_CLOUDFLARED` | 显式指定 `cloudflared` 二进制路径 |
| `GEMINI_HANDS_TUNNEL_PROTOCOL` | Cloudflare 隧道协议（`auto` / `http2` / `quic`） |
| `GEMINI_HANDS_TUNNEL_PROXY` | Cloudflare 隧道使用的代理 URL |
| `GEMINI_HANDS_BEARER_TOKEN` | 除 OAuth 外在 `/mcp` 上接受的静态 Bearer Token |
| `CLOUDFLARE_TUNNEL_TOKEN` | `serve` 时覆盖 Cloudflare 命名隧道 Token |

## 开发

```bash
go test ./...
make build
```

Go 模块 `github.com/luckfu/gemini-hands`，入口 `cmd/gemini-hands`。HTTP 使用官方 Go MCP SDK（`github.com/modelcontextprotocol/go-sdk`）的 Streamable HTTP 传输；终端设置界面使用 Bubble Tea 和 Lip Gloss 构建。

## 许可证

[MIT](LICENSE)
