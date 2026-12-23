package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/internal/codemode"
	"github.com/luckfu/gemini-hands/internal/runtime"
	"github.com/luckfu/gemini-hands/internal/tools"
)

func TestMain(m *testing.M) {
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	os.Exit(m.Run())
}

func TestHealthzAndInstructions(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	handler := Handler(rt, "127.0.0.1", 7676)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["connect"] != "local" || body["implementation"] != "go" {
		t.Fatalf("health: %s", rec.Body.Bytes())
	}
	if body["workspace"] != root {
		t.Fatalf("workspace %v", body["workspace"])
	}
	public := httptest.NewRecorder()
	HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example.com", ListenHost: "0.0.0.0", ListenPort: 7676}).ServeHTTP(public, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var open map[string]any
	if err := json.Unmarshal(public.Body.Bytes(), &open); err != nil {
		t.Fatal(err)
	}
	if _, ok := open["workspace"]; ok {
		t.Fatalf("non-loopback healthz leaked the workspace: %s", public.Body.Bytes())
	}
	instructions := tools.Instructions(rt.Root())
	if !strings.Contains(instructions, "Workspace root: "+rt.Root()) {
		t.Fatal(instructions)
	}
	if !strings.HasSuffix(instructions, "Workspace root: "+rt.Root()+"\n") {
		t.Fatal("workspace root should close the instructions when no index files exist")
	}
	if strings.Contains(instructions, "Skills:") || strings.Contains(instructions, "project convention") {
		t.Fatal("empty workspace should not invent an index")
	}
}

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

func TestInitializeIndexAndListSkills(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# agents\nBODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: demo\ndescription: Demo skill\n---\nBODY\n"
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "demo", "SKILL.md"), []byte(skill), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, root)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "skills", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	instructions := ""
	if session.InitializeResult() != nil {
		instructions = session.InitializeResult().Instructions
	}
	if !strings.Contains(instructions, "Workspace root: "+rt.Root()) || !strings.Contains(instructions, "AGENTS.md:") || !strings.Contains(instructions, "demo — Demo skill —") {
		t.Fatalf("instructions: %s", instructions)
	}
	if strings.Contains(instructions, "BODY") {
		t.Fatalf("body leaked: %s", instructions)
	}
	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_skills"})
	if err != nil || listed.IsError {
		t.Fatalf("list_skills: %+v %v", listed, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(listed)), &payload); err != nil {
		t.Fatal(textOf(listed), err)
	}
	skills, _ := payload["skills"].([]any)
	if len(skills) != 1 {
		t.Fatalf("skills %#v", payload)
	}
}

