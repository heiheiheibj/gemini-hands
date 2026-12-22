<p align="center">
  <img src="docs/icon.svg" width="112" height="112" alt="Gemini Hands icon: a gold hand and spark on navy">
</p>

<h1 align="center">Gemini Hands</h1>

<p align="center">
  <a href="./README.md">English</a> · <a href="./README.zh.md">简体中文</a>
</p>

<p align="center">
  Local MCP hands for <strong>Gemini on the web</strong> and the Gemini app on this machine.<br>
  The server runs on your computer as a single Go binary. Gemini reads files, searches code, and runs commands through it.
</p>

<p align="center">
  <img src="docs/gemini-hands-demo-en.gif" alt="Gemini Hands: start the local server, connect MCP in Gemini, and operate local files from the web" width="800" />
</p>

<p align="center"><img src="docs/architecture.svg" alt="Gemini on the web reaches this computer over HTTPS. Gemini Hands listens locally and works with files and commands."></p>

- Listens on a local port. Gemini on the web arrives through **Tailscale Funnel**, a **Cloudflare** tunnel, or your own HTTPS reverse proxy
- Tool names and PascalCase arguments follow Antigravity / original agy (`Path`, `CommandLine`, `Confirm`)
- HTTP serves Streamable MCP (`/mcp`) plus OAuth; a local subprocess can use `stdio` with no config
- One HTTP process per machine. `run_command` uses an OS sandbox when this machine supports it (macOS Seatbelt or Linux bubblewrap). Without that sandbox, destructive commands are refused until you `Confirm`. Sessions claim write paths
- Context-lean workspace tooling with zero extra LLM keys: deterministic `code_outline` symbol maps, pure-Go Code Mode (`execute` with concurrent `await gather(...)` fan-out), and server-side `session_memory` (`mem.*`) + `manage_plan` checkpoints
- UI language defaults to **English**; switch to Chinese in the setup screen or with `language=zh`

## Contents

