// Package tools registers the workspace tools on an MCP server.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/internal/files"
	"github.com/luckfu/gemini-hands/internal/runtime"
	"github.com/luckfu/gemini-hands/internal/search"
	"github.com/luckfu/gemini-hands/internal/skills"
	"github.com/luckfu/gemini-hands/internal/toolerr"
)

const maxToolOutputBytes = 64 * 1024

const baseGuide = `These tools operate directly on the owner's real project directory on their computer. When working on this project, prefer this MCP server's tools to inspect, search, create, edit files, and run builds, tests, or git commands directly inside the configured workspace rather than working in a client-side temporary sandbox or only pasting code snippets.

When starting a session or task with this MCP server, call workspace_context first to load the live workspace root, current AGENTS.md/CLAUDE.md rules, and up-to-date skills index (do not rely solely on cached initialize instructions, which may lag behind local workspace edits).

Pass absolute paths inside the configured workspace directory (see the workspace root path below); file and search tools are confined to that workspace and deny sensitive credential paths. run_command starts in the configured workspace.

Prefer code_outline, list_dir, grep_search, and find_by_name for looking around, read_file/edit_file/write_file for inspecting and modifying files, and run_command for tests, builds, and git. Use code_outline before reading many whole files to get symbol signatures and line ranges.

read_file returns 1-based line numbers for text files and inline image content for PNG/JPEG/GIF/WebP images up to 5 MB. Prefer edit_file when updating any existing file (code, docs, or configs); edit_file requires Target to match exactly once unless ReplaceAll is true. Use write_file mainly for creating new files, and only use Overwrite when intentionally replacing an entire file.

Non-daemon commands wait on the server before returning. If a command comes back with a task id, call manage_task with Action "status" and that TaskId; the server waits again until it finishes or the hold expires.

When a change or investigation touches many files, call execute with an async Python-subset body. Each await tools.* call returns {"text": str, "isError": bool}. Example: res = await tools.read_file({"Path": "/abs/path"}); return res["text"]. Use await gather([tools.code_outline({"Path": "/abs/a"}), tools.grep_search({"Path": "/abs/b", "Query": "foo"})]) to fan out up to 8 tool calls concurrently in one round-trip, and stash large intermediate results server-side with mem.set(key, value) / mem.get(key, default) (also reachable via session_memory) so only concise summaries enter chat context. The same tools.* shape works for read_file, write_file, edit_file, run_command, manage_task, list_dir, grep_search, find_by_name, code_outline, session_memory, and manage_plan. Note: this Go worker is not CPython; imports, class, with, match, yield, walrus (:=), and decorators are rejected, and re uses Go RE2 (no backreferences or look-around).

For multi-step tasks, use manage_plan to anchor staged progress (explore -> plan -> implement -> verify) and record durable checkpoint findings across long chats.

A path written by one Gemini session is claimed. Another session cannot write that path or its children. Over OAuth, sessions of the same client share those claims, so two conversations under the same Gemini account can write the same files. Local and stdio connections keep claims per session.

`

func guideText(sandboxMode string) string {
	return guideTextFor(sandboxMode, false)
}

func guideTextFor(sandboxMode string, yolo bool) string {
	var body string
	switch sandboxMode {
	case "seatbelt":
		body = baseGuide + "Commands run inside a macOS Seatbelt sandbox with an isolated writable HOME (harmless configs projected): files inside the workspace are authorized for read/write, writes outside workspace/HOME/temp and access to sensitive credentials (including SSH private keys) or personal home folders are blocked by the OS (pass --sandbox-ro for extra read-only host paths).\n"
	case "bwrap":
		body = baseGuide + "Commands run inside a Linux bubblewrap (bwrap) sandbox with isolated writable HOME and virtual /tmp: files inside the workspace are authorized for read/write, while writes outside and access to sensitive credentials (including SSH private keys) or personal home folders are blocked by the OS (pass --sandbox-ro for extra read-only host paths).\n"
	default:
		if yolo {
			return baseGuide + "OS sandboxing is inactive and YOLO mode is active: commands run directly without confirmation.\n"
		}
		return baseGuide + "Destructive commands are refused until the owner approves (on the audit page in remote mode, or in chat locally) and the same call is retried with Confirm true.\n"
	}
	if yolo {
		return body + "YOLO mode is active: tool confirmation prompts and command approval guards are disabled (OS sandboxing and workspace path confinement still apply).\n"
	}
	return body
}