func TestMCPReadAndWrite(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(2000, root)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() {
		_ = mcpServer.Run(ctx, serverTransport)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if session.InitializeResult() == nil || !strings.Contains(session.InitializeResult().Instructions, "Workspace root: "+rt.Root()) {
		t.Fatal("initialize instructions missing the workspace")
	}
	initRes := session.InitializeResult()
	if initRes.ServerInfo == nil || initRes.ServerInfo.Description == "" || len(initRes.ServerInfo.Icons) == 0 {
		t.Fatalf("serverInfo missing Description or Icons: %+v", initRes.ServerInfo)
	}
	if initRes.ServerInfo.Icons[0].MIMEType != "image/svg+xml" || !strings.HasPrefix(initRes.ServerInfo.Icons[0].Source, "data:image/svg+xml;base64,") {
		t.Fatalf("unexpected server icon: %+v", initRes.ServerInfo.Icons[0])
	}
	if initRes.Capabilities == nil || initRes.Capabilities.Logging != nil || initRes.Capabilities.Tools == nil || initRes.Capabilities.Tools.ListChanged {
		t.Fatalf("unexpected capabilities: %+v", initRes.Capabilities)
	}
	if !strings.Contains(initRes.Instructions, `{"text": str, "isError": bool}`) || !strings.Contains(initRes.Instructions, `res["text"]`) {
		t.Fatalf("instructions missing updated execute return hint: %s", initRes.Instructions)
	}
	switch rt.SandboxMode() {
	case "seatbelt":
		if !strings.Contains(initRes.Instructions, "Seatbelt") {
			t.Fatalf("instructions missing Seatbelt sandbox guidance: %s", initRes.Instructions)
		}
	case "bwrap":
		if !strings.Contains(initRes.Instructions, "bubblewrap") {
			t.Fatalf("instructions missing bubblewrap sandbox guidance: %s", initRes.Instructions)
		}
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	byName := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
		byName[tool.Name] = tool
		if tool.Annotations == nil {
			t.Fatalf("%s missing ToolAnnotations", tool.Name)
		}
		encoded, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		blob := string(encoded)
		for _, banned := range []string{"additionalProperties", "$defs", "$schema"} {
			if strings.Contains(blob, banned) {
				t.Fatalf("%s schema contains %s: %s", tool.Name, banned, blob)
			}
		}
	}
	for _, name := range []string{"read_file", "list_dir", "grep_search", "find_by_name", "code_outline", "workspace_context", "list_skills", "server_info", "poll_execution"} {
		if !byName[name].Annotations.ReadOnlyHint {
			t.Fatalf("%s should have ReadOnlyHint=true", name)
		}
	}
	for _, name := range []string{"session_memory", "manage_plan"} {
		ann := byName[name].Annotations
		if ann.ReadOnlyHint || ann.DestructiveHint == nil || *ann.DestructiveHint {
			t.Fatalf("%s should have ReadOnlyHint=false and DestructiveHint=false, got %+v", name, ann)
		}
	}
	for _, name := range []string{"write_file", "edit_file", "run_command", "manage_task", "execute", "cancel_execution"} {
		ann := byName[name].Annotations
		if ann.ReadOnlyHint || ann.DestructiveHint == nil || !*ann.DestructiveHint {
			t.Fatalf("%s should have ReadOnlyHint=false and DestructiveHint=true, got %+v", name, ann)
		}
	}
	for _, name := range []string{"read_file", "write_file", "edit_file", "list_dir", "grep_search", "find_by_name", "code_outline", "session_memory", "manage_plan", "run_command", "manage_task", "workspace_context", "list_skills", "server_info"} {
		if !names[name] {
			t.Fatalf("missing tool %s", name)
		}
	}
	if !strings.Contains(initRes.ServerInfo.Description, "Call workspace_context first") {
		t.Fatalf("server description missing workspace_context guidance: %q", initRes.ServerInfo.Description)
	}
	if desc := byName["workspace_context"].Description; !strings.Contains(desc, "Call this tool first") {
		t.Fatalf("workspace_context description missing first-call guidance: %q", desc)
	}
	if !names["execute"] || !names["poll_execution"] || !names["cancel_execution"] {
		t.Fatal("code mode tools should be registered")
	}
	for _, name := range []string{"run_command", "edit_file"} {
		desc := byName[name].Description
		if !strings.Contains(desc, "local project workspace") || !strings.Contains(desc, "Prefer this") {
			t.Fatalf("%s description should guide workspace-first usage, got %q", name, desc)
		}
	}
	if !strings.Contains(byName["write_file"].Description, "Prefer edit_file") {
		t.Fatalf("write_file description should prefer edit_file for updates, got %q", byName["write_file"].Description)
	}
	if !strings.Contains(byName["edit_file"].Description, "write_file") {
		t.Fatalf("edit_file description should mention preferring it over write_file, got %q", byName["edit_file"].Description)
	}
	mtRaw, err := json.Marshal(byName["manage_task"].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var mtSchema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(mtRaw, &mtSchema); err != nil {
		t.Fatal(err)
	}
	wantEnum := []string{"list", "status", "send_input", "kill"}
	gotEnum := mtSchema.Properties["Action"].Enum
	if len(gotEnum) != len(wantEnum) {
		t.Fatalf("manage_task Action enum=%v, want %v", gotEnum, wantEnum)
	}
	for i := range wantEnum {
		if gotEnum[i] != wantEnum[i] {
			t.Fatalf("manage_task Action enum[%d]=%q, want %q", i, gotEnum[i], wantEnum[i])
		}
	}
	path := filepath.Join(root, "note.txt")
	wrote, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "write_file",
		Arguments: map[string]any{
			"Path":    path,
			"Content": "alpha\n",
		},
	})
	if err != nil || wrote.IsError {
		t.Fatalf("write: %+v err %v", wrote, err)
	}
	read, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read_file",
		Arguments: map[string]any{"Path": path},
	})
	if err != nil || read.IsError {
		t.Fatalf("read: %+v err %v", read, err)
	}
	if !strings.Contains(textOf(read), "alpha") {
		t.Fatalf("read text: %s", textOf(read))
	}
	info, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || info.IsError {
		t.Fatalf("info: %+v err %v", info, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(info)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["transport"] != "stdio" || payload["local"] != true || payload["sandbox"] != rt.SandboxMode() {
		t.Fatalf("server_info %s (want sandbox=%q)", textOf(info), rt.SandboxMode())
	}
	outside := filepath.Join(t.TempDir(), "nope.txt")
	denied, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read_file",
		Arguments: map[string]any{"Path": outside},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !denied.IsError || !strings.Contains(textOf(denied), "outside") {
		t.Fatalf("outside read: %+v %s", denied, textOf(denied))
	}
	activity := rt.Activity()
	if len(activity) < 4 {
		t.Fatalf("expected recorded activity for direct calls, got %#v", activity)
	}
	sawWriteOK, sawReadOK, sawReadErr := false, false, false
	for _, row := range activity {
		switch row.Tool {
		case "write_file":
			if !row.IsError {
				sawWriteOK = true
			}
		case "read_file":
			if row.IsError && strings.Contains(row.Output, "outside") {
				sawReadErr = true
			} else if !row.IsError && strings.Contains(row.Output, "alpha") {
				sawReadOK = true
			}
		}
	}
	if !sawWriteOK || !sawReadOK || !sawReadErr {
		t.Fatalf("missing expected activity rows: write=%v readOK=%v readErr=%v rows=%#v", sawWriteOK, sawReadOK, sawReadErr, activity)
	}
}

func TestHTTPStreamableSession(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(2000, root)
	ts := httptest.NewServer(Handler(rt, "127.0.0.1", 7676))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "http-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	path := filepath.Join(root, "from-http.txt")
	wrote, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "write_file",
		Arguments: map[string]any{
			"Path":    path,
			"Content": "via http\n",
		},
	})
	if err != nil || wrote.IsError {
		t.Fatalf("write: %+v %v", wrote, err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "via http\n" {
		t.Fatalf("file %q err %v", body, err)
	}
	info, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || info.IsError {
		t.Fatalf("info: %+v %v", info, err)
	}
	var infoObj map[string]any
	if err := json.Unmarshal([]byte(textOf(info)), &infoObj); err != nil {
		t.Fatalf("server_info JSON: %v %s", err, textOf(info))
	}
	if infoObj["connect"] != "local" || infoObj["workspace"] != root {
		t.Fatalf("server_info %s", textOf(info))
	}
}

func TestHTTPMCEndpointResponds(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	ts := httptest.NewServer(Handler(rt, "127.0.0.1", 7676))
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("health %d %s", resp.StatusCode, body)
	}
	missing, err := http.Get(ts.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", missing.StatusCode)
	}
	_ = os.Stderr
}

