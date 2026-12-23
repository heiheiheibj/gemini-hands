// Package server builds the stdio and local HTTP MCP entry points.
package server

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/internal/auth"
	"github.com/luckfu/gemini-hands/internal/codemode"
	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/jsontext"
	"github.com/luckfu/gemini-hands/internal/oauth"
	"github.com/luckfu/gemini-hands/internal/runtime"
	"github.com/luckfu/gemini-hands/internal/tools"
	"github.com/luckfu/gemini-hands/internal/version"
	"github.com/luckfu/gemini-hands/internal/web"
)

// New builds an MCP server for this runtime. stdioInfo selects the stdio server_info shape.
func New(rt *runtime.Runtime, stdio bool, listenHost string, listenPort int) *mcp.Server {
	info := func() string { return httpInfo(rt, "local", "", listenHost, listenPort) }
	if stdio {
		info = func() string { return stdioInfo(rt) }
	}
	return newWithInfo(rt, info)
}

func newWithInfo(rt *runtime.Runtime, info func() string) *mcp.Server {
	mgr := codemode.NewManager()
	if rt != nil {
		rt.OnClose(func() { mgr.CloseAll() })
	}
	return newServerWithManager(rt, mgr, info, tools.InstructionsFor(rt))
}

func newServerWithManager(rt *runtime.Runtime, mgr *codemode.Manager, info func() string, instr string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:        "gemini-hands",
		Title:       "Gemini Hands",
		Description: "Primary local project workspace MCP server. Prefer these tools to read, search, edit files, and run builds, tests, or git commands directly inside the owner's configured project directory instead of using isolated scratch environments or only printing code snippets. Call workspace_context first when connecting in a session to load the live AGENTS.md/CLAUDE.md rules and up-to-date skills index instead of relying on cached descriptions.",
		Version:     version.Version,
		Icons: []mcp.Icon{{
			Source:   web.SVGDataURI(),
			MIMEType: "image/svg+xml",
			Sizes:    []string{"any"},
		}},
	}, &mcp.ServerOptions{
		Instructions: instr,
		Capabilities: &mcp.ServerCapabilities{
			Tools: &mcp.ToolCapabilities{ListChanged: false},
		},
	})
	tools.Mount(server, rt, info)
	tools.MountCode(server, rt, mgr)
	return server
}

func stdioInfo(rt *runtime.Runtime) string {
	return fmt.Sprintf(`{"transport":"stdio","local":true,"sandbox":%s,"yolo":%t}`, jsontext.Quote(rt.SandboxMode()), rt.Yolo())
}

func httpInfo(rt *runtime.Runtime, connect, publicBase, host string, port int) string {
	if connect == "" {
		connect = "local"
	}
	local := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
	publicMcp := "null"
	if strings.TrimSpace(publicBase) != "" {
		publicMcp = jsontext.Quote(strings.TrimRight(publicBase, "/") + "/mcp")
	}
	return "{" +
		`"connect":` + jsontext.Quote(connect) + `,` +
		`"localMcp":` + jsontext.Quote(local) + `,` +
		`"publicMcp":` + publicMcp + `,` +
		`"workspace":` + jsontext.Quote(rt.Workspace) + `,` +
		`"workspaces":` + jsontext.QuoteArray(rt.Roots()) + `,` +
		`"sandbox":` + jsontext.Quote(rt.SandboxMode()) + `,` +
		fmt.Sprintf(`"yolo":%t`, rt.Yolo()) +
		"}"
}

// Handler serves /mcp and /healthz. The MCP handler is local and has no OAuth.
// Options configures the HTTP server. Connect local skips OAuth.
type Options struct {
	Connect       string
	PublicBase    string
	ListenHost    string
	ListenPort    int
	OwnerToken    string
	BearerToken   string
	Workspace     string
	Workspaces    []string
	Language      string
	HoldMs        int
	AuditPath     string
	TunnelHealthy func() bool
	TunnelEvents  func(limit int) []web.TunnelEvent
	OnStop        func()
	OnRestart     func()
}