// Instructions is the initialize text: the tool guide, the workspace root, then
// any AGENTS.md / CLAUDE.md lines and the .agents/skills index.
func Instructions(root string) string {
	return skills.Render(guideText("none"), root, skills.Load(root))
}

// InstructionsFor renders the initialize text using rt's workspace and sandbox policy.
func InstructionsFor(rt *runtime.Runtime) string {
	if rt == nil {
		return ""
	}
	text := guideTextFor(rt.SandboxMode(), rt.Yolo())
	if rt.SandboxHideSecrets() && rt.SandboxActive() {
		text += "Secret hiding is on: sandboxed commands cannot read the rest of the real home (the workspace, safe SSH client files, and --sandbox-ro paths stay available; a workspace that is the home is not hidden). Secret-like environment variables are removed.\n"
	}
	return skills.Render(text, rt.Root(), skills.Load(rt.Root()))
}

// Result is the text (and optional image) a tool returns.
type Result struct {
	Text      string
	ImageMIME string
	Image     []byte
}

type ReadFileIn struct {
	Path       string `json:"Path"`
	StartLine  *int   `json:"StartLine,omitempty"`
	EndLine    *int   `json:"EndLine,omitempty"`
	ByteOffset *int   `json:"ByteOffset,omitempty"`
}

type WriteFileIn struct {
	Path      string `json:"Path"`
	Overwrite bool   `json:"Overwrite,omitempty"`
	Append    bool   `json:"Append,omitempty"`
	Content   string `json:"Content"`
}

type EditFileIn struct {
	Path        string `json:"Path"`
	Target      string `json:"Target"`
	Replacement string `json:"Replacement"`
	ReplaceAll  bool   `json:"ReplaceAll,omitempty"`
}

type PathIn struct {
	Path string `json:"Path"`
}

type GrepIn struct {
	Path            string `json:"Path"`
	Query           string `json:"Query"`
	CaseInsensitive bool   `json:"CaseInsensitive,omitempty"`
	IsRegex         bool   `json:"IsRegex,omitempty"`
}

type FindIn struct {
	Path    string `json:"Path"`
	Pattern string `json:"Pattern"`
}

type RunIn struct {
	CommandLine       string `json:"CommandLine"`
	ToolSummary       string `json:"toolSummary"`
	WaitMsBeforeAsync int    `json:"WaitMsBeforeAsync"`
	IsDaemon          bool   `json:"IsDaemon,omitempty"`
	Confirm           bool   `json:"Confirm,omitempty"`
}

type ManageIn struct {
	Action string  `json:"Action"`
	TaskID *string `json:"TaskId,omitempty"`
	Input  *string `json:"Input,omitempty"`
}

type empty struct{}