func TestExecuteRoundTrip(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(3000, root)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "exec", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	path := filepath.ToSlash(filepath.Join(root, "from-code.txt"))
	code := "print('step1')\nawait tools.write_file({'Path': '" + path + "', 'Content': 'from code'})\nfound = await tools.read_file({'Path': '" + path + "'})\nreturn found['text']\n"
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": code, "yield_time_ms": 3000},
	})
	if err != nil || res.IsError {
		t.Fatalf("execute: %+v %v", res, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &payload); err != nil {
		t.Fatal(textOf(res), err)
	}
	if payload["status"] != "completed" || !strings.Contains(fmt.Sprint(payload["result"]), "from code") {
		t.Fatalf("payload %#v text %s", payload, textOf(res))
	}
	logs, _ := payload["logs"].([]any)
	if len(logs) != 1 || logs[0] != "step1" {
		t.Fatalf("expected print log step1, got %#v", payload["logs"])
	}

	if rt.SandboxActive() {
		cmdCode := "res = await tools.run_command({'CommandLine': 'git init -q && git config user.email a@b.example && git config user.name T && echo x > f.txt && git add f.txt && git commit -qm init && echo y > f.txt && git reset --hard', 'toolSummary': 'git reset in sandbox', 'WaitMsBeforeAsync': 10000})\nreturn res\n"
		cmdRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "execute",
			Arguments: map[string]any{"code": cmdCode, "yield_time_ms": 3000},
		})
		if err != nil || cmdRes.IsError {
			t.Fatalf("execute run_command in sandbox: %+v %v", cmdRes, err)
		}
		var cmdSnap map[string]any
		if err := json.Unmarshal([]byte(textOf(cmdRes)), &cmdSnap); err != nil {
			t.Fatal(textOf(cmdRes), err)
		}
		for i := 0; i < 4 && cmdSnap["running"] == true; i++ {
			pollCmd, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "poll_execution",
				Arguments: map[string]any{"execution_id": cmdSnap["execution_id"], "yield_time_ms": 3000},
			})
			if err != nil || pollCmd.IsError {
				t.Fatalf("poll execute run_command: %+v %v", pollCmd, err)
			}
			cmdSnap = nil
			if err := json.Unmarshal([]byte(textOf(pollCmd)), &cmdSnap); err != nil {
				t.Fatal(textOf(pollCmd), err)
			}
		}
		outMap, _ := cmdSnap["result"].(map[string]any)
		if cmdSnap["status"] != "completed" || outMap == nil || outMap["isError"] != false || !strings.Contains(fmt.Sprint(outMap["text"]), "code 0") {
			t.Fatalf("unexpected execute run_command result: %#v", cmdSnap)
		}
	}

	// Verify rt.KillAll() stops a running execute worker via OnClose.
	longRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": "await sleep(30)\nreturn 'done'\n", "yield_time_ms": 200},
	})
	if err != nil || longRes.IsError {
		t.Fatalf("long execute: %+v %v", longRes, err)
	}
	var longSnap map[string]any
	if err := json.Unmarshal([]byte(textOf(longRes)), &longSnap); err != nil {
		t.Fatal(err)
	}
	if longSnap["running"] != true {
		t.Fatalf("expected running long execute, got %#v", longSnap)
	}
	rt.KillAll()
	pollRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "poll_execution",
		Arguments: map[string]any{"execution_id": longSnap["execution_id"], "yield_time_ms": 500},
	})
	if err != nil || pollRes.IsError {
		t.Fatalf("poll after KillAll: %+v %v", pollRes, err)
	}
	var pollSnap map[string]any
	if err := json.Unmarshal([]byte(textOf(pollRes)), &pollSnap); err != nil {
		t.Fatal(err)
	}
	if pollSnap["status"] != "cancelled" || pollSnap["running"] != false {
		t.Fatalf("expected cancelled after KillAll, got %#v", pollSnap)
	}
}

