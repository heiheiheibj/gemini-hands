<p align="center">
  <img src="docs/icon.svg" width="96" height="96" alt="Gemini Hands">
</p>

<h1 align="center">Gemini Hands <small>v1.6.1</small></h1>

<p align="center">
  <a href="./README.md">English</a> · <a href="./README.zh.md">简体中文</a>
</p>

<p align="center">
  一个单文件本地工具，让<strong>网页版 Gemini</strong> 和本机 MCP 客户端能直接读写你指定的文件夹、搜代码、跑命令。
</p>

---

## 能做什么

- **读写和搜索本地文件**：读/写/修改文件、列目录、全文搜索、按文件名查找、提取代码大纲。
- **在本机跑命令**：编译代码、跑测试、执行脚本、管理后台长任务。
- **范围可控、操作可审**：
  - 只允许访问你配置的工作目录（支持主目录 + 多个额外目录）。
  - macOS（Seatbelt）和 Linux（bubblewrap）自动开启系统沙箱；没有沙箱或 Windows 下，危险命令默认拦截，需要你在网页 `/web` 点批准。
- **自带网页管理页**：
  - `/web`：高危命令审批
  - `/web/status`：实时状态与网络连通性检测
  - `/web/config`：可视化修改配置和工作目录
- **全平台单文件**：Windows、macOS、Linux 均支持，无需装 Python/Node 运行时。

---

## 怎么用

<p align="center">
  <img src="docs/quickstart-flow.svg" alt="三步上手流程" width="880" />
</p>

### 第 1 步：获取程序