- [Requirements](#requirements)
- [Install](#install)
- [Five-minute start](#five-minute-start)
- [Connect Gemini on the web](#connect-gemini-on-the-web)
- [Four connection modes](#four-connection-modes)
- [Tailscale and cloudflared](#tailscale-and-cloudflared)
- [Commands](#commands)
- [Configuration](#configuration)
- [Tools](#tools)
- [Behavior](#behavior)
- [Local stdio](#local-stdio)
- [Audit page and icon](#audit-page-and-icon)
- [Process and ports](#process-and-ports)
- [Troubleshooting](#troubleshooting)
- [Environment](#environment)
- [Development](#development)
- [License](#license)

## Requirements

- Windows, macOS (Apple Silicon or Intel), or Linux
- A release binary from [GitHub Releases](https://github.com/luckfu/gemini-hands/releases) (or Go 1.25+ to build from source)
- Gemini on the web: an HTTPS hostname (Tailscale Funnel or Cloudflare is enough)
- Tailscale mode: signed-in Tailscale app, Funnel and HTTPS certificates enabled in the admin console
- Cloudflare mode: `cloudflared` (auto-downloaded with SHA256 verification on first start if not on `PATH`; no Cloudflare account needed for quick tunnels)

## Install

[GitHub Releases](https://github.com/luckfu/gemini-hands/releases) publishes single-file Go binaries on [releases/latest](https://github.com/luckfu/gemini-hands/releases/latest) with zero runtime dependencies.

| Machine | Release asset |
|---|---|
| Linux x86_64 | `gemini-hands-linux-x86_64` |
| Linux aarch64 | `gemini-hands-linux-aarch64` |
| macOS Apple Silicon | `gemini-hands-macos-arm64` |
| macOS Intel | `gemini-hands-macos-amd64` |
| Windows x86_64 | `gemini-hands-windows-x86_64.exe` |

Linux, Apple Silicon, and Intel Mac:

```bash
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) asset=gemini-hands-linux-x86_64 ;;
  Linux-aarch64) asset=gemini-hands-linux-aarch64 ;;
  Darwin-arm64) asset=gemini-hands-macos-arm64 ;;
  Darwin-x86_64) asset=gemini-hands-macos-amd64 ;;
  *) echo "No binary for $(uname -s) $(uname -m)." >&2; exit 1 ;;
esac
curl -fL -o gemini-hands "https://github.com/luckfu/gemini-hands/releases/latest/download/${asset}"
chmod +x gemini-hands
sudo mv gemini-hands /usr/local/bin/gemini-hands
gemini-hands serve
```

Windows x86_64:

```powershell
curl.exe -fL -o gemini-hands.exe "https://github.com/luckfu/gemini-hands/releases/latest/download/gemini-hands-windows-x86_64.exe"
.\gemini-hands.exe serve
```

Linux binaries are statically linked (`CGO_ENABLED=0`) and do not depend on the system glibc. macOS binaries are unsigned; if Gatekeeper blocks it, run `xattr -d com.apple.quarantine "$(command -v gemini-hands)"`. On Windows, `run_command` uses `cmd.exe /C`.

Build from source:

```bash
git clone https://github.com/luckfu/gemini-hands.git
cd gemini-hands
make build
./bin/gemini-hands serve
```

## Five-minute start

```bash
gemini-hands serve
```

If there is no config yet, the interactive terminal UI opens. Pick how Gemini should reach this machine, set a workspace, and choose **Save and start**.

Startup prints the MCP URL and the owner password. You can also check them later:

```bash
gemini-hands url         # https://…/mcp for Gemini on the web
gemini-hands password    # owner password; copied to the clipboard
```

Paste the URL into a custom Gemini connector. Leave Client ID / Secret empty. On the authorize page, paste the owner password.

Day to day:

```bash
gemini-hands serve      # start
gemini-hands stop       # stop
gemini-hands setup      # edit config
gemini-hands doctor     # check the tunnel
```

Language (English is the default):

```bash
gemini-hands config set language=zh    # 中文
gemini-hands config set language=en    # English
```

## Connect Gemini on the web

```mermaid
sequenceDiagram
    participant You
    participant Hands as Gemini Hands
    participant Gemini as Gemini on the web
    You->>Hands: serve (Funnel or Cloudflare)
    Hands-->>You: https://host/mcp + owner password
    You->>Gemini: Custom connector URL, empty client id/secret
    Gemini->>Hands: OAuth register + authorize
    You->>Hands: paste owner password
    Hands-->>Gemini: code + tokens
    Gemini->>Hands: MCP tools
```

1. The server must be running.
2. Open [gemini.google.com/customize/connectors](https://gemini.google.com/customize/connectors) → **+ Custom**.
3. MCP Server URL is the output of `gemini-hands url`, for example:

   ```text
   https://macbook-air.your-tailnet.ts.net/mcp
   https://xxxx.trycloudflare.com/mcp
   ```

4. Leave **Client ID** and **Client Secret** empty. Dynamic client registration accepts Gemini’s six `oauth-redirect*.googleusercontent.com` callbacks.
5. On the approve page, paste the owner password from the start log or `gemini-hands password`. It lives in `~/.gemini-hands/auth.json` as `ownerToken`. It is not your Google password.
6. After it connects, ordinary chat and Gemini Task can call tools.

Google binds a connector by **hostname**. Do not hang a second test connector on the same host or you will get 401s. Use another hostname for parallel tests (for example `*.ts.net` vs `*.trycloudflare.com`).

A trycloudflare hostname changes every start; update the connector. A Tailscale Funnel hostname or a Cloudflare Named Tunnel stays stable.

## Four connection modes

<p align="center"><img src="docs/modes.svg" alt="local, tailscale, cloudflare, and public connection modes"></p>

Gemini Hands always listens on this machine (`public` listens on `0.0.0.0`). Remote modes forward HTTPS to that port. Default port `7676`.

| Mode | `connect` | Gemini on the web | Who opens the tunnel |
|---|---|---|---|
| This machine only | `local` | cannot connect | none. Use `http://127.0.0.1:7676/mcp` or stdio |
| Tailscale Funnel | `tailscale` | `https://machine.ts.net/mcp` | `serve` runs `tailscale funnel --bg --yes <port>` |
| Cloudflare tunnel | `cloudflare` | `https://xxxx.trycloudflare.com/mcp` or your domain | `serve` runs `cloudflared` (quick or named tunnel) |
| Existing public HTTPS | `public` | your `https://domain/mcp` | your reverse proxy forwards 443 |

### local

For clients on this computer. No OAuth. Use it for the Gemini app, debugging, or `stdio`.

### tailscale

1. Install and sign in to the local Tailscale app ([downloads](https://tailscale.com/download)). Make sure the system tray / menu-bar icon shows **Connected** (not waiting on `Log in`).
2. In [Tailscale Admin → DNS](https://login.tailscale.com/admin/dns), turn on **MagicDNS** and **HTTPS Certificates**.
3. **First-time Funnel browser approval (why startup can wait at `Enabling Tailscale Funnel…`)**: Tailscale Funnel does not have a toggle on the DNS page—the first time Funnel is requested on your tailnet, `tailscale funnel` prints a one-time approval URL (`https://login.tailscale.com/f/funnel?node=...`) and **waits indefinitely until you open that link in your browser and click Enable** (which adds the `funnel` ACL policy automatically).
   - If `serve` (or **Save and start**) waits at `Enabling Tailscale Funnel…`, open the printed `https://login.tailscale.com/f/...` link—or run `tailscale funnel` once directly in a terminal to display and approve it:

     ```bash
     # macOS / Linux (or a new Windows terminal with tailscale on PATH):
     tailscale funnel --bg --yes 7676
     ```

     ```powershell
     # Windows PowerShell (works immediately even before PATH refreshes after install):
     & "C:\Program Files\Tailscale\tailscale.exe" funnel --bg --yes 7676
     ```

     Open the printed `https://login.tailscale.com/f/...` URL in your browser and click **Enable**. Once approved, `gemini-hands serve` proceeds immediately on this and all future starts.
4. Run `gemini-hands config set connect=tailscale` then `gemini-hands serve` (leave the URL empty; Funnel is enabled on start; if `tailscale` is missing, `serve` prints install notes and exits).
5. The hostname is `https://<machine>.<tailnet>.ts.net` and stays stable across restarts. *(If you prefer zero account setup and zero browser approval, choose `cloudflare` quick tunnel instead.)*

### cloudflare

`cloudflared` is resolved from `GEMINI_HANDS_CLOUDFLARED`, an optional bundled binary (`make build-bundled`), `~/.gemini-hands/bin/cloudflared`, `PATH`, or auto-downloaded (with SHA256 verification) on `serve`:

- **Quick Tunnel (`*.trycloudflare.com`, zero account)**:

  ```bash
  gemini-hands init --connect cloudflare
  gemini-hands serve
  ```

  `serve` prints the assigned public domain and `/mcp` URL on startup. Gemini on the web must use the hostname printed **this** start.

- **Named Tunnel with your own domain & token (fixed URL)**:

  1. Create a tunnel in Cloudflare Zero Trust (**Networks → Tunnels**) and configure a **Public Hostname** pointing to `http://127.0.0.1:7676`.
  2. Save the tunnel token (stored in `~/.gemini-hands/cloudflare.json` with `0600` permissions) and start:

     ```bash
     gemini-hands init --connect cloudflare --cf-token <CF_TUNNEL_TOKEN>
     # Or update anytime via:
     gemini-hands config set cf-token=<CF_TUNNEL_TOKEN> cf-protocol=http2 bearer-token=auto
     gemini-hands serve
     ```

- **Restricted networks & standard MCP clients**: `serve` supports `--protocol auto|http2|quic` (`GEMINI_HANDS_TUNNEL_PROTOCOL`), `--proxy <url>` (`GEMINI_HANDS_TUNNEL_PROXY` / `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY`), `--cf-token` (`CLOUDFLARE_TUNNEL_TOKEN`), and `--bearer-token <token|auto>` (`GEMINI_HANDS_BEARER_TOKEN`, constant-time Bearer auth accepted alongside OAuth 2.1). `init` and `config set` use `cf-protocol`, `cf-proxy`, `cf-token`, and `bearer-token`. Clear a saved token anytime with `gemini-hands config set cf-token=` to return to `trycloudflare`.
- **External daemon**: If you run `cloudflared` separately outside Gemini Hands, leave `--cf-token` unset and set `publicBaseUrl` to `https://space.your.domain` so `serve` does not start another `cloudflared`.

A Named Tunnel that forwards HTTPS to `http://127.0.0.1:7676` still sends the public hostname in `Host`. Because the server listens on loopback, the MCP SDK answers a non-loopback `Host` with HTTP 403 unless allowlisted. Putting the public origin in config allowlists that hostname and port 443 only; every other non-loopback `Host` is still rejected.

To leave the SDK check untouched, in Cloudflare Zero Trust edit the published application route, open Additional application settings → HTTP Settings, and set **HTTP Host Header** to `127.0.0.1:7676` (the origin port). Keep the public hostname and the origin service as they are.

### public

Nginx / Caddy / a cloud load balancer already terminates TLS. Gemini Hands listens on `0.0.0.0:<port>`. Config holds the HTTPS origin that already opens in a browser, without `/mcp`.

## Tailscale and cloudflared

Only Gemini on the web needs a tunnel. `stdio` / `connect=local` do not.

### Tailscale

| OS | Typical install |
|---|---|
| macOS | App from the site, or `brew install --cask tailscale` |
| Windows | Installer, or `winget install Tailscale.Tailscale` |
| Linux | Distro package from the site, or `curl -fsSL https://tailscale.com/install.sh \| sh` |

### cloudflared

| OS | Typical install |
|---|---|
| macOS | `brew install cloudflared` |
| Windows | `winget install Cloudflare.cloudflared`, or the `.msi` |
| Debian / Ubuntu | Cloudflare apt repo, or a `.deb` from GitHub Releases |
| Other Linux | Matching binary from GitHub Releases, on `PATH` |

Do not assume every machine has `brew`. `cloudflared --version` and `tailscale status` should work in a terminal (for Cloudflare mode, Gemini Hands can also auto-download `cloudflared` if it is not installed).

## Commands

```text
gemini-hands                 Open the UI. Create config if missing; start or edit if it exists
gemini-hands setup           Jump straight to the edit form
gemini-hands config          Show current config (same as config show)
gemini-hands config show
gemini-hands config path     Print ~/.gemini-hands/config.json
gemini-hands config set …    Change fields without rewriting everything
gemini-hands password        Print the owner password and copy it
gemini-hands url             Print the MCP URL for Gemini on the web
gemini-hands serve           Start HTTP. Opens the UI if config is missing
gemini-hands serve --setup   Edit config, then start
gemini-hands serve --stdio   Same as stdio
gemini-hands stop            Stop the running HTTP server
gemini-hands doctor          Check mode, URL, and tunnel
gemini-hands status          Same as doctor
gemini-hands stdio           Local subprocess; no config required
gemini-hands help            Long help, or `help stdio` / `help serve` / `help init`
gemini-hands version         Print the version
gemini-hands init            Write a full config from flags (needs --connect)
```

When `config.json` already exists, `gemini-hands serve` starts the server and skips the setup UI. A bare `gemini-hands` or `gemini-hands serve --setup` opens it.

`stdio` and `serve` also take `--workspace`, `--hold-ms`, `--audit-log` (or `--no-audit-log`), `--no-sandbox`, `--sandbox-ro`, `--sandbox-hide-secrets`, and `--yolo`. `serve` also takes `--port` and `--listen-host`. `gemini-hands stdio --help` and `gemini-hands serve --help` print those flags. `--no-sandbox` and `GEMINI_HANDS_NO_SANDBOX=1` turn the OS sandbox off and put the Confirm / Refuse guard back in charge. `--yolo` (or `GEMINI_HANDS_YOLO=1`) is opt-in and disables client `destructiveHint` prompts as well as local `Confirm` and remote `/web` approval guards while keeping the OS sandbox and workspace path confinement active. Note that MCP ToolAnnotations are advisory hints, so host clients or their cloud safety checks may still ask for one-off confirmation on individual high-impact calls (such as full-file overwrites). `--sandbox-hide-secrets` (or `GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1`) is also opt-in and off by default. While the OS sandbox is active it hides the real home from `run_command` and drops secret-like environment variables. It does nothing on Windows or when the sandbox is off. See Command sandbox.

```bash
gemini-hands setup
gemini-hands config set workspace ~/Documents/gemini-hands
gemini-hands config set connect=cloudflare
gemini-hands config set connect=tailscale
gemini-hands config set port=7676
gemini-hands config set public-url=https://space.example.com
gemini-hands config set workspace=~/project connect=local
gemini-hands config set language=zh
gemini-hands config set workspaces=D:\,G:\    # extra workspaces (comma-separated)
```

Extra workspaces can also be added with the repeatable `--workspace-extra <dir>` flag on `serve` / `stdio`, or the `GEMINI_HANDS_WORKSPACES` environment variable (`;` on Windows, `:` on Unix). The main directory stays `workspace`; extras have identical permissions (read, write, search, commands). A bare launch with no arguments starts the server directly when a config exists; use `gemini-hands setup` or `serve --setup` to edit config.

Keys for `config set`: `connect`, `port`, `workspace`, `public-url`, `listen-host`, `hold-ms`, `language`, `cf-token`, `cf-protocol`, `cf-proxy`, `bearer-token`. Switching `connect` clears the old public URL so Tailscale / Cloudflare can request a new one.

A running server does not pick up new config by itself:

```bash
gemini-hands stop
gemini-hands serve
```

One-shot write (replaces the whole file, does not merge):

```bash
gemini-hands init --connect cloudflare --port 7676 --workspace ~
gemini-hands init --connect public --public-url https://space.example.com --port 7676
```

## Configuration

Files live in `~/.gemini-hands/` (`GEMINI_HANDS_HOME` overrides). If only `~/.gemini-space` exists, the first start renames it.

| File | Contents |
|---|---|
| `config.json` | Mode, port, workspace, public URL, language |
| `auth.json` | Owner password `ownerToken` |
| `oauth.json` | Persisted OAuth clients and tokens (survives restarts, mode `0600`) |
| `cloudflare.json` | Optional Cloudflare Named Tunnel token, protocol, proxy, and Bearer token (`0600`) |
| `http.json` | Running HTTP process (written on start, removed on exit) |
| `cloudflared.log` | Cloudflare tunnel log |
| `tailscale.log` | Funnel log |
| `audit.jsonl` | JSONL tool audit, mode `0600`. At 5 MiB it rotates to `audit.jsonl.1`. On by default |

| Field | Meaning | Default |
|---|---|---|
| `connect` | `local` / `tailscale` / `cloudflare` / `public` | required |
| `listenPort` | Local port | `7676` |
| `listenHost` | Usually omit. `public` defaults to `0.0.0.0`, others `127.0.0.1` | `null` |
| `publicBaseUrl` | HTTPS origin, no `/mcp`. Tailscale / Cloudflare may be empty | `null` |
| `workspace` | Main workspace (also the `run_command` start directory and skills index base) | home |
| `workspaces` | Extra workspace directories, equal read/write peers of `workspace`; omit for old configs | `[]` |
| `holdMs` | How long to wait before returning a task id | `45000` (500–55000) |
| `language` | `zh` or `en` for UI and terminal copy | `en` |

The setup screen (`gemini-hands` / `setup`) can change mode, port, workspace, a fixed HTTPS origin, and **中文 / English**. The home screen shows the owner password. `serve` prints it every start.

## Tools

Arguments are PascalCase. Paths must be absolute. There is no separate “open workspace” step.

On initialize, the server adds a short index to `instructions` (refreshed dynamically for new sessions): the workspace root, `AGENTS.md` and `CLAUDE.md` when they exist, and each skill in `.agents/skills/*/SKILL.md` as `name — description — path`. Because MCP clients like Gemini cache `initialize` instructions and tool descriptions across edits, call `workspace_context` first when connecting in a session to get the live `AGENTS.md` / `CLAUDE.md` contents and current skills index. `SKILL.md` bodies are left for `read_file`. If only the skill index is needed, call `list_skills`.

| Tool | What it does |
|---|---|
| `read_file` | Read text (with 1-based line numbers, max 800 lines / 46080 bytes) or inline PNG/JPEG/GIF/WebP images up to 5 MB. A truncated reply names the next `ByteOffset` and, when the line window was also cut, the next `StartLine` |
| `write_file` | Create or overwrite a regular file inside `workspace`. Existing files need `Overwrite` or `Append` |
| `edit_file` | Replace exact `Target` with `Replacement` (requires unique match unless `ReplaceAll: true`) |
| `list_dir` | List a directory |
| `grep_search` | Search file contents; regex and case-insensitive flags |
| `find_by_name` | Glob filenames, e.g. `*.go` |
| `code_outline` | Deterministic structural outline (Go AST + Python, TS/JS, Rust, C/C++/Java/Kotlin/C#/Swift, Ruby, PHP, Shell, and Markdown headings with line ranges) for a file or directory without reading whole files (`MaxDepth`, `MaxFiles`, `IncludePrivate`) |
| `run_command` | Run zsh (falls back to `/bin/sh`) in the workspace, inside the OS sandbox when it is active. On Windows, uses `cmd.exe /C` with no sandbox. Non-daemons wait; timeout returns a task id |
| `manage_task` | `list` / `status` / `send_input` / `kill` background commands |
| `execute` | Code Mode snippet calling `await tools.*`, `await gather([...])` (up to 8 parallel tool calls per script), and `mem.set` / `mem.get` / `mem.has` / `mem.delete` / `mem.keys` / `mem.clear` (session scratchpad) in an isolated pure-Go worker |
| `poll_execution` | Wait on a running `execute` |
| `cancel_execution` | Cancel `execute` |
| `session_memory` | `get` / `set` / `delete` / `list` / `clear` server-side in-memory scratchpad (`Key`, `Value`; JSON or plain text, up to 64 keys / 256 KB per entry / 2 MB total per scope), shared with `mem.*` in `execute` |
| `manage_plan` | `set` / `get` / `clear` a session-scoped checklist (`Goal`, `Steps` with `pending`/`in_progress`/`done`/`skipped`/`failed`, and durable `Findings`, up to 25 each), rendered live on `/web` |
| `workspace_context` | Return live workspace root, inlined `AGENTS.md` / `CLAUDE.md` contents (up to 16 KB each, with `truncated`), and the up-to-date `.agents/skills/*/SKILL.md` index (without skill bodies) as JSON within 56 KB. Call first on session connect instead of relying on cached instructions |
| `list_skills` | Return the workspace skill index as JSON: each `.agents/skills/*/SKILL.md` name, one-line description, and absolute path, plus `AGENTS.md` / `CLAUDE.md` when present. File bodies are not included. The JSON stays within 56 KB; skills that do not fit move into `omitted` |
| `server_info` | Current mode and MCP URLs, plus `sandbox` (`seatbelt`, `bwrap`, or `none`). Does not read files |

Common `run_command` fields: `CommandLine`, `toolSummary`, `WaitMsBeforeAsync`, `IsDaemon`, `Confirm`.

No web search, browser, cron, or sub-agent swarm. Those are out of scope.

## Behavior

**Workspace.** `workspace` (home by default) is both the starting directory for `run_command` and the directory allowlist for all file and search tools. Paths outside `workspace` (including symlinks pointing outside) and sensitive credential directories (`~/.gemini-hands`, `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.kube`, `~/.docker`, `~/.gemini`, `~/.config/gh`, `~/.config/gcloud`) are denied for file tools. When `sandbox` is `none` (Seatbelt or bubblewrap unavailable, nested sandbox, or `--no-sandbox` / `GEMINI_HANDS_NO_SANDBOX=1`), `run_command` also refuses those paths when a command names them. With the sandbox on, `run_command` runs with a writable virtual `$HOME` and can read `~/.ssh/config` and `known_hosts` only; SSH private keys and other credential/personal paths stay blocked. See Command sandbox.

**Initialize index.** MCP `initialize` sends `instructions` that start with the tool guide, then `Workspace root:`, then `AGENTS.md` and `CLAUDE.md` when those files sit at the workspace root. Each convention line includes the absolute path and says to read the file before acting. Skills are indexed only from `<workspace>/.agents/skills/*/SKILL.md`. `.claude/skills`, `.opencode/skills`, and a top-level `skills/` directory are ignored. Each skill is one line, `name — description — path`, from YAML frontmatter. That frontmatter is untrusted: `name` and `description` are sanitized and length-limited, and file bodies are not copied into the instructions. Read a file later with `read_file`. The index is refreshed dynamically for new sessions whenever a convention file or `SKILL.md` mtime changes, so ordinary tool calls do not walk the skills directory again. The instruction text stays within 8 KB. The workspace root and convention files come first. If every skill does not fit, the text keeps the earliest names and ends with `… and M more skills, call list_skills`. `workspace_context` returns live `AGENTS.md` / `CLAUDE.md` contents (up to 16 KB per file) plus the current skills index within 56 KB JSON so clients with cached `initialize` metadata can load fresh project rules in one call; `list_skills` returns the body-free JSON index, at most 200 skills, and keeps that JSON within 56 KB by counting any overflow in `omitted`.

**Waiting.** Non-daemon commands wait on the server up to `holdMs` (45s default). After that you get a task id; poll with `manage_task` + `Action=status` + `TaskId`.

**Session isolation.** A Gemini session that wrote a path claims it. Another session cannot write that path or a child of it. Over OAuth, sessions of the same client share their claims: Gemini opens a new MCP session for each batch of tool calls and leaves the old ones open, so per-session claims would block its own later edits. Two conversations under the same Gemini account can therefore write the same files. Without OAuth (local connections or stdio), claims stay per MCP session. `session_memory` (`mem.*`), `manage_plan`, and Code Mode execution handles (`poll_execution` / `cancel_execution`) follow this exact same scope—persisting across MCP session batches for the same OAuth client while staying isolated per MCP session on local HTTP or `stdio`—and expire after 2 hours of session inactivity.

**Command sandbox.** On macOS, `run_command` is wrapped in Seatbelt (`sandbox-exec`) after a short probe confirms it can apply policies (so running inside an already-sandboxed desktop app automatically falls back to `sandbox: none` instead of failing with `sandbox_apply: Operation not permitted`). On Linux, it is wrapped in bubblewrap when `bwrap` is on `PATH` and a short probe succeeds. `server_info` then reports `sandbox` as `seatbelt`, `bwrap`, or `none`. The sandbox is not a closed container:

- **Workspace & virtual `$HOME`.** The workspace and an isolated per-server virtual `$HOME` (with `XDG_*`, `GOCACHE`, npm/uv cache dirs redirected inside, plus harmless git/ssh-client configs copied at startup and cleaned on exit) are writable. Existing host toolchain dirs (`~/go`, `~/.cargo`, `~/.rustup`) remain readable unless `--sandbox-hide-secrets` is on. On Linux, `/tmp` is also a fresh isolated tmpfs (`TMPDIR=/tmp`).
- **Linux (`bwrap`).** Bind-mounts `/` read-only (`--ro-bind / /`) with open network (`--unshare-net` is omitted), binds the writable virtual `$HOME`, and masks sensitive credential directories (including `~/.ssh`), personal folders (`~/Documents`, `~/Desktop`, `~/Downloads`, unless the workspace sits inside them), shell histories, and the audit log. Safe SSH client metadata (`~/.ssh/config`, `known_hosts`, `known_hosts2`) and user `--sandbox-ro` paths stay bind-mounted read-only so `ssh` host aliases and SSH agent forwarding work while SSH private keys remain unreadable.
- **WSL.** Only when the host is WSL, bubblewrap inserts extra arguments before the workspace bind. It mounts a tmpfs on `/mnt` and passes `--unsetenv WSL_INTEROP`. If `/mnt/wsl/resolv.conf` exists, that file is bind-mounted read-only so DNS keeps working when `/etc/resolv.conf` points there. If `/run/WSL` is a directory, it is covered with a tmpfs. The `/mnt` tmpfs hides the Windows drives, and clearing `WSL_INTEROP` plus covering `/run/WSL` blocks Windows interop, so a sandboxed command cannot launch a Windows `.exe`. The workspace bind comes after the `/mnt` tmpfs, so a workspace under `/mnt` (for example `/mnt/c/...`) stays usable. Plain Linux does not add these arguments.
- **macOS (`seatbelt`).** Denies writes outside the workspace, virtual `$HOME` (except its `.ssh`), and temporary dirs, and denies read/write of credential roots (including `~/.ssh`), personal folders (`~/Documents`, `~/Desktop`, `~/Downloads`, unless inside workspace), shell histories, and audit logs. Safe `~/.ssh/config` / `known_hosts` literals and `--sandbox-ro` subpaths stay readable (read-only), keeping SSH private keys blocked.
- **Opt-in home and secret environment (`--sandbox-hide-secrets`, `GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1`).** Off unless you pass the flag or set the variable to `1`. It applies only while the OS sandbox is active (Linux bubblewrap or macOS Seatbelt). On Windows, and whenever the sandbox is off (`--no-sandbox`, `GEMINI_HANDS_NO_SANDBOX=1`, or Seatbelt/bubblewrap unavailable), the flag and the variable are accepted and do nothing. While it is on, `run_command` cannot read the rest of the real home, including files that are not already on the credential denylist such as tokens under `~/.config`. Bubblewrap mounts a tmpfs on the home directory before the workspace bind. On WSL, a home that already lives under `/mnt` is covered by that `/mnt` tmpfs instead of a second mount. Seatbelt denies read and write of the home directory, then allows the workspace again. A project directory inside the home stays readable and writable. If the workspace *is* the home (this is the default) or the workspace contains the home, the home is not covered, because covering it would hide the workspace. The virtual `$HOME`, the git and SSH client files copied into it, the read-only host files `~/.ssh/config`, `known_hosts`, and `known_hosts2`, and every `--sandbox-ro` / `GEMINI_HANDS_SANDBOX_RO` path stay available. SSH private keys stay unreadable. Host toolchain directories under the home (`~/go`, `~/.cargo`, `~/.rustup`) are no longer filled in automatically; pass `--sandbox-ro` if a command still needs one. A `--sandbox-ro` path that is the home, or a parent of the home, wins and that tree is readable again. The same mode drops inherited environment variables whose names look like secrets. Names are compared case-insensitively and split on `_`. A variable is dropped when any segment is or ends with `SECRET`, `SECRETS`, `TOKEN`, `TOKENS`, `PASSWORD`, `PASSWD`, `APIKEY`, `APIKEYS`, `CREDENTIAL`, or `CREDENTIALS` (so `MYSECRET` is dropped and `TOKENIZERS` is not), when a segment is exactly `PASS` or `PWD` (`PWD` and `OLDPWD` themselves are kept), or when two neighboring segments are `API`+`KEY`/`KEYS`, `ACCESS`+`KEY`/`KEYS`, `PRIVATE`+`KEY`/`KEYS`, `ACCESS`/`SESSION`/`AUTH`+`TOKEN`/`TOKENS`, or `CLIENT`+`SECRET`/`SECRETS`. Dropped examples include `OPENAI_API_KEY`, `AWS_SECRET_ACCESS_KEY`, `AWS_ACCESS_KEY_ID`, `AWS_SESSION_TOKEN`, `GITHUB_TOKEN`, and `DATABASE_PASSWORD`. Kept examples include `PATH`, `HOME`, `USER`, `SHELL`, `TERM`, `LANG`, `SSH_AUTH_SOCK`, `GOPATH`, and `TOKENIZERS_PARALLELISM`. Values are not inspected, so a password stored under a neutral name is kept. Variables the sandbox itself sets (`HOME`, `PWD`, `PATH`, Linux `TMPDIR`, and the virtual `XDG_*` directories) are still set.
- **Fallback.** Windows and hosts where Seatbelt (including nested macOS sandboxes) or bubblewrap cannot run report `sandbox: none` and enforce the static `Confirm` guard. `--sandbox-hide-secrets` is accepted there and does not change command behavior. Pass `--sandbox-ro <path>` (repeatable) or set `GEMINI_HANDS_SANDBOX_RO` when a tool needs extra read-only host config access.

While the sandbox is active, local and stdio mode do not ask for `Confirm` before a destructive command. The command is attempted; only the OS restrictions above apply. Remote HTTP mode still waits for **Approve once** on `/web`, then `Confirm: true`, even when the sandbox is on. `--no-sandbox` or `GEMINI_HANDS_NO_SANDBOX=1` forces `sandbox: none`.

If the server process itself only has the system `PATH` (`/usr/bin`, `/bin`, `/usr/sbin`, `/sbin`), which is common for a GUI launcher, commands also inherit directories from the user's login shell. `GEMINI_HANDS_NO_LOGIN_PATH=1` skips that probe.

**Destructive commands.** This guard runs when `sandbox` is `none`. `rm -rf` aimed at `/`, `/*`, `~`, `*`, recursive `chmod`/`chown`/`find -delete` on root or home, `mkfs` / `shutdown` / `reboot` / `dd`, and destructive `git` (`reset --hard`, `clean -f`, `push --force`) are refused. In remote mode, the owner must click **Approve once** on `/web` before retrying with `Confirm: true`; in local / stdio mode, retry with `Confirm: true` after chat confirmation. `Confirm` is not a way to leave the sandbox.

**Audit log.** Tool calls are appended to `~/.gemini-hands/audit.jsonl` (override with `--audit-log` or `GEMINI_HANDS_AUDIT_LOG`; `off` / `none` or `--no-audit-log` disables it). Each line is JSON with `ts`, `session`, `tool`, `args`, `output`, and `isError`. The file is mode `0600`. At 5 MiB it is renamed to `audit.jsonl.1` and a new file starts. Arguments are clipped to 500 characters and output to 1500. The in-memory audit page still keeps the latest 200 calls.

**Code outline.** `code_outline` maps out files or directory trees deterministically with zero external LLM calls so Gemini can locate symbols and line spans before reading whole files. Go files are parsed with `go/parser` AST (package name, types/structs/interfaces, and function/method signatures with `Lstart-Lend` ranges, falling back to a line scanner on syntax errors); Python, TypeScript/JavaScript, Rust, C/C++/Java/Kotlin/C#/Swift, Ruby, PHP, Shell, and Markdown headings (skipping fenced code blocks) are extracted deterministically. Single-file calls include unexported/private symbols by default (`IncludePrivate: true`), while directory walks default to exported/public symbols (`IncludePrivate: false`, `MaxDepth` default 4 / max 10, `MaxFiles` default 80 / max 300, skipping `.git`, `node_modules`, `vendor`, `dist`, `build`, `target`, `.next`, `.venv`, and `__pycache__`, up to 2 MiB per file) and respect workspace and sensitive-path boundaries.

**Session memory and plans.** `session_memory` (and `mem.*` inside `execute`) gives each session scope an in-memory server-side scratchpad (up to 64 keys, 256 KB per value, 2 MB total; valid JSON is stored natively so `mem.get` preserves numbers, booleans, lists, and dict key order) so large intermediate scan results can stay on the server while only concise summaries enter chat context. `manage_plan` stores a staged checklist (`Goal`, up to 25 `Steps` with `pending` / `in_progress` / `done` / `skipped` / `failed` and optional `Note`, plus up to 25 durable `Findings`) to anchor multi-step investigations across long chats. Both live purely in server memory without touching workspace files and appear live on `/web`.

**Output caps.** A single tool reply is cut at 64 KB, with a note to narrow the query. `workspace_context` and `list_skills` JSON are cut earlier, at 56 KB (and `workspace_context` inlines each convention file up to 16 KB). `code_outline` caps output at 48 KB and reports how many matched files were omitted. Code Mode keeps logs within 8 KB, a completed `result` within 24 KB, and an `error` within 4 KB. A cut result sets `truncated` and `truncation_note`; cut logs set `logs_truncated`.

**Code Mode.** Use `execute` to inspect or touch many files from one isolated worker calling `tools.*` (`read_file`, `write_file`, `edit_file`, `run_command`, `manage_task`, `list_dir`, `grep_search`, `find_by_name`, `code_outline`, `session_memory`, `manage_plan`). Each `await tools.*` returns `{"text": str, "isError": bool}`. Up to 6 `execute` workers can run concurrently server-wide; each execution allows at most 64 tool calls, up to 8 concurrent in-flight tool calls via `await gather(...)`, up to 256 `mem.*` scratchpad operations, and a 120s timeout; `import`, private attributes, and `Confirm: true` are blocked. `await gather([c1, c2, ...])` (or `await gather(c1, c2, return_exceptions=True, max_concurrency=4)`) fans out `tools.*` and `sleep` calls in parallel over a multiplexed IPC pipe, while user-defined `async def` coroutines run sequentially on the interpreter to stay race-free. The built-in `mem` module (`mem.set(key, val)`, `mem.get(key, default=None)`, `mem.has(key)`, `mem.delete(key)`, `mem.keys()`, `mem.clear()`) reads and writes the session's server-side scratchpad without consuming the 64 tool-call budget. The worker is an embedded pure-Go interpreter (keeping release builds at `CGO_ENABLED=0` with no CPython dependency). It accepts the worker's safe builtins, comprehensions, `for`, `try`, f-strings, `def` / `async def`, `await tools.*`, `await gather(...)`, and `mem.*`. `class`, `with`, `match`, `yield`, walrus assignments, and decorators are rejected. `re` is Go's RE2 engine, so backreferences and look-around are not available. A background task that finishes between calls is returned as its own text block, separate from the tool's JSON or file text, so the payload stays valid.

**OAuth.** `local` and `stdio` do not require OAuth. Remote modes enable dynamic client registration for Gemini’s Google redirect hosts and persist clients/tokens in `oauth.json` (`0600`). The owner password is only for the approve page.

## Local stdio

For the Gemini app or an editor as a subprocess. No port, no config required:

```bash
gemini-hands stdio
```

Protocol on stdout, human logs on stderr. If a config exists, `workspace` and `holdMs` are reused. Stderr also prints the workspace, the sandbox mode, the audit log path, and a ready-to-copy `mcpServers` JSON block. HTTP startup prints the same block with the MCP URL. `gemini-hands help` prints the long command list; `help stdio` and `help serve` print flags.

## Audit page and icon

After a remote start:

- Audit: `https://hostname/web/` (owner password first; shows pending destructive command approvals, running background commands with stop buttons, active `manage_plan` checklists and findings, `session_memory` scratchpad summaries, and the latest 200 tool calls)
- Icon: `https://hostname/icon.png` (also `/icon.svg`, `/favicon.png`)

MCP `initialize` sends `title` and `icons`. Gemini’s custom-app UI may still show a default glyph; the files are served.

## Process and ports

Only one HTTP listener. A second `serve` prints the live pid and URLs and exits.

If the preferred port is taken by something else, the next 30 ports are tried and the config is updated (`7676 is in use; using 7677 instead`). If the occupant is this same Gemini Hands process, it will not start a second copy.

`stop` sends SIGTERM. A Cloudflare quick tunnel dies with the process. Tailscale Funnel is node config and may still point at the old port until the next `serve`.

## Troubleshooting

| Symptom | What to do |
|---|---|
| Gemini asks for Client ID / Secret | Dynamic registration failed. Check `POST /register` in the server log, that the process is up, and that the tunnel hostname is allowed |
| Authorize page: what to paste? | `gemini-hands password`, or the `Owner password:` line from `serve` |
| 401 after approve | A second connector on the same hostname, or a trycloudflare host that already rotated |
| POST /token is 400 after the password | Check that the OAuth client credentials match the registered client (both HTTP Basic and form-body client credentials are accepted) |
| POST /mcp is 403 through a named tunnel | The origin is loopback and `Host` is the public name. Set that origin in config, or set the tunnel HTTP Host Header to `127.0.0.1:<port>` |
| Connected, but no tools | In Gemini Web, select this connected app in the chat |
| `url` is only `http://127.0.0.1` | Remote mode has not started, or the tunnel is still coming up |
| Stuck at `Enabling Tailscale Funnel…` | Tailscale is waiting for first-time browser approval: (1) confirm the local Tailscale tray/menu-bar app is signed in; (2) enable **MagicDNS** and **HTTPS Certificates** in [Admin → DNS](https://login.tailscale.com/admin/dns); (3) run `tailscale funnel --bg --yes 7676` (Windows PowerShell: `& "C:\Program Files\Tailscale\tailscale.exe" funnel --bg --yes 7676`), open the printed `https://login.tailscale.com/f/funnel?node=…` URL in your browser, and click **Enable** |
| Tailscale Funnel failed | Installed and signed in? Funnel / HTTPS certs on? On `PATH`? See `~/.gemini-hands/tailscale.log` |
| `tailscale` not found | Tailscale mode needs the `tailscale` binary. Install it, then `serve` again |
| trycloudflare timed out | `~/.gemini-hands/cloudflared.log`; the network must reach Cloudflare |
| Config changed but behavior did not | `gemini-hands stop && gemini-hands serve` |
| Port in use | Use the port printed at start, or `stop` then start |
| Destructive command refused | Sandbox is off (`server_info` says `none`). Confirm in the chat, then retry with `Confirm: true`. With Seatbelt or bubblewrap active, local mode does not ask; a write outside the workspace fails in the command itself |
| `sandbox` is `none` on Linux | `bwrap` is missing or the probe failed (often a user-namespace restriction). Install bubblewrap, or keep the Confirm guard. `--no-sandbox` forces this on purpose |

```bash
gemini-hands doctor
curl -sS http://127.0.0.1:7676/healthz
curl -sS "$(gemini-hands url | sed 's|/mcp$||')/healthz"
```

## Environment

| Variable | Meaning |
|---|---|
| `GEMINI_HANDS_HOME` | Config directory, default `~/.gemini-hands` |
| `GEMINI_SPACE_HOME` | Same (old name) |
| `GEMINI_HANDS_LANG` | `zh` or `en`, overrides `language` in config |
| `GEMINI_HANDS_NO_SANDBOX` | `1` disables Seatbelt / bubblewrap and uses the Confirm guard |
| `GEMINI_HANDS_YOLO` | `1` opts into YOLO mode (disables MCP confirmation prompts and command approval guards; keeps OS sandbox and workspace limits) |
| `GEMINI_HANDS_SANDBOX_RO` | Extra read-only host paths for sandbox (path-list separated, same as `--sandbox-ro`) |
| `GEMINI_HANDS_SANDBOX_HIDE_SECRETS` | `1` opts in, while the OS sandbox is active, to hiding the real home and dropping secret-like environment variables (same as `--sandbox-hide-secrets`). Off by default. No effect on Windows or when the sandbox is off. See Command sandbox for the name rule and the workspace exception |
| `GEMINI_HANDS_AUDIT_LOG` | Audit JSONL path, or `off` / `none` to disable. Default `~/.gemini-hands/audit.jsonl` |
| `GEMINI_HANDS_WORKSPACES` | Extra workspace directories (path-list separated: `;` on Windows, `:` on Unix), overrides `workspaces` in config |
| `GEMINI_HANDS_NO_LOGIN_PATH` | `1` skips probing the Unix login shell `PATH` for GUI launches |
| `GEMINI_HANDS_CLOUDFLARED` | Explicit path to the `cloudflared` binary |
| `GEMINI_HANDS_TUNNEL_PROTOCOL` | Cloudflare tunnel protocol (`auto`, `http2`, `quic`) |
| `GEMINI_HANDS_TUNNEL_PROXY` | Proxy URL for Cloudflare tunnel traffic |
| `GEMINI_HANDS_BEARER_TOKEN` | Static Bearer token accepted on `/mcp` alongside OAuth |
| `CLOUDFLARE_TUNNEL_TOKEN` | Cloudflare Named Tunnel token override for `serve` |

## Development

```bash
go test ./...
make build
```

Module `github.com/luckfu/gemini-hands`, entry `cmd/gemini-hands`. HTTP uses the official Go MCP SDK (`github.com/modelcontextprotocol/go-sdk`) Streamable HTTP transport, and the setup TUI is built with Bubble Tea and Lip Gloss.

## License

[MIT](LICENSE)
