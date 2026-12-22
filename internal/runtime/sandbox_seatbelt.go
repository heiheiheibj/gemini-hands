package runtime

import (
	"path/filepath"
	"strings"
)

type seatbeltOptions struct {
	Workspace         string
	Workspaces        []string
	SandboxHome       string
	TempDirs          []string
	DenyPaths         []string
	SSHMetaDirs       []string
	AllowReadLiterals []string
	AllowReadSubpaths []string
	AuditDenied       []string
	// HideHome is the real home to deny when opt-in secret hiding is on.
	// Empty leaves the profile unchanged. A workspace that is the home, or
	// that contains the home, is not denied.
	HideHome string
}

// seatbeltProfile builds the macOS Seatbelt SBPL profile for run_command.
// Writes are restricted to workspace, virtual sandbox HOME (excluding .ssh), and
// temp dirs. Sensitive credential paths (including ~/.ssh private keys) and
// personal home directories are denied, while safe SSH config/known_hosts
// literals and explicit --sandbox-ro paths are granted read-only access.
func seatbeltProfile(opts seatbeltOptions) string {
	ws := Canonical(opts.Workspace)
	vhome := ""
	if strings.TrimSpace(opts.SandboxHome) != "" {
		vhome = Canonical(opts.SandboxHome)
	}

	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString("(allow file-write*\n")
	b.WriteString(`    (subpath "` + sbplString(ws) + "\")\n")
	seenAllow := map[string]struct{}{ws: {}}
	for _, extra := range opts.Workspaces {
		c := Canonical(extra)
		if c == "" {
			continue
		}
		if _, ok := seenAllow[c]; ok {
			continue
		}
		seenAllow[c] = struct{}{}
		b.WriteString(`    (subpath "` + sbplString(c) + "\")\n")
	}
	if vhome != "" {
		b.WriteString(`    (subpath "` + sbplString(vhome) + "\")\n")
		seenAllow[vhome] = struct{}{}
	}
	for _, dir := range opts.TempDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		clean := Canonical(dir)
		if clean == "" || clean == "/" {
			continue
		}
		if _, ok := seenAllow[clean]; ok {
			continue
		}
		seenAllow[clean] = struct{}{}
		b.WriteString(`    (subpath "` + sbplString(clean) + "\")\n")
	}

	for _, lit := range []string{
		"/dev/null",
		"/dev/zero",
		"/dev/tty",
		"/dev/stdout",
		"/dev/stderr",
		"/dev/dtracehelper",
	} {
		b.WriteString(`    (literal "` + lit + "\")\n")
	}
	b.WriteString("    (subpath \"/dev/fd\"))\n")
	b.WriteString(`(deny file-write-unlink (literal "` + sbplString(ws) + "\"))\n")
	if vhome != "" {
		vssh := filepath.Join(vhome, ".ssh")
		b.WriteString(`(deny file-write* (subpath "` + sbplString(vssh) + "\"))\n")
	}
	b.WriteString("(deny file-read* file-write* (regex #\"^/dev/r?disk\"))\n")

	// Last rule wins: deny sensitive credential roots (including ~/.ssh private
	// keys), personal folders, and shell histories before selective read allowances.
	appendSeatbeltRule(&b, "deny", "file-read* file-write*", "subpath", expandSandboxPaths(opts.DenyPaths, ws, false))
	appendSeatbeltHomeHide(&b, opts, ws, vhome)
	appendSeatbeltRule(&b, "allow", "file-read-metadata", "literal", uniqueNonEmptyPaths(opts.SSHMetaDirs))
	appendSeatbeltRule(&b, "allow", "file-read*", "literal", uniqueNonEmptyPaths(opts.AllowReadLiterals))
	appendSeatbeltRule(&b, "allow", "file-read*", "subpath", expandSandboxPaths(opts.AllowReadSubpaths, ws, false))
	appendSeatbeltRule(&b, "deny", "file-write*", "subpath", filterWritableAncestors(expandSandboxPaths(opts.AllowReadSubpaths, ws, true), vhome))
	// Audit denials stay very last so even --sandbox-ro cannot expose the audit log.
	appendSeatbeltRule(&b, "deny", "file-read* file-write*", "subpath", expandSandboxPaths(opts.AuditDenied, ws, false))
	return b.String()
}

// appendSeatbeltHomeHide denies the real home, then re-allows the workspace,
// virtual home, and temp dirs when they sit inside it. Later rules still
// re-open safe SSH files and --sandbox-ro paths, and the audit deny stays last.
func appendSeatbeltHomeHide(b *strings.Builder, opts seatbeltOptions, ws, vhome string) {
	home, ok := realHomeHidePath(ws, opts.HideHome)
	if !ok {
		return
	}
	appendSeatbeltRule(b, "deny", "file-read* file-write*", "subpath", []string{home})
	var reopen []string
	if ws != "" && (ws == home || Within(ws, home)) {
		reopen = append(reopen, ws)
	}
	for _, extra := range opts.Workspaces {
		c := Canonical(extra)
		if c != "" && (c == home || Within(c, home)) {
			reopen = append(reopen, c)
		}
	}
	if vhome != "" && (vhome == home || Within(vhome, home)) {
		reopen = append(reopen, vhome)
	}
	for _, dir := range opts.TempDirs {
		c := Canonical(dir)
		if c == "" || c == "/" {
			continue
		}
		if c == home || Within(c, home) {
			reopen = append(reopen, c)
		}
	}
	appendSeatbeltRule(b, "allow", "file-read* file-write*", "subpath", uniqueNonEmptyPaths(reopen))
	if ws != "" && (ws == home || Within(ws, home)) {
		b.WriteString(`(deny file-write-unlink (literal "` + sbplString(ws) + "\"))\n")
	}
	if vhome != "" && (vhome == home || Within(vhome, home)) {
		vssh := filepath.Join(vhome, ".ssh")
		b.WriteString(`(deny file-write* (subpath "` + sbplString(vssh) + "\"))\n")
	}
}

func filterWritableAncestors(paths []string, vhome string) []string {
	if vhome == "" || len(paths) == 0 {
		return paths
	}
	var out []string
	for _, p := range paths {
		if p == vhome || Within(vhome, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func appendSeatbeltRule(b *strings.Builder, verb, ops, matcher string, paths []string) {
	if len(paths) == 0 {
		return
	}
	b.WriteString("(" + verb + " " + ops + "\n")
	for i, p := range paths {
		b.WriteString(`    (` + matcher + ` "` + sbplString(p) + `")`)
		if i == len(paths)-1 {
			b.WriteString(")\n")
		} else {
			b.WriteString("\n")
		}
	}
}

func uniqueNonEmptyPaths(paths []string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" || p == "/" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func sbplString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case 0, '\r', '\n':
			continue
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
