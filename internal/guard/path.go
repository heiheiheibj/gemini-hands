package guard

import (
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/luckfu/gemini-hands/internal/config"
)

var intRE = regexp.MustCompile(`^[+-]?[0-9]+$`)

const maxBrace = 64

var paramRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)([^}]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

var sensitiveRel = []string{
	// .ssh stays in this list so the command guard still refuses named paths
	// when the sandbox is off. The OS sandbox allows reads and denies writes;
	// see runtime partitionSSH.
	".ssh",
	".gnupg",
	".aws",
	".kube",
	".docker",
	".gemini",
	".azure",
	".password-store",
	filepath.Join(".config", "gh"),
	filepath.Join(".config", "gcloud"),
	filepath.Join(".config", "configstore"),
	filepath.Join(".config", "op"),
	filepath.Join(".local", "share", "keyrings"),
	".netrc",
	".git-credentials",
	".pypirc",
	".npmrc",
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

func homeSlash() string {
	home := homeDir()
	if home == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(home))
}

// IsSensitive reports whether path is a credential file or directory this
// process must not touch. Both the cleaned path and its symlink-resolved form
// are checked, matching guard.py.
func IsSensitive(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	candidates := []string{filepath.Clean(raw)}
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		candidates = append(candidates, resolved)
	}
	for _, candidate := range candidates {
		for _, root := range sensitiveRoots() {
			if samePath(candidate, root) || pathWithin(candidate, root) {
				return true
			}
		}
	}
	return false
}

// SensitiveRoots returns the sensitive credential paths and config directories
// that must never be exposed to tools or child commands.
func SensitiveRoots() []string {
	return sensitiveRoots()
}

func sensitiveRoots() []string {
	home := homeDir()
	raws := []string{config.Dir()}
	if home != "" {
		for _, rel := range sensitiveRel {
			raws = append(raws, filepath.Join(home, rel))
		}
	}
	var roots []string
	seen := map[string]struct{}{}
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		roots = append(roots, clean)
	}
	for _, raw := range raws {
		add(raw)
		if resolved, err := filepath.EvalSymlinks(raw); err == nil {
			add(resolved)
		}
	}
	return roots
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	return strings.EqualFold(a, b) && filepath.Separator == '\\'
}

func pathWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	if rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func expandBraces(word string) ([]string, error) {
	results, err := expandBracesInner(word)
	if err != nil {
		return nil, err
	}
	if len(results) > maxBrace {
		return nil, parseErr("brace expansion too large to inspect safely")
	}
	return results, nil
}

func expandBracesInner(word string) ([]string, error) {
	for i := 0; i < len(word); i++ {
		if word[i] != '{' {
			continue
		}
		if i > 0 && word[i-1] == '$' {
			continue
		}
		options, end, ok := splitBraceGroup(word, i)
		if !ok {
			continue
		}
		prefix := word[:i]
		suffix := word[end:]
		var expanded []string
		for _, option := range options {
			inner, err := expandBracesInner(prefix + option + suffix)
			if err != nil {
				return nil, err
			}
			expanded = append(expanded, inner...)
			if len(expanded) > maxBrace {
				return nil, parseErr("brace expansion too large to inspect safely")
			}
		}
		return expanded, nil
	}
	return []string{word}, nil
}

func splitBraceGroup(word string, open int) ([]string, int, bool) {
	depth := 0
	var parts []string
	start := open + 1
	hasComma := false
	for i := open; i < len(word); i++ {
		switch word[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				if !hasComma {
					return nil, 0, false
				}
				parts = append(parts, word[start:i])
				return parts, i + 1, true
			}
		case ',':
			if depth == 1 {
				hasComma = true
				parts = append(parts, word[start:i])
				start = i + 1
			}
		}
	}
	return nil, 0, false
}

func expandKnownParams(text, workspace string) (string, bool) {
	if strings.Contains(text, "%") {
		text = expandWindowsHomePercent(text)
	}
	if !strings.Contains(text, "$") {
		return text, true
	}
	ok := true
	out := paramRE.ReplaceAllStringFunc(text, func(match string) string {
		sub := paramRE.FindStringSubmatch(match)
		name := sub[1]
		op := ""
		if name != "" {
			op = sub[2]
		} else {
			name = sub[3]
		}
		if name != "HOME" && name != "PWD" && name != "OLDPWD" {
			return match
		}
		if name == "OLDPWD" {
			ok = false
			return match
		}
		value := homeSlash()
		if name == "PWD" && workspace != "" {
			value = filepath.ToSlash(filepath.Clean(workspace))
		}
		replaced, err := applyParamOp(value, op)
		if err != nil {
			ok = false
			return match
		}
		return replaced
	})
	if !ok {
		return "", false
	}
	return out, true
}