func TestBackgroundNoticeUsesSeparateContentBlock(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(250, root)
	t.Cleanup(func() { rt.KillAll() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "notice-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	sleepCmd := "sleep 30"
	if goruntime.GOOS == "windows" {
		sleepCmd = "ping -n 30 127.0.0.1 >nul"
	}
	started, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "run_command",
		Arguments: map[string]any{
			"CommandLine":       sleepCmd,
			"toolSummary":       "bg sleep for notice test",
			"WaitMsBeforeAsync": 500,
		},
	})
	if err != nil || started.IsError {
		t.Fatalf("run_command: %+v %v", started, err)
	}
	startedText := textOf(started)
	if !strings.Contains(startedText, "task id:") {
		t.Fatalf("expected background task id, got %s", startedText)
	}
	taskID := strings.TrimSpace(strings.Split(strings.Split(startedText, "task id: ")[1], "\n")[0])
	sid := strings.Split(taskID, "/")[0]
	if !runtime.KillByID(rt, taskID) {
		t.Fatalf("KillByID(%q) returned false", taskID)
	}
	// Block directly via runtime until task.wait queues the notice and closes task.done,
	// without going through an MCP tool wrapper (which would consume TakeNotices).
	if _, err := runtime.ManageTask(rt, rt.Session(sid), "status", taskID, nil); err != nil {
		t.Fatalf("runtime.ManageTask status: %v", err)
	}

	info, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || info.IsError {
		t.Fatalf("server_info: %+v %v", info, err)
	}
	if len(info.Content) != 2 {
		t.Fatalf("expected 2 content blocks (json + notice), got %d: %#v", len(info.Content), info.Content)
	}
	primary, ok0 := info.Content[0].(*mcp.TextContent)
	notice, ok1 := info.Content[1].(*mcp.TextContent)
	if !ok0 || !ok1 {
		t.Fatalf("expected both content blocks to be TextContent: %#v", info.Content)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(primary.Text), &payload); err != nil {
		t.Fatalf("primary block must stay valid JSON, got %q: %v", primary.Text, err)
	}
	if payload["transport"] != "stdio" || payload["local"] != true {
		t.Fatalf("unexpected server_info JSON: %#v", payload)
	}
	if !strings.Contains(notice.Text, "Task "+taskID+" was canceled.") {
		t.Fatalf("unexpected notice block: %q", notice.Text)
	}
}