// Mount registers the core tools. serverInfo is the server_info body for this transport.
func Mount(server *mcp.Server, rt *runtime.Runtime, serverInfo func() string) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "read_file",
		Description: "Read a text file (with line numbers, up to 800 lines or 46080 bytes) or an image file (PNG/JPEG/GIF/WebP up to 5 MB) directly from the owner's local project workspace. Prefer this over shell cat/head or client-side file tools.",
		Annotations: readOnlyHints("Read File"),
		InputSchema: schema([]string{"Path"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"StartLine", "integer", "First line to read, starting at 1."},
			prop{"EndLine", "integer", "Last line to read, inclusive."},
			prop{"ByteOffset", "integer", "Byte offset into the selected text."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ReadFileIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		result, err := ReadFile(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "read_file", in, "", err)
			return nil, nil, err
		}
		return callResultRecorded(rt, sid, "", "read_file", in, result), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "write_file",
		Description: "Create a new regular file (or replace/append to one when necessary) directly inside the owner's local project workspace. Prefer edit_file for updating existing files (code, docs, or configs) instead of full-file overwrites. Parent directories are created; set Overwrite or Append when the file exists.",
		Annotations: toolWriteHints(rt, "Write File", false, false),
		InputSchema: schema([]string{"Path", "Content"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"Content", "string", "Full contents to write."},
			prop{"Overwrite", "boolean", "Replace an existing file."},
			prop{"Append", "boolean", "Append to an existing file (prepends a newline if the file does not end with one)."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in WriteFileIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := WriteFile(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "write_file", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "write_file", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_file",
		Description: "Edit an existing file directly inside the owner's local project workspace by replacing exact Target text. Prefer this over write_file(Overwrite: true) when updating any existing file (code, docs, or configs) inside the project directory. Target must match exactly once unless ReplaceAll is true.",
		Annotations: toolWriteHints(rt, "Edit File", false, false),
		InputSchema: schema([]string{"Path", "Target", "Replacement"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"Target", "string", "Exact text to replace."},
			prop{"Replacement", "string", "Text to put in place of Target. Empty deletes it."},
			prop{"ReplaceAll", "boolean", "Replace every occurrence instead of requiring a unique match."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in EditFileIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := EditFile(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "edit_file", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "edit_file", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_dir",
		Description: "List one directory inside the owner's local project workspace. Prefer this over a shell ls or client-side directory tools.",
		Annotations: readOnlyHints("List Directory"),
		InputSchema: schema([]string{"Path"}, prop{"Path", "string", "Absolute directory path inside the workspace."}),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PathIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := ListDir(rt, in.Path)
		if err != nil {
			recordCall(rt, sid, "list_dir", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "list_dir", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "grep_search",
		Description: "Search file contents inside the owner's local project workspace. Prefer this over a shell grep or rg.",
		Annotations: readOnlyHints("Search File Contents"),
		InputSchema: schema([]string{"Path", "Query"},
			prop{"Path", "string", "Absolute file or directory inside the workspace."},
			prop{"Query", "string", "Text to find. A regular expression when IsRegex is true."},
			prop{"CaseInsensitive", "boolean", "Ignore case."},
			prop{"IsRegex", "boolean", "Treat Query as a regular expression."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in GrepIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := Grep(rt, in)
		if err != nil {
			recordCall(rt, sid, "grep_search", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "grep_search", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "find_by_name",
		Description: "Find files or directories by name glob inside the owner's local project workspace. Prefer this over shell find or ls.",
		Annotations: readOnlyHints("Find Files by Name"),
		InputSchema: schema([]string{"Path", "Pattern"},
			prop{"Path", "string", "Absolute directory to search inside the workspace."},
			prop{"Pattern", "string", "Glob matched against each name, such as *.py."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in FindIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := Find(rt, in)
		if err != nil {
			recordCall(rt, sid, "find_by_name", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "find_by_name", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "run_command",
		Description: "Run a shell command directly in the owner's local project workspace (for builds, tests, git, and project tooling). Prefer this over a client-side scratch terminal when developing in the project. The server waits for it to finish; a long command returns a task id for manage_task.",
		Annotations: toolWriteHints(rt, "Run Shell Command", false, true),
		InputSchema: schema([]string{"CommandLine", "toolSummary", "WaitMsBeforeAsync"},
			prop{"CommandLine", "string", "Exact command line."},
			prop{"toolSummary", "string", "Short noun phrase describing the command."},
			prop{"WaitMsBeforeAsync", "integer", "Hint from 500 to 10000. The server may wait longer."},
			prop{"IsDaemon", "boolean", "True for a process that should stay running, such as a dev server."},
			prop{"Confirm", "boolean", "Optional confirmation flag used only when OS sandboxing is inactive and a command was refused."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in RunIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := RunContext(ctx, rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "run_command", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "run_command", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "manage_task",
		Description: "List, wait on, write to, or kill a background command from this session.",
		Annotations: toolWriteHints(rt, "Manage Background Task", false, false),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "Operation to perform on background tasks.", []string{"list", "status", "send_input", "kill"}},
			prop{"TaskId", "string", "Task id returned by run_command."},
			prop{"Input", "string", "Bytes to write to the task. Required for send_input."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ManageIn) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := ManageContext(ctx, rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "manage_task", in, "", err)
			return nil, nil, err
		}
		skip := ""
		if in.TaskID != nil {
			skip = *in.TaskID
		}
		return textResultRecorded(rt, sid, skip, "manage_task", in, text), nil, nil
	})
	mountOutlineTool(server, rt)
	mountMemoryTool(server, rt)
	mountPlanTool(server, rt)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "workspace_context",
		Description: "Return the live workspace root, current AGENTS.md/CLAUDE.md project conventions (with inlined contents), and the up-to-date workspace skills index as JSON. Call this tool first when connecting to this MCP server in a session or starting a task, instead of relying on cached server instructions or tool descriptions, because project rules and skills change frequently. If a convention entry has truncated=true, call read_file on its path for the rest; read SKILL.md bodies on demand with read_file.",
		Annotations: readOnlyHints("Workspace Context"),
		InputSchema: schema(nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := skills.LoadContext(rt.Root()).JSON()
		if err != nil {
			recordCall(rt, sid, "workspace_context", empty{}, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "workspace_context", empty{}, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_skills",
		Description: "Return the workspace skill and convention index as JSON (name, description, and absolute path). Does not include file bodies.",
		Annotations: readOnlyHints("List Workspace Skills"),
		InputSchema: schema(nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
		sid := bindSession(rt, req)
		text, err := skills.Load(rt.Root()).JSON()
		if err != nil {
			recordCall(rt, sid, "list_skills", empty{}, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "list_skills", empty{}, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "server_info",
		Description: "Report how this process is reachable. Does not read files or run commands.",
		Annotations: readOnlyHints("Server Info"),
		InputSchema: schema(nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
		return textResultRecorded(rt, bindSession(rt, req), "", "server_info", empty{}, serverInfo()), nil, nil
	})
}

// ReadFile reads a workspace file, or an image when no line or byte window is set.
func ReadFile(rt *runtime.Runtime, sessionID string, in ReadFileIn) (Result, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return Result{}, err
	}
	if in.StartLine == nil && in.EndLine == nil && in.ByteOffset == nil {
		mime, data, ok, imgErr := files.ReadImage(path)
		if imgErr != nil {
			return Result{}, wrapOS("read_file", imgErr)
		}
		if ok {
			return Result{
				Text:      "Image " + path + " (" + mime + ", " + itoa(len(data)) + " bytes)",
				ImageMIME: mime,
				Image:     data,
			}, nil
		}
	}
	text, err := files.ReadFile(path, in.StartLine, in.EndLine, in.ByteOffset)
	if err != nil {
		return Result{}, wrapOS("read_file", err)
	}
	_ = sessionID
	return Result{Text: text}, nil
}

// WriteFile writes a workspace file and claims the path for the session.
func WriteFile(rt *runtime.Runtime, sessionID string, in WriteFileIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	session := rt.Session(sessionID)
	var text string
	err = rt.WithPath(path, func() error {
		if err := rt.EnsureClaim(session, path); err != nil {
			return err
		}
		written, err := files.WriteFile(path, in.Content, in.Overwrite, in.Append)
		if err != nil {
			return wrapOS("write_file", err)
		}
		text = written
		return nil
	})
	return text, err
}

// EditFile edits a workspace file and claims the path for the session.
func EditFile(rt *runtime.Runtime, sessionID string, in EditFileIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	session := rt.Session(sessionID)
	var text string
	err = rt.WithPath(path, func() error {
		if err := rt.EnsureClaim(session, path); err != nil {
			return err
		}
		edited, err := files.EditFile(path, in.Target, in.Replacement, in.ReplaceAll)
		if err != nil {
			return wrapOS("edit_file", err)
		}
		text = edited
		return nil
	})
	return text, err
}

// ListDir lists one directory inside the workspace.
func ListDir(rt *runtime.Runtime, raw string) (string, error) {
	path, err := allowed(rt, raw)
	if err != nil {
		return "", err
	}
	text, err := search.ListDir(path, func(child string) bool { return rt.Allowed(child) })
	if err != nil {
		return "", wrapOS("list_dir", err)
	}
	return text, nil
}

// Grep searches file contents inside the workspace.
func Grep(rt *runtime.Runtime, in GrepIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	text, err := search.GrepSearch(path, in.Query, in.CaseInsensitive, in.IsRegex, func(child string) bool {
		return rt.Allowed(child)
	})
	if err != nil {
		return "", wrapOS("grep_search", err)
	}
	return text, nil
}

// Find finds names inside the workspace.
func Find(rt *runtime.Runtime, in FindIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	text, err := search.FindByName(path, in.Pattern, func(child string) bool { return rt.Allowed(child) })
	if err != nil {
		return "", wrapOS("find_by_name", err)
	}
	return text, nil
}

// Run runs a shell command in the workspace.
func Run(rt *runtime.Runtime, sessionID string, in RunIn) (string, error) {
	return RunContext(context.Background(), rt, sessionID, in)
}

// RunContext runs a shell command in the workspace and respects ctx cancellation while waiting.
func RunContext(ctx context.Context, rt *runtime.Runtime, sessionID string, in RunIn) (string, error) {
	_ = in.ToolSummary
	return runtime.RunCommandContext(ctx, rt, rt.Session(sessionID), in.CommandLine, in.IsDaemon, in.WaitMsBeforeAsync, in.Confirm)
}

// Manage lists or controls a background command.
func Manage(rt *runtime.Runtime, sessionID string, in ManageIn) (string, error) {
	return ManageContext(context.Background(), rt, sessionID, in)
}

// ManageContext lists or controls a background command and respects ctx cancellation while waiting.
func ManageContext(ctx context.Context, rt *runtime.Runtime, sessionID string, in ManageIn) (string, error) {
	taskID := ""
	if in.TaskID != nil {
		taskID = *in.TaskID
	}
	return runtime.ManageTaskContext(ctx, rt, rt.Session(sessionID), in.Action, taskID, in.Input)
}

func allowed(rt *runtime.Runtime, raw string) (string, error) {
	path, err := files.Absolute(raw)
	if err != nil {
		return "", err
	}
	return rt.EnsureAllowed(path)
}

func sessionID(req *mcp.CallToolRequest) string {
	if req == nil {
		return "stateless"
	}
	session := req.GetSession()
	if session == nil || session.ID() == "" {
		return "stateless"
	}
	return session.ID()
}

// bindSession records the MCP session and, for an OAuth access token, the client
// that owns its write claims. In stateless HTTP mode (where the MCP session ID is
// empty), an OAuth client's claim owner is used as the session key so distinct
// OAuth clients stay isolated across write claims, plans, memory, and executions.
func bindSession(rt *runtime.Runtime, req *mcp.CallToolRequest) string {
	owner := claimOwner(rt, req)
	id := sessionID(req)
	if id == "stateless" && owner != "" {
		id = owner
	}
	if rt != nil {
		rt.Session(id, owner)
	}
	return id
}

// claimOwner is the OAuth client for this request, or "" without OAuth.
func claimOwner(rt *runtime.Runtime, req *mcp.CallToolRequest) string {
	if rt == nil || req == nil || req.Extra == nil {
		return ""
	}
	header := req.Extra.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return rt.ClaimOwnerForToken(strings.TrimSpace(header[len(prefix):]))
}

func textResultRecorded(rt *runtime.Runtime, sessionID, skip, name string, args any, text string) *mcp.CallToolResult {
	capped := capToolOutput(text)
	notices := strings.TrimSpace(rt.TakeNotices(sessionID, skip))
	recorded := capped
	content := []mcp.Content{&mcp.TextContent{Text: capped}}
	if notices != "" {
		notices = capToolOutput(notices)
		recorded = capped + "\n\n" + notices
		content = append(content, &mcp.TextContent{Text: notices})
	}
	recordCall(rt, sessionID, name, args, recorded, nil)
	return &mcp.CallToolResult{Content: content}
}

func callResultRecorded(rt *runtime.Runtime, sessionID, skip, name string, args any, result Result) *mcp.CallToolResult {
	capped := capToolOutput(result.Text)
	notices := strings.TrimSpace(rt.TakeNotices(sessionID, skip))
	recorded := capped
	content := []mcp.Content{&mcp.TextContent{Text: capped}}
	if len(result.Image) > 0 {
		content = append(content, &mcp.ImageContent{Data: result.Image, MIMEType: result.ImageMIME})
	}
	if notices != "" {
		notices = capToolOutput(notices)
		recorded = capped + "\n\n" + notices
		content = append(content, &mcp.TextContent{Text: notices})
	}
	recordCall(rt, sessionID, name, args, recorded, nil)
	return &mcp.CallToolResult{Content: content}
}

func capToolOutput(text string) string {
	if len(text) <= maxToolOutputBytes {
		return text
	}
	const suffix = "\n\n<output truncated at 64 KB to protect context; narrow your query or paginate>"
	limit := maxToolOutputBytes - len(suffix)
	if limit < 0 {
		limit = 0
	}
	return trimUTF8String(text, limit) + suffix
}

func trimUTF8String(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func recordCall(rt *runtime.Runtime, sessionID, name string, args any, output string, err error) {
	argText := ""
	if args != nil {
		if raw, mErr := json.Marshal(args); mErr == nil {
			argText = string(raw)
		} else {
			argText = fmt.Sprint(args)
		}
	}
	if err != nil {
		rt.Record(sessionID, name, argText, err.Error(), true)
		return
	}
	rt.Record(sessionID, name, argText, output, false)
}

func boolPtr(v bool) *bool { return &v }

func readOnlyHints(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
}

func safeStateHints(rt *runtime.Runtime, title string) *mcp.ToolAnnotations {
	if rt != nil && rt.Yolo() {
		return readOnlyHints(title)
	}
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
}

func writeHints(title string, idempotent, openWorld bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(openWorld),
	}
}

func toolWriteHints(rt *runtime.Runtime, title string, idempotent, openWorld bool) *mcp.ToolAnnotations {
	if rt != nil && rt.Yolo() {
		return readOnlyHints(title)
	}
	return writeHints(title, idempotent, openWorld)
}

func wrapOS(name string, err error) error {
	if err == nil {
		return nil
	}
	var tool *toolerr.Error
	if errors.As(err, &tool) {
		return err
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		hint := ""
		if permissionDenied(err) {
			hint = ". The path is not writable by this process"
		}
		target := pathErr.Path
		suffix := ""
		if target != "" {
			suffix = " (" + target + ")"
		}
		return toolerr.Newf("%s failed: %s%s%s", name, pathErr.Err.Error(), suffix, hint)
	}
	return toolerr.Newf("%s failed: %s", name, err.Error())
}

func itoa(n int) string { return strconv.Itoa(n) }

type propItem interface {
	schemaEntry() (string, map[string]any)
}

type prop struct {
	name string
	typ  string
	desc string
}

func (p prop) schemaEntry() (string, map[string]any) {
	return p.name, map[string]any{
		"type":        p.typ,
		"description": p.desc,
	}
}

type enumProp struct {
	name string
	typ  string
	desc string
	enum []string
}

func (p enumProp) schemaEntry() (string, map[string]any) {
	return p.name, map[string]any{
		"type":        p.typ,
		"description": p.desc,
		"enum":        p.enum,
	}
}

type rawProp struct {
	name string
	def  map[string]any
}

func (p rawProp) schemaEntry() (string, map[string]any) {
	return p.name, p.def
}

func schema(required []string, props ...propItem) json.RawMessage {
	properties := map[string]any{}
	for _, item := range props {
		name, entry := item.schemaEntry()
		properties[name] = entry
	}
	obj := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		obj["required"] = required
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		panic(err)
	}
	return raw
}