func applyParamOp(value, operation string) (string, error) {
	switch {
	case operation == "":
		return value, nil
	case strings.HasPrefix(operation, ":-"), strings.HasPrefix(operation, "-"):
		return value, nil
	case strings.HasPrefix(operation, ":"):
		return substring(value, operation)
	case strings.HasPrefix(operation, "##"):
		return removeAffix(value, operation[2:], true, true), nil
	case strings.HasPrefix(operation, "#"):
		return removeAffix(value, operation[1:], true, false), nil
	case strings.HasPrefix(operation, "%%"):
		return removeAffix(value, operation[2:], false, true), nil
	case strings.HasPrefix(operation, "%"):
		return removeAffix(value, operation[1:], false, false), nil
	default:
		return "", parseErr("unsupported parameter operation")
	}
}

func substring(value, operation string) (string, error) {
	body := operation[1:]
	offsetText := body
	lengthText := ""
	hasLength := false
	if i := strings.IndexByte(body, ':'); i >= 0 {
		offsetText = body[:i]
		lengthText = body[i+1:]
		hasLength = true
	}
	offset, err := paramInt(offsetText, 0, true)
	if err != nil {
		return "", err
	}
	runes := []rune(value)
	if offset < 0 {
		offset = len(runes) + offset
		if offset < 0 {
			offset = 0
		}
	}
	if offset > len(runes) {
		offset = len(runes)
	}
	if !hasLength || strings.TrimSpace(lengthText) == "" {
		return string(runes[offset:]), nil
	}
	length, err := paramInt(lengthText, 0, false)
	if err != nil {
		return "", err
	}
	if length < 0 {
		return "", parseErr("negative substring length")
	}
	end := offset + length
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[offset:end]), nil
}

func paramInt(text string, fallback int, allowEmpty bool) (int, error) {
	stripped := strings.TrimSpace(text)
	if stripped == "" {
		if allowEmpty {
			return fallback, nil
		}
		return 0, parseErr("missing integer")
	}
	if !intRE.MatchString(stripped) {
		return 0, parseErr("not an integer")
	}
	n, err := strconv.Atoi(stripped)
	if err != nil {
		return 0, parseErr("not an integer")
	}
	return n, nil
}

func removeAffix(value, pattern string, prefix, longest bool) string {
	if pattern == "" {
		return value
	}
	re := regexp.MustCompile("^" + globToRegex(pattern) + "$")
	runes := []rune(value)
	if prefix {
		ends := []int{}
		for end := 0; end <= len(runes); end++ {
			if re.MatchString(string(runes[:end])) {
				ends = append(ends, end)
			}
		}
		if len(ends) == 0 {
			return value
		}
		end := ends[0]
		if longest {
			end = ends[len(ends)-1]
		}
		return string(runes[end:])
	}
	starts := []int{}
	for start := 0; start <= len(runes); start++ {
		if re.MatchString(string(runes[start:])) {
			starts = append(starts, start)
		}
	}
	if len(starts) == 0 {
		return value
	}
	start := starts[len(starts)-1]
	if longest {
		start = starts[0]
	}
	return string(runes[:start])
}

func globToRegex(pattern string) string {
	var b strings.Builder
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	return b.String()
}

func isHomeWord(text string) bool {
	return text == "~" || text == "$HOME" || text == "${HOME}"
}