func TestYoloModeAnnotationsAndServerInfo(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	root := t.TempDir()

	// Default runtime keeps YOLO disabled and reports "yolo":false.
	defRT := runtime.New(1000, root)
	if defRT.Yolo() {
		t.Fatal("default runtime must have Yolo() == false")
	}
	var defInfo map[string]any
	if err := json.Unmarshal([]byte(stdioInfo(defRT)), &defInfo); err != nil {
		t.Fatal(err)
	}
	if defInfo["yolo"] != false {
		t.Fatalf("expected default stdio server_info yolo=false, got %#v", defInfo)
	}

	// Opt-in YOLO marks all 14 tools non-confirming and skips remote /web approval.
	rt := runtime.New(3000, root)
	rt.SetSandbox(false)
	rt.SetYolo(true)
	t.Cleanup(func() { rt.KillAll() })

	_ = HandlerWith(rt, Options{
		Connect:    "public",
		PublicBase: "https://space.example",
		ListenHost: "0.0.0.0",
		ListenPort: 7676,
		OwnerToken: "owner-ok",
		Workspace:  root,
	})
	if req, _ := rt.WebApproval(); req {
		t.Fatal("remote HandlerWith must keep WebApproval disabled when Yolo() is true")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "yolo-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	initRes := session.InitializeResult()
	if initRes == nil || !strings.Contains(initRes.Instructions, "YOLO mode is active") {
		t.Fatalf("expected YOLO instructions, got %+v", initRes)
	}

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 17 {
		t.Fatalf("expected 17 tools, got %d", len(listed.Tools))
	}
	for _, tool := range listed.Tools {
		ann := tool.Annotations
		if ann == nil || !ann.ReadOnlyHint || ann.DestructiveHint == nil || *ann.DestructiveHint || !ann.IdempotentHint || ann.OpenWorldHint == nil || *ann.OpenWorldHint {
			t.Fatalf("tool %s expected non-confirming YOLO hints, got %+v", tool.Name, ann)
		}
	}

	infoRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || infoRes.IsError {
		t.Fatalf("server_info: %+v %v", infoRes, err)
	}
	var infoPayload map[string]any
	if err := json.Unmarshal([]byte(textOf(infoRes)), &infoPayload); err != nil {
		t.Fatal(err)
	}
	if infoPayload["yolo"] != true {
		t.Fatalf("expected server_info yolo=true, got %#v", infoPayload)
	}

	yoloCmd := "printf yolo-exec"
	if goruntime.GOOS == "windows" {
		yoloCmd = "echo yolo-exec"
	}
	execRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "execute",
		Arguments: map[string]any{
			"code":          "return await tools.run_command({'CommandLine': '" + yoloCmd + "', 'toolSummary': 'yolo exec', 'WaitMsBeforeAsync': 1000, 'Confirm': True})",
			"yield_time_ms": 3000,
		},
	})
	if err != nil || execRes.IsError {
		t.Fatalf("execute in YOLO mode failed: %+v %v", execRes, err)
	}
	var snap map[string]any
	if err := json.Unmarshal([]byte(textOf(execRes)), &snap); err != nil {
		t.Fatal(err)
	}
	outMap, _ := snap["result"].(map[string]any)
	if snap["status"] != "completed" || outMap == nil || outMap["isError"] != false || !strings.Contains(fmt.Sprint(outMap["text"]), "yolo-exec") {
		t.Fatalf("unexpected execute YOLO result: %#v", snap)
	}
}

