<p align="center">
  <img src="docs/icon.svg" width="96" height="96" alt="Gemini Hands">
</p>

<h1 align="center">Gemini Hands <small>v1.6.1</small></h1>

<p align="center">
  <a href="./README.md">English</a> · <a href="./README.zh.md">简体中文</a>
</p>

<p align="center">
  A single-binary local MCP server that lets <strong>Gemini on the web</strong> and local MCP clients read/edit your chosen folders, search code, and run commands.
</p>

---

## What It Does

- **Read, edit, and search local files**: read/write/edit files, list directories, grep code, find files by name, and inspect code outlines.
- **Run local commands**: build projects, run tests, execute scripts, and manage background tasks.
- **Scoped and reviewable**:
  - Restricts access to the workspace directories you configure (main workspace + optional extra workspaces).
  - Automatically uses an OS sandbox on macOS (Seatbelt) and Linux (bubblewrap); on Windows or without a sandbox, destructive commands pause for your approval at `/web`.
- **Built-in web pages**:
  - `/web`: approve guarded commands
  - `/web/status`: live server status and network checks
  - `/web/config`: edit settings and workspaces in your browser
- **Cross-platform single binary**: runs on Windows, macOS, and Linux with no Python or Node runtime required.

---

## How to Use

<p align="center">
  <img src="docs/quickstart-flow.svg" alt="3-step quickstart flow" width="880" />
</p>

### Step 1: Get the binary

Download the binary for your OS from [GitHub Releases](https://github.com/heiheiheibj/gemini-hands/releases), or build from source (Go 1.25+):

```bash
git clone https://github.com/heiheiheibj/gemini-hands.git
cd gemini-hands
go build -o bin/gemini-hands ./cmd/gemini-hands
```

> On macOS, if Gatekeeper blocks the unsigned binary on first run, run `xattr -d com.apple.quarantine ./gemini-hands`.

### Step 2: Configure and start

Run:

```bash
gemini-hands serve
```

If no config exists yet, the interactive setup opens. You only need to pick two things:

1. **Connection mode** (**no custom domain required**):
   - **Tailscale (recommended, fixed URL)**: install and sign in to Tailscale, leave the public domain empty, and get a stable `https://<your-machine>.ts.net/mcp`.
   - **Cloudflare (no account needed to try)**: leave the public domain empty; `cloudflared` is downloaded automatically and creates a temporary URL (changes on restart).
   - **Local**: localhost only, no public tunnel.
2. **Workspace (`workspace`)**: absolute path to the folder Gemini may access (e.g. `~/my-project` or `D:\my-project`). Add extra folders anytime in `/web/config`.

Or initialize directly from the CLI:

```bash
gemini-hands init --connect tailscale --workspace ~/my-project
gemini-hands serve
```

### Step 3: Connect Gemini on the web

First note your **MCP URL** and **owner password**: `gemini-hands serve` prints both at startup, and you can retrieve them anytime with `gemini-hands url` (MCP URL) and `gemini-hands password` (owner password, copied to clipboard). The MCP URL looks like `https://your-machine.ts.net/mcp` (Tailscale) or `https://xxxx.trycloudflare.com/mcp` (Cloudflare) — it **must start with `https://` and end with `/mcp`**.

Then add the custom connector in Gemini on the web in three steps:

1. Open [https://gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors) (the "Connected apps" page) and click the **+ Custom** button at the top right:

   <p align="center"><img src="docs/connector-add-custom.png" alt="The + Custom button on the Connected apps page" width="680" /></p>

2. In the "Connect to MCP server" dialog, paste the `https://.../mcp` address from `gemini-hands url` into **MCP server URL**, then click **Next** (leave Client ID / Client Secret blank):

   <p align="center"><img src="docs/connector-mcp-url.png" alt="Connect to MCP server dialog with the MCP server URL field" width="520" /></p>

3. On the authorization page, paste your **owner password** to approve. Once connected, select this app in a Gemini chat to let it work with your local files.

<p align="center">
  <img src="docs/ui-config.svg" alt="Config page /web/config" width="430" />
  <img src="docs/ui-status.svg" alt="Status and diagnostics page /web/status" width="430" />
</p>

### Local MCP clients (stdio mode)

For Gemini Desktop or local CLI clients, no tunnel or config file is needed:

```json
{
  "mcpServers": {
    "gemini-hands": {
      "command": "gemini-hands",
      "args": ["stdio", "--workspace", "/abs/path/to/project"]
    }
  }
}
```

### Common commands & optional flags

```bash
gemini-hands serve                   # start server (tray and watchdog off by default)
gemini-hands stop                    # stop running HTTP server
gemini-hands url                     # print current MCP URL
gemini-hands password                # print and copy owner password
gemini-hands config show             # show current config
gemini-hands config set language=zh  # update a config field (language, workspace, port, etc.)
gemini-hands upgrade                 # check and update from GitHub
gemini-hands version                 # print version and build time
gemini-hands help serve              # list all serve flags
```

Optional features (**both off by default** and independent of each other):

- **Windows system tray**: pass `gemini-hands serve --tray` or set `GEMINI_HANDS_TRAY=1` (Windows only; safely ignored on Linux/macOS).
- **Tailscale Funnel watchdog**: pass `gemini-hands serve --watchdog` or set `GEMINI_HANDS_FUNNEL_WATCHDOG=1` (enabling `--tray` does not enable the watchdog).
- **Windows background launch**: use `scripts/start-bg.vbs` to start silently and `scripts/reload-bg.cmd` to restart.

> Upgrade note: `gemini-hands upgrade` verifies SHA-256 checksums when downloading from GitHub Releases (refusing installation on mismatch). If a checksum file is missing or a branch build is used, it prints a prominent `⚠` warning.

---

## Troubleshooting

### 1. Run built-in diagnostics

```bash
gemini-hands doctor --net
```

Checks config, local port, proxy settings, Tailscale/Cloudflare tunnel status, and connectivity to Google and GitHub.

### 2. Inspect status page and logs

- Open `http://127.0.0.1:7676/web/status` (or `<your-public-url>/web/status`) to view live status and run connectivity tests.
- Tail recent errors from the terminal:

```bash
gemini-hands logs --tail 30 --errors
gemini-hands logs --follow
```

### 3. Quick fixes

| Symptom | What to check |
| :--- | :--- |
| **Gemini on the web cannot connect / times out** | Run `gemini-hands doctor --net`. Verify Tailscale Funnel + HTTPS certs are enabled in the Tailscale admin console, or check that the Cloudflare tunnel is up. Behind a proxy, set `HTTPS_PROXY` or pass `serve --proxy`. |
| **Forgot owner password** | Run `gemini-hands password` to display and copy it. |
| **Port in use / server already running** | Run `gemini-hands stop`, then `gemini-hands serve` (or use `--port 7677`). |
| **Command paused for approval** | Open `/web`, sign in with the owner password, and approve. Use `--yolo` only if you want to skip command approval prompts (workspace bounds and OS sandbox still apply). |
| **Linux says sandbox unavailable** | Install `bubblewrap` (e.g. `sudo apt install bubblewrap`) to enable OS sandboxing; without it, the server safely falls back to command approval guards. |
| **macOS Gatekeeper blocks first launch** | Run `xattr -d com.apple.quarantine "$(command -v gemini-hands)"`. |

---

## License

MIT License