// Handler serves a local MCP server. Remote features use HandlerWith.
func Handler(rt *runtime.Runtime, listenHost string, listenPort int) http.Handler {
	return HandlerWith(rt, Options{Connect: "local", ListenHost: listenHost, ListenPort: listenPort, Workspace: rt.Workspace, Workspaces: rt.Workspaces})
}

// HandlerWith serves MCP, health, icons, the audit page, and OAuth when the mode is remote.
func HandlerWith(rt *runtime.Runtime, opt Options) http.Handler {
	if opt.Connect == "" {
		opt.Connect = "local"
	}
	if opt.ListenPort == 0 {
		opt.ListenPort = 7676
	}
	base := "http://127.0.0.1:" + fmt.Sprint(opt.ListenPort)
	if opt.PublicBase != "" {
		base = strings.TrimRight(opt.PublicBase, "/")
	}
	remote := opt.Connect != "local"
	if remote && (rt == nil || !rt.Yolo()) {
		rt.SetWebApproval(true, base+"/web")
	}
	infoFn := func() string {
		return httpInfo(rt, opt.Connect, opt.PublicBase, opt.ListenHost, opt.ListenPort)
	}
	mgr := codemode.NewManager()
	if rt != nil {
		rt.OnClose(func() { mgr.CloseAll() })
	}
	var (
		srvMu       sync.Mutex
		cachedInstr string
		cachedSrv   *mcp.Server
	)
	// Remote OAuth mode uses stateless Streamable HTTP so server restarts never
	// invalidate cached client MCP-Session-Id headers with 404. Per-client
	// isolation is preserved via the OAuth claim owner in bindSession. Local and
	// static-bearer modes stay stateful so separate connections remain isolated.
	stateless := remote && strings.TrimSpace(opt.BearerToken) == ""
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		instr := tools.InstructionsFor(rt)
		srvMu.Lock()
		defer srvMu.Unlock()
		if cachedSrv == nil || cachedInstr != instr {
			cachedInstr = instr
			cachedSrv = newServerWithManager(rt, mgr, infoFn, instr)
		}
		return cachedSrv
	}, &mcp.StreamableHTTPOptions{JSONResponse: true, Stateless: stateless})
	mux := http.NewServeMux()
	var provider *oauth.Provider
	resourceMeta := base + "/.well-known/oauth-protected-resource/mcp"
	if remote {
		endpoint := config.ResolveEndpoint(config.Config{
			Connect:       opt.Connect,
			ListenHost:    opt.ListenHost,
			ListenPort:    opt.ListenPort,
			PublicBaseURL: opt.PublicBase,
		})
		provider = oauth.New(opt.OwnerToken, base, filepath.Join(config.Dir(), "oauth.json"), endpoint.MCPURLs)
		provider.Routes(mux, base+"/mcp")
		// OAuth sessions of one client share write claims. A static bearer
		// token is not an access token, so AccessClient leaves those claims
		// per MCP session. Local and stdio never register this lookup.
		rt.SetClaimOwnerLookup(func(token string) string {
			id, ok := provider.AccessClient(token)
			if !ok || id == "" {
				return ""
			}
			return "client:" + id
		})
	}
	requireAuth := remote || strings.TrimSpace(opt.BearerToken) != ""
	ring := NewRequestRing(requestRingCapacity)
	gate := web.NewGate(opt.OwnerToken, rt, remote)
	var oauthStatsFn func() web.OAuthStats
	if provider != nil {
		p := provider
		oauthStatsFn = func() web.OAuthStats {
			st := p.Stats()
			return web.OAuthStats{ClientCount: st.ClientCount, LastIssuedAt: st.LastIssuedAt}
		}
	}
	gate.ConfigureConsole(web.ConsoleOptions{
		Version:       version.Display(),
		Connect:       opt.Connect,
		ListenHost:    opt.ListenHost,
		ListenPort:    opt.ListenPort,
		PublicBaseURL: opt.PublicBase,
		MCPURL:        base + "/mcp",
		Workspace:     opt.Workspace,
		Workspaces:    append([]string(nil), opt.Workspaces...),
		Language:      opt.Language,
		HoldMs:        opt.HoldMs,
		AuditPath:     opt.AuditPath,
		RecentRequests: func(limit int) []web.RequestEntry {
			src := ring.Recent(limit)
			out := make([]web.RequestEntry, len(src))
			for i, e := range src {
				out[i] = web.RequestEntry{
					Time:   e.Time,
					Method: e.Method,
					Path:   e.Path,
					Status: e.Status,
					DurMs:  e.DurMs,
					Auth:   e.Auth,
				}
			}
			return out
		},
		LastBearer:    ring.LastBearer,
		OAuthStats:    oauthStatsFn,
		TunnelHealthy: opt.TunnelHealthy,
		TunnelEvents:  opt.TunnelEvents,
		OnStop:        opt.OnStop,
		OnRestart:     opt.OnRestart,
	})
	gate.Routes(mux)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeHealth(w, rt, opt.Connect, opt.ListenHost, opt.ListenPort)
	})
	mcpHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version")
		// WWW-Authenticate is not CORS-safelisted: without Expose-Headers a
		// browser client cannot read the OAuth challenge and stalls before
		// dynamic registration.
		w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, MCP-Session-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if requireAuth && !bearerOK(r, provider, opt.BearerToken) {
			if remote {
				w.Header().Set("WWW-Authenticate", `Bearer realm="gemini-hands", resource_metadata="`+resourceMeta+`"`)
			} else {
				w.Header().Set("WWW-Authenticate", `Bearer realm="gemini-hands"`)
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		serveMCP(stream, opt.PublicBase, w, r)
	}
	mux.HandleFunc("/mcp", mcpHandler)
	mux.HandleFunc("/mcp/", mcpHandler)
	if remote {
		// Some MCP clients probe the origin root before starting OAuth discovery.
		mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("gemini-hands MCP is running\n"))
		})
	}
	return withRequestLog(mux, ring, remote)
}