从 [GitHub Releases](https://github.com/heiheiheibj/gemini-hands/releases) 下载对应系统的单文件程序，或自行编译（需 Go 1.25+）：

```bash
git clone https://github.com/heiheiheibj/gemini-hands.git
cd gemini-hands
go build -o bin/gemini-hands ./cmd/gemini-hands
```

> Windows 上直接运行 `bin\gemini-hands.exe`；macOS 首次运行如遇系统拦截，执行 `xattr -d com.apple.quarantine ./gemini-hands`。

### 第 2 步：启动并配置

直接运行：

```bash
gemini-hands serve
```

首次运行没有配置时，会自动弹出配置界面，只要填两件事：

1. **怎么让网页版 Gemini 连进来**（**不需要自己买域名**）：
   - **Tailscale（推荐，固定地址）**：装好 Tailscale 客户端并登录，公网域名留空，自动生成 `https://你的电脑名.ts.net/mcp`。
   - **Cloudflare（免注册试玩）**：选 Cloudflare，公网域名留空，首次启动自动下载 `cloudflared` 并生成临时地址（重启会变）。
   - **Local**：仅本机使用，不暴露公网。
2. **工作目录（`workspace`）**：填入允许 Gemini 操作的文件夹绝对路径（如 `D:\my-project` 或 `~/projects`）。需要多个目录时，可在 `/web/config` 里补充额外目录。

也可以用命令行直接写入配置，不进界面：

```bash
gemini-hands init --connect tailscale --workspace ~/my-project
gemini-hands serve
```

### 第 3 步：接到 Gemini

先把 **MCP 地址** 和 **主人密码** 记下来：启动 `gemini-hands serve` 时终端会打印，之后随时可以用 `gemini-hands url`（查看 MCP 地址）和 `gemini-hands password`（查看并复制主人密码）再取一次。MCP 地址形如 `https://你的电脑名.ts.net/mcp`（Tailscale）或 `https://xxxx.trycloudflare.com/mcp`（Cloudflare），**必须以 `https://` 开头且以 `/mcp` 结尾**。

然后按下面三步把自定义连接器加到网页版 Gemini：

1. 浏览器打开 [https://gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors)（「关联应用」页），点右上角 **+ 自定义** 按钮：

   <p align="center"><img src="docs/connector-add-custom.png" alt="关联应用页右上角的 + 自定义按钮" width="680" /></p>

2. 在「连接到 MCP 服务器」弹窗的 **MCP 服务器网址** 里填入上面 `gemini-hands url` 得到的 `https://.../mcp` 地址，点「下一个」（Client ID / Client Secret 不用填，保持留空）：

   <p align="center"><img src="docs/connector-mcp-url.png" alt="连接到 MCP 服务器弹窗，填写 MCP 服务器网址" width="520" /></p>

3. 跳转到授权页后，粘贴**主人密码**批准即可。连上后，在 Gemini 对话里选中这个已连接的应用就能让它操作本地文件。

<p align="center">
  <img src="docs/ui-config.svg" alt="可视化配置页 /web/config" width="430" />
  <img src="docs/ui-status.svg" alt="状态与诊断页 /web/status" width="430" />
</p>

### 本机 MCP 客户端（stdio 模式）

如果你用的是 Gemini 桌面端 / CLI 等本机客户端，不需要配公网和隧道，直接在客户端配置里填：

```json
{
  "mcpServers": {
    "gemini-hands": {
      "command": "gemini-hands",
      "args": ["stdio", "--workspace", "/你的项目绝对路径"]
    }
  }
}
```

### 常用命令与可选开关

```bash
gemini-hands serve                 # 启动服务（默认不启托盘、不启看门狗）
gemini-hands stop                  # 停止正在运行的服务
gemini-hands url                   # 查看当前 MCP 地址
gemini-hands password              # 查看主人密码（自动复制）
gemini-hands config show           # 查看当前配置
gemini-hands config set language=zh  # 改配置项（如语言、目录、端口）
gemini-hands upgrade               # 检查并从 GitHub 更新到最新版
gemini-hands version               # 查看版本号与编译时间
gemini-hands help serve            # 查看 serve 全部启动参数
```

两个按需开启的可选功能（**默认均关闭**，互相独立）：

- **Windows 系统托盘图标**：加参数 `gemini-hands serve --tray` 或设置环境变量 `GEMINI_HANDS_TRAY=1`（仅 Windows 生效，Linux/macOS 上自动忽略）。
- **Tailscale Funnel 自动巡检看门狗**：加参数 `gemini-hands serve --watchdog` 或设置环境变量 `GEMINI_HANDS_FUNNEL_WATCHDOG=1`（开启 `--tray` 不会自动连带开启看门狗）。
- **Windows 后台无黑窗启动**：可使用仓库 `scripts/start-bg.vbs` 启动、`scripts/reload-bg.cmd` 重启。

> 在线升级说明：`gemini-hands upgrade` 从 GitHub Releases 下载时会自动校验 SHA-256（不匹配会拒绝安装）；若缺少校验和文件或走主分支预编译包下载，会打印 `⚠ 本次下载未做 SHA-256 校验` 提示。

---

## 出问题怎么查

遇到连不上、工具报错、配置不生效，按下面 3 步排查：

### 1. 先跑一键诊断

```bash
gemini-hands doctor --net
```

会依次检查配置文件、本机监听端口、系统代理、Tailscale / Cloudflare 隧道状态，以及到 Google / GitHub 的网络连通性，并直接给出下一步建议。

### 2. 看实时状态与请求日志

- 浏览器打开 `http://127.0.0.1:7676/web/status`（或你的公网域名 `/web/status`），查看服务健康状态、隧道状态和一键连通性测试。
- 终端实时看最近报错日志：

```bash
gemini-hands logs --tail 30 --errors
gemini-hands logs --follow
```

### 3. 常见问题速查

| 现象 | 排查与处理 |
| :--- | :--- |
| **网页版 Gemini 连不上 / 超时** | 先跑 `gemini-hands doctor --net`；确认 Tailscale 后台已开启 Funnel 和 HTTPS 证书，或 Cloudflare 隧道未中断；如在代理环境，检查 `HTTPS_PROXY` 或 `serve --proxy`。 |
| **忘记主人密码** | 终端运行 `gemini-hands password` 查看并自动复制。 |
| **提示端口被占用 / 已有实例在运行** | 先跑 `gemini-hands stop`，再 `gemini-hands serve`；或用 `--port 7677` 换端口。 |
| **命令被拦截，提示需要审批** | 打开 `/web` 页面输入主人密码后批准即可；如果确认环境安全且信任操作，启动时可加 `--yolo` 关闭命令审批（仍保留目录边界与系统沙箱）。 |
| **Linux 下提示没有沙箱** | 安装 `bubblewrap`（如 Ubuntu/Debian 执行 `sudo apt install bubblewrap`）即自动启用；不装也可正常使用，会自动降级为命令审批守卫。 |
| **macOS 首次运行被 Gatekeeper 拦住** | 执行 `xattr -d com.apple.quarantine "$(command -v gemini-hands)"`。 |

---

## 许可证

MIT License