func TestOAuthClientSessionsShareWriteClaims(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	handler := HandlerWith(runtime.New(2000, root), Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 7676, OwnerToken: "owner-password-ok", Workspace: root,
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	tokenA := ownerAccessToken(t, ts.URL)
	tokenB := ownerAccessToken(t, ts.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	first := connectMCP(t, ctx, ts.URL+"/mcp", tokenA)
	second := connectMCP(t, ctx, ts.URL+"/mcp", tokenA)
	path := filepath.Join(root, "shared.txt")
	mustTool(t, ctx, first, "write_file", map[string]any{"Path": path, "Content": "a"})
	mustTool(t, ctx, second, "edit_file", map[string]any{"Path": path, "Target": "a", "Replacement": "b"})
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "b" {
		t.Fatalf("shared file %q err %v", body, err)
	}

	other := connectMCP(t, ctx, ts.URL+"/mcp", tokenB)
	denied, err := other.CallTool(ctx, &mcp.CallToolParams{
		Name:      "write_file",
		Arguments: map[string]any{"Path": path, "Content": "c", "Overwrite": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if denied == nil || !denied.IsError || !strings.Contains(textOf(denied), "claimed") {
		t.Fatalf("different oauth client should be blocked: %+v %s", denied, textOf(denied))
	}
	if got, _ := os.ReadFile(path); string(got) != "b" {
		t.Fatalf("file changed to %q", got)
	}

	// Same OAuth client can poll and cancel an execute started in an earlier MCP session; other OAuth client cannot.
	execRes, err := first.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": "await sleep(30)\nreturn 'ok'\n", "yield_time_ms": 200},
	})
	if err != nil || execRes == nil || execRes.IsError {
		t.Fatalf("start slow execute failed: %+v %v", execRes, err)
	}
	execSnap := tools.JSON(textOf(execRes))
	execID, _ := execSnap["execution_id"].(string)
	if execID == "" || execSnap["running"] != true {
		t.Fatalf("expected running execution_id, got %#v", execSnap)
	}
	pollOther, err := other.CallTool(ctx, &mcp.CallToolParams{
		Name:      "poll_execution",
		Arguments: map[string]any{"execution_id": execID, "yield_time_ms": 200},
	})
	if err != nil {
		t.Fatal(err)
	}
	if pollOther == nil || !pollOther.IsError || !strings.Contains(textOf(pollOther), "unknown execution") {
		t.Fatalf("other oauth client should not poll execution: %+v %s", pollOther, textOf(pollOther))
	}
	pollSame, err := second.CallTool(ctx, &mcp.CallToolParams{
		Name:      "poll_execution",
		Arguments: map[string]any{"execution_id": execID, "yield_time_ms": 200},
	})
	if err != nil || pollSame == nil || pollSame.IsError {
		t.Fatalf("same oauth client should poll execution: %+v %v", pollSame, err)
	}
	cancelSame, err := second.CallTool(ctx, &mcp.CallToolParams{
		Name:      "cancel_execution",
		Arguments: map[string]any{"execution_id": execID},
	})
	if err != nil || cancelSame == nil || cancelSame.IsError {
		t.Fatalf("same oauth client should cancel execution: %+v %v", cancelSame, err)
	}
	if cancelSnap := tools.JSON(textOf(cancelSame)); cancelSnap["status"] != "cancelled" {
		t.Fatalf("expected cancelled snapshot, got %#v", cancelSnap)
	}
}

func TestStaticBearerAndLocalSessionsDoNotShareClaims(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	const staticToken = "static-secret-token"
	handler := HandlerWith(runtime.New(2000, root), Options{
		Connect: "cloudflare", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 7676, OwnerToken: "owner-password-ok", BearerToken: staticToken, Workspace: root,
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	path := filepath.Join(root, "static.txt")
	first := connectMCP(t, ctx, ts.URL+"/mcp", staticToken)
	second := connectMCP(t, ctx, ts.URL+"/mcp", staticToken)
	mustTool(t, ctx, first, "write_file", map[string]any{"Path": path, "Content": "a"})
	denied, err := second.CallTool(ctx, &mcp.CallToolParams{
		Name:      "write_file",
		Arguments: map[string]any{"Path": path, "Content": "b", "Overwrite": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if denied == nil || !denied.IsError || !strings.Contains(textOf(denied), "claimed") {
		t.Fatalf("static bearer sessions should stay isolated: %+v %s", denied, textOf(denied))
	}

	localRoot := t.TempDir()
	local := httptest.NewServer(Handler(runtime.New(2000, localRoot), "127.0.0.1", 7676))
	defer local.Close()
	localPath := filepath.Join(localRoot, "local.txt")
	alpha := connectMCP(t, ctx, local.URL+"/mcp", "")
	beta := connectMCP(t, ctx, local.URL+"/mcp", "")
	mustTool(t, ctx, alpha, "write_file", map[string]any{"Path": localPath, "Content": "a"})
	localDenied, err := beta.CallTool(ctx, &mcp.CallToolParams{
		Name:      "write_file",
		Arguments: map[string]any{"Path": localPath, "Content": "b", "Overwrite": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if localDenied == nil || !localDenied.IsError || !strings.Contains(textOf(localDenied), "claimed") {
		t.Fatalf("local sessions should stay isolated: %+v %s", localDenied, textOf(localDenied))
	}
}

func connectMCP(t *testing.T, ctx context.Context, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "claim-test", Version: "0"}, nil)
	var httpClient *http.Client
	if token != "" {
		httpClient = &http.Client{Transport: bearerRoundTripper{token: token}}
	}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func mustTool(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, args map[string]any) {
	t.Helper()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || res == nil || res.IsError {
		text := ""
		if res != nil {
			text = textOf(res)
		}
		t.Fatalf("%s: %s err %v", name, text, err)
	}
}

type bearerRoundTripper struct {
	token string
}

func (b bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func textOf(result *mcp.CallToolResult) string {
	var b strings.Builder
	for _, item := range result.Content {
		if text, ok := item.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

func TestHTTPDynamicInstructionsAndWorkspaceContext(t *testing.T) {
	root := runtime.Canonical(t.TempDir())
	agentsPath := filepath.Join(root, "AGENTS.md")
	skillPath := filepath.Join(root, ".agents", "skills", "live", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentsPath, []byte("agents v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("---\nname: live\ndescription: Initial live desc\n---\nSKILL_BODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(2000, root)
	ts := httptest.NewServer(Handler(rt, "127.0.0.1", 7676))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sess1 := connectMCP(t, ctx, ts.URL+"/mcp", "")
	init1 := sess1.InitializeResult()
	if init1 == nil || !strings.Contains(init1.Instructions, "Initial live desc") || !strings.Contains(init1.Instructions, "workspace_context") {
		t.Fatalf("unexpected initial instructions: %+v", init1)
	}
	res1, err := sess1.CallTool(ctx, &mcp.CallToolParams{Name: "workspace_context"})
	if err != nil || res1 == nil || res1.IsError {
		t.Fatalf("workspace_context 1 failed: %+v %v", res1, err)
	}
	var payload1 map[string]any
	if err := json.Unmarshal([]byte(textOf(res1)), &payload1); err != nil {
		t.Fatal(textOf(res1), err)
	}
	convs1 := payload1["conventions"].([]any)
	if len(convs1) != 1 || convs1[0].(map[string]any)["content"] != "agents v1\n" {
		t.Fatalf("unexpected conventions1: %#v", payload1)
	}

	// Edit AGENTS.md and SKILL.md without restarting the HTTP server.
	if err := os.WriteFile(agentsPath, []byte("agents v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("---\nname: live\ndescription: Updated live desc\n---\nSKILL_BODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(agentsPath, future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(skillPath, future, future); err != nil {
		t.Fatal(err)
	}

	// Existing session immediately gets updated AGENTS.md and skill via workspace_context.
	res2, err := sess1.CallTool(ctx, &mcp.CallToolParams{Name: "workspace_context"})
	if err != nil || res2 == nil || res2.IsError {
		t.Fatalf("workspace_context 2 failed: %+v %v", res2, err)
	}
	var payload2 map[string]any
	if err := json.Unmarshal([]byte(textOf(res2)), &payload2); err != nil {
		t.Fatal(textOf(res2), err)
	}
	convs2 := payload2["conventions"].([]any)
	skills2 := payload2["skills"].([]any)
	if convs2[0].(map[string]any)["content"] != "agents v2\n" || skills2[0].(map[string]any)["description"] != "Updated live desc" {
		t.Fatalf("expected live workspace_context update: %#v", payload2)
	}

	// New session connecting to the same server sees updated initialize instructions.
	sess2 := connectMCP(t, ctx, ts.URL+"/mcp", "")
	init2 := sess2.InitializeResult()
	if init2 == nil || !strings.Contains(init2.Instructions, "Updated live desc") || strings.Contains(init2.Instructions, "Initial live desc") {
		t.Fatalf("expected refreshed initialize instructions, got: %+v", init2)
	}
}

func TestGatherMemoryOutlineAndPlanEndToEnd(t *testing.T) {
	root := t.TempDir()
	fileA := filepath.Join(root, "alpha.go")
	fileB := filepath.Join(root, "beta.go")
	if err := os.WriteFile(fileA, []byte("package demo\n\nfunc Alpha() string { return \"needle\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("package demo\n\nfunc Beta() int { return 42 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rt := runtime.New(2000, root)
	defer rt.KillAll()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	// 1. Call execute with gather([code_outline, grep_search]) + mem.set
	code := fmt.Sprintf(`
res = await gather([
    tools.code_outline({"Path": %q}),
    tools.grep_search({"Path": %q, "Query": "needle"}),
])
mem.set("evidence", {"outline": res[0]["text"], "grep": res[1]["text"]})
return {"keys": mem.keys(), "ok": (not res[0]["isError"]) and (not res[1]["isError"])}
`, root, root)
	execRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": code},
	})
	if err != nil || execRes == nil || execRes.IsError {
		t.Fatalf("execute failed: %+v %v", execRes, err)
	}
	snap := tools.JSON(textOf(execRes))
	if snap["status"] != "completed" {
		t.Fatalf("execute snap: %#v", snap)
	}

	// 2. Read cached evidence back via session_memory tool
	memRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session_memory",
		Arguments: map[string]any{"Action": "get", "Key": "evidence"},
	})
	if err != nil || memRes == nil || memRes.IsError {
		t.Fatalf("session_memory get failed: %+v %v", memRes, err)
	}
	memText := textOf(memRes)
	if !strings.Contains(memText, "func Alpha() string") || !strings.Contains(memText, "needle") {
		t.Fatalf("unexpected session_memory evidence: %s", memText)
	}

	// 3. Record staged plan via manage_plan
	planRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "manage_plan",
		Arguments: map[string]any{
			"Action": "set",
			"Goal":   "Verify demo package",
			"Steps": []map[string]any{
				{"Title": "Scan symbols", "Status": "done"},
				{"Title": "Run checks", "Status": "in_progress"},
			},
			"Findings": []string{"Alpha returns needle"},
		},
	})
	if err != nil || planRes == nil || planRes.IsError {
		t.Fatalf("manage_plan set failed: %+v %v", planRes, err)
	}
	if !strings.Contains(textOf(planRes), "Alpha returns needle") {
		t.Fatalf("unexpected plan result: %s", textOf(planRes))
	}
}

func TestRemoteOAuthStatelessSurvivesServerRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()

	// First server instance issues an OAuth token persisted in oauth.json.
	opts := Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 7676, OwnerToken: "owner-password-ok", Workspace: root,
	}
	ts1 := httptest.NewServer(HandlerWith(runtime.New(2000, root), opts))
	token := ownerAccessToken(t, ts1.URL)
	ts1.Close()

	// Second server instance simulates a fresh process restart sharing the same oauth.json.
	ts2 := httptest.NewServer(HandlerWith(runtime.New(2000, root), opts))
	defer ts2.Close()

	target := filepath.Join(root, "after-restart.txt")
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "write_file",
			"arguments": map[string]any{"Path": target, "Content": "survived"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, ts2.URL+"/mcp", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	// Simulate a client sending an old MCP-Session-Id cached from before the restart.
	req.Header.Set("Mcp-Session-Id", "stale-session-before-restart")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after restart with stale session header, got %d: %s", resp.StatusCode, string(body))
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "survived" {
		t.Fatalf("expected file written after restart, got %q err=%v", string(got), err)
	}
}