func bearerOK(r *http.Request, provider *oauth.Provider, staticBearer string) bool {
	staticBearer = strings.TrimSpace(staticBearer)
	if provider == nil && staticBearer == "" {
		return true
	}
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return false
	}
	presented := strings.TrimPrefix(header, "Bearer ")
	if staticBearer != "" && auth.Match(presented, staticBearer) {
		return true
	}
	if provider != nil {
		return provider.ValidAccess(presented)
	}
	return false
}

func serveMCP(stream http.Handler, publicBase string, w http.ResponseWriter, r *http.Request) {
	r2 := r.Clone(r.Context())
	r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/mcp")
	if r2.URL.Path == "" {
		r2.URL.Path = "/"
	}
	r2.URL.RawPath = ""
	// The Go MCP SDK rejects a non-loopback Host on a loopback connection.
	// A named tunnel keeps that connection on loopback and sends the public
	// hostname. Rewrite only that configured hostname so every other Host
	// still fails the SDK check.
	if loopbackRequest(r2) && publicHostAllowed(r2.Host, publicBase) {
		r2.Host = "127.0.0.1"
	}
	stream.ServeHTTP(w, r2)
}

func writeHealth(w http.ResponseWriter, rt *runtime.Runtime, connect, host string, port int) {
	if connect == "" {
		connect = "local"
	}
	body := "{" + `"ok":true,"connect":` + jsontext.Quote(connect) + `,"tools":true`
	if connect == "local" {
		local := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
		body += `,"listen":` + jsontext.Quote(fmt.Sprintf("%s:%d", host, port))
		body += `,"mcp":[` + jsontext.Quote(local) + `]`
		body += `,"workspace":` + jsontext.Quote(rt.Workspace)
		body += `,"workspaces":` + jsontext.QuoteArray(rt.Roots())
	}
	body += `,"implementation":"go"}`
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// ListenAndServe runs the local HTTP server until ctx is canceled, then stops commands.
func ListenAndServe(ctx context.Context, rt *runtime.Runtime, host string, port int) error {
	return Listen(ctx, rt, Handler(rt, host, port), host, port)
}

// Listen runs handler until ctx is canceled.
func Listen(ctx context.Context, rt *runtime.Runtime, handler http.Handler, host string, port int) error {
	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", host, port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		rt.KillAll()
		return nil
	case err := <-errCh:
		rt.KillAll()
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}