func isDangerousPath(raw, workspace string) bool {
	text := strings.TrimSpace(raw)
	if text == "" {
		return false
	}
	expanded, ok := expandKnownParams(text, workspace)
	if !ok {
		return true
	}
	text = strings.TrimSpace(expanded)
	if text == "" {
		return false
	}
	if paramRE.MatchString(text) {
		return true
	}
	for len(text) > 1 && strings.HasSuffix(text, "/") {
		text = text[:len(text)-1]
	}
	if text == "/" || text == "*" || text == "." || text == ".." || text == "/*" || isHomeWord(text) {
		return true
	}
	for strings.HasSuffix(text, "/*") {
		text = strings.TrimSuffix(text, "/*")
		if text == "" {
			text = "/"
		}
	}
	if text == "/" || text == "*" || text == "." || text == ".." || isHomeWord(text) {
		return true
	}
	if strings.HasPrefix(text, "~") {
		head, rest, hasSep := strings.Cut(text, "/")
		switch head {
		case "~+":
			if !hasSep || rest == "" || rest == "*" {
				return true
			}
			return isDangerousPath(rest, workspace)
		case "~-":
			if !hasSep || rest == "" || rest == "*" {
				return true
			}
			norm := path.Clean(rest)
			return norm == "." || norm == ".." || norm == "*" || strings.HasPrefix(norm, "../")
		default:
			if !hasSep || rest == "" || rest == "*" {
				return true
			}
			norm := path.Clean(rest)
			return norm == "." || norm == ".." || norm == "*" || strings.HasPrefix(norm, "../")
		}
	}
	for _, home := range []string{"$HOME", "${HOME}"} {
		prefix := home + "/"
		if strings.HasPrefix(text, prefix) {
			rest := text[len(prefix):]
			if rest == "" || rest == "*" {
				return true
			}
			norm := path.Clean(rest)
			return norm == "." || norm == ".." || norm == "*" || strings.HasPrefix(norm, "../")
		}
	}
	if strings.HasPrefix(text, "/") || isWindowsDriveSlash(text) {
		return isDangerousAbsolute(text)
	}
	norm := path.Clean(text)
	if norm == "/" || norm == "." || norm == ".." || norm == "*" {
		return true
	}
	parts := strings.Split(norm, "/")
	allDots := true
	for _, part := range parts {
		if part != ".." {
			allDots = false
			break
		}
	}
	if allDots {
		return true
	}
	if strings.HasPrefix(norm, "../") {
		base := workspace
		if base == "" {
			base = homeSlash()
		} else {
			base = filepath.ToSlash(filepath.Clean(base))
		}
		resolved := path.Clean(path.Join(base, norm))
		if isDangerousAbsolute(resolved) {
			return true
		}
	}
	return false
}

func isDangerousAbsolute(p string) bool {
	normalized := path.Clean(p)
	var parts []string
	for _, part := range strings.Split(normalized, "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if isWindowsDriveSlash(normalized) {
		if len(parts) <= 2 {
			return true
		}
		if len(parts) == 3 && strings.EqualFold(parts[1], "Users") {
			return true
		}
		return strings.EqualFold(normalized, path.Clean(homeSlash()))
	}
	if len(parts) <= 1 {
		return true
	}
	if len(parts) == 2 && (parts[0] == "home" || parts[0] == "Users") {
		return true
	}
	return normalized == path.Clean(homeSlash())
}

func asConcretePath(text, workspace string) string {
	expanded, ok := expandKnownParams(strings.TrimSpace(text), workspace)
	if !ok || expanded == "" || strings.HasPrefix(expanded, "-") {
		return ""
	}
	if strings.HasPrefix(expanded, "~") {
		head, rest, hasSep := strings.Cut(expanded, "/")
		var base string
		switch head {
		case "~":
			base = homeSlash()
		case "~+":
			if workspace != "" {
				base = filepath.ToSlash(filepath.Clean(workspace))
			} else {
				base = homeSlash()
			}
		default:
			name := strings.TrimPrefix(head, "~")
			if name == "" {
				return ""
			}
			// ~user is resolved by the caller only when the account exists.
			// A lookup miss means the word is not a concrete path.
			accountHome := lookupHome(name)
			if accountHome == "" || accountHome == head {
				return ""
			}
			base = filepath.ToSlash(filepath.Clean(accountHome))
		}
		if base == "" {
			return ""
		}
		target := base
		if hasSep {
			target = path.Clean(path.Join(base, rest))
		}
		return target
	}
	if strings.HasPrefix(expanded, "/") || isWindowsDriveSlash(expanded) {
		return path.Clean(expanded)
	}
	if strings.HasPrefix(expanded, "$") {
		return ""
	}
	if strings.Contains(expanded, "/") || strings.HasPrefix(expanded, ".") {
		base := workspace
		if base == "" {
			base = homeSlash()
		} else {
			base = filepath.ToSlash(filepath.Clean(base))
		}
		return path.Clean(path.Join(base, expanded))
	}
	return ""
}

func lookupHome(name string) string {
	account, err := user.Lookup(name)
	if err != nil {
		return ""
	}
	return account.HomeDir
}

func isWindowsDriveSlash(p string) bool {
	if len(p) < 3 || p[1] != ':' || p[2] != '/' {
		return false
	}
	c := p[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func expandWindowsHomePercent(s string) string {
	home := homeSlash()
	if home == "" {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); {
		if len(s)-i >= len("%USERPROFILE%") && strings.EqualFold(s[i:i+len("%USERPROFILE%")], "%USERPROFILE%") {
			out.WriteString(home)
			i += len("%USERPROFILE%")
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}
