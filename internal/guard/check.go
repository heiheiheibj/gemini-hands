package guard

import (
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/luckfu/gemini-hands/internal/toolerr"
)

const maxDepth = 4

var (
	wrappers = map[string]struct{}{
		"sudo": {}, "doas": {}, "env": {}, "nohup": {}, "time": {}, "nice": {},
		"ionice": {}, "command": {}, "exec": {}, "builtin": {}, "xargs": {},
		"timeout": {}, "busybox": {}, "stdbuf": {}, "setsid": {}, "chroot": {},
		"unshare": {}, "strace": {}, "ltrace": {}, "caffeinate": {}, "watch": {},
	}
	wrapperFlagArgs = map[string]map[string]struct{}{
		"sudo":    setOf("-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U"),
		"doas":    setOf("-u", "-C"),
		"env":     setOf("-u", "--unset", "-C", "--chdir", "-S", "--split-string"),
		"nice":    setOf("-n", "--adjustment"),
		"ionice":  setOf("-c", "-n", "-p", "-P", "-u"),
		"timeout": setOf("-k", "--kill-after", "-s", "--signal"),
		"stdbuf":  setOf("-i", "--input", "-o", "--output", "-e", "--error"),
		"xargs":   setOf("-I", "-n", "-P", "-L", "-d", "-E", "-a", "-s"),
		"watch":   setOf("-n", "--interval"),
	}
	wrapperPositionals = map[string]int{
		"timeout": 1,
		"chroot":  1,
	}
	shells = map[string]struct{}{
		"sh": {}, "bash": {}, "zsh": {}, "dash": {}, "ksh": {}, "fish": {},
	}
	powerCmds = map[string]struct{}{
		"shutdown": {}, "reboot": {}, "halt": {}, "poweroff": {},
	}
	diskutilErase = map[string]struct{}{
		"erasedisk": {}, "erasevolume": {}, "zerodisk": {}, "randomdisk": {},
		"secureerase": {}, "partitiondisk": {}, "reformat": {},
	}
	gitExecEnv = map[string]struct{}{
		"GIT_SSH_COMMAND": {}, "GIT_EDITOR": {}, "GIT_SEQUENCE_EDITOR": {},
		"GIT_PAGER": {}, "GIT_EXTERNAL_DIFF": {},
	}
	findExecFlags = map[string]struct{}{
		"-exec": {}, "-execdir": {}, "-ok": {}, "-okdir": {},
	}
	findDangerous = map[string]struct{}{
		"rm": {}, "unlink": {}, "shred": {}, "chmod": {}, "chown": {}, "chgrp": {},
	}
	gitCmdKeys = map[string]struct{}{
		"core.sshcommand": {}, "core.editor": {}, "core.pager": {},
		"core.fsmonitor": {}, "core.askpass": {}, "sequence.editor": {},
		"diff.external": {}, "gpg.program": {}, "sendemail.sendmailcmd": {},
	}
	gitCmdSuffixes = []string{".cmd", ".clean", ".smudge", ".textconv"}
)

var (
	redirPrefix = regexp.MustCompile(`^(?:\d*(?:<<<|<<|>>|<>|<|>)|&>>|&>)`)
	redirToken  = regexp.MustCompile(`^(?:\d*(?:<<<|<<|>>|<>|<|>)|&>>|&>)$`)
	positional  = regexp.MustCompile(`\$\{?[0-9*@]`)
)

func setOf(items ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		out[item] = struct{}{}
	}
	return out
}

func has(set map[string]struct{}, key string) bool {
	_, ok := set[key]
	return ok
}

// Refuse rejects a destructive command unless confirm is true.
// The message matches the Python guard so a client can ask the user and retry.
func Refuse(command string, confirm bool, workspace string) error {
	if confirm {
		return nil
	}
	reason := DestructiveReason(command, workspace)
	if reason == "" {
		return nil
	}
	return toolerr.Newf(
		"Refused a destructive command (%s). Ask the user in the chat, then retry the same command with Confirm set to true. Command: %s",
		reason, command,
	)
}

// DestructiveReason returns a short reason when command looks destructive or
// cannot be parsed safely. An empty reason means the command may run.
// workspace is the run_command directory; an empty workspace means "no
// workspace", matching a None workspace in the Python guard.
func DestructiveReason(command, workspace string) string {
	return destructiveForOS(command, 0, workspace, runtime.GOOS)
}

func destructive(command string, depth int, workspace string) string {
	return destructiveForOS(command, depth, workspace, runtime.GOOS)
}

func destructiveForOS(command string, depth int, workspace string, goos string) string {
	if depth > maxDepth {
		return "command nesting too deep to inspect safely"
	}
	if goos == "windows" {
		if reason := windowsCommandReason(command, homeDir()); reason != "" {
			return reason
		}
	}
	posixInput := command
	if goos == "windows" {
		posixInput = windowsBackslashToSlashKeepEscapedQuote(command)
	}
	normalized, err := expandANSI(posixInput)
	if err != nil && goos == "windows" && strings.Contains(command, `\"`) {
		posixInput = strings.ReplaceAll(command, `\`, "/")
		normalized, err = expandANSI(posixInput)
	}
	if err != nil {
		return parseReason(err)
	}
	subs, err := extractSubs(normalized)
	if err != nil {
		return parseReason(err)
	}
	for _, inner := range subs {
		if reason := destructiveForOS(inner, depth+1, workspace, goos); reason != "" {
			return reason
		}
	}
	pipes, err := pipelines(normalized)
	if err != nil && goos == "windows" && strings.Contains(command, `\"`) {
		if alt, altErr := expandANSI(strings.ReplaceAll(command, `\`, "/")); altErr == nil {
			pipes, err = pipelines(alt)
		}
	}
	if err != nil {
		return parseReason(err)
	}
	for _, pipe := range pipes {
		for i, stage := range pipe {
			reason, stageErr := checkStage(stage, depth, workspace, pipe[:i])
			if stageErr != nil {
				return parseReason(stageErr)
			}
			if reason != "" {
				return reason
			}
		}
	}
	return ""
}

// windowsBackslashToSlashKeepEscapedQuote converts Windows path backslashes to '/'
// for POSIX guard inspection while preserving single-quoted literals (so POSIX
// escapes like `printf '/\n/tmp'` and `'\x2f'` stay intact) and keeping \"
// intact so escaped quotes inside `powershell -Command "echo \"hi\""` still parse cleanly.
func windowsBackslashToSlashKeepEscapedQuote(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			b.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			b.WriteByte(ch)
			continue
		}
		if ch == '\\' && !inSingle {
			if i+1 < len(s) && s[i+1] == '"' {
				b.WriteByte('\\')
				b.WriteByte('"')
				i++
				continue
			}
			b.WriteByte('/')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func checkStage(words []string, depth int, workspace string, upstream [][]string) (string, error) {
	words, extra, usedXargs, xargsReplace, assignments, xargsFromFile, err := stripWrappers(words)
	if err != nil {
		return "", err
	}
	for _, script := range extra {
		if reason := destructive(script, depth+1, workspace); reason != "" {
			return reason, nil
		}
	}
	if reason := gitEnvReason(assignments, depth, workspace); reason != "" {
		return reason, nil
	}
	redirs, rest := extractLeadingRedirs(words)
	words = rest
	if len(redirs) > 0 {
		sensitive, sensErr := sensitiveWords(redirs, workspace)
		if sensErr != nil {
			return "", sensErr
		}
		if sensitive != "" {
			return sensitive, nil
		}
	}
	if len(words) == 0 {
		return hereStringReason(redirs, depth, workspace), nil
	}
	variants, err := expandBraces(words[0])
	if err != nil {
		return "", err
	}
	args := append(append([]string{}, words[1:]...), redirs...)
	if len(variants) > 1 {
		for _, variant := range variants {
			reason, err := checkCommand(variant, args, depth+1, workspace, upstream, usedXargs, xargsReplace, xargsFromFile)
			if err != nil || reason != "" {
				return reason, err
			}
		}
		return "", nil
	}
	return checkCommand(variants[0], args, depth, workspace, upstream, usedXargs, xargsReplace, xargsFromFile)
}

func checkCommand(rawName string, args []string, depth int, workspace string, upstream [][]string, usedXargs bool, xargsReplace string, xargsFromFile bool) (string, error) {
	if depth > maxDepth {
		return "command nesting too deep to inspect safely", nil
	}
	name := path.Base(rawName)
	if name == "export" || name == "declare" || name == "typeset" || name == "local" {
		exported := map[string]string{}
		for _, arg := range args {
			if strings.Contains(arg, "=") && !strings.HasPrefix(arg, "-") {
				key, value, _ := strings.Cut(arg, "=")
				if isIdentifier(key) {
					exported[key] = value
				}
			}
		}
		if reason := gitEnvReason(exported, depth, workspace); reason != "" {
			return reason, nil
		}
	}
	if xargsFromFile && xargsFileRisky(name) {
		return "xargs reads targets from a file", nil
	}
	if usedXargs && len(upstream) > 0 {
		if reason := checkXargs(name, args, xargsReplace, upstream, depth, workspace); reason != "" {
			return reason, nil
		}
	}
	if has(shells, name) || name == "eval" {
		return shellReason(name, args, depth, workspace, upstream, usedXargs)
	}
	if reason := commandReason(name, args, depth, workspace); reason != "" {
		return reason, nil
	}
	return sensitiveWords(append([]string{name}, args...), workspace)
}

func extractLeadingRedirs(words []string) ([]string, []string) {
	var redirs []string
	index := 0
	for index < len(words) {
		token := words[index]
		if redirToken.MatchString(token) {
			redirs = append(redirs, token)
			if index+1 < len(words) {
				redirs = append(redirs, words[index+1])
				index += 2
			} else {
				index++
			}
			continue
		}
		if redirPrefix.MatchString(token) {
			redirs = append(redirs, token)
			index++
			continue
		}
		break
	}
	return redirs, words[index:]
}

func commandReason(name string, args []string, depth int, workspace string) string {
	if strings.HasPrefix(name, "mkfs") || name == "wipefs" || name == "fdisk" || name == "sfdisk" || name == "parted" {
		return name + " rewrites disks"
	}
	if has(powerCmds, name) {
		return name + " stops the machine"
	}
	if name == "dd" {
		for _, arg := range args {
			if strings.HasPrefix(arg, "of=") {
				return "dd writes raw data"
			}
		}
	}
	if name == "diskutil" {
		for _, arg := range args {
			if has(diskutilErase, strings.ToLower(arg)) {
				return "diskutil erases a disk"
			}
		}
	}
	if name == "rm" && hasFlag(args, "r", "recursive") && dangerousTargets(args, workspace) {
		return "recursive rm on a top-level or home path"
	}
	if (name == "chmod" || name == "chown" || name == "chgrp") && hasFlag(args, "R", "recursive") && dangerousTargets(args, workspace) {
		return "recursive " + name + " on a top-level or home path"
	}
	if name == "find" {
		return findReason(args, depth, workspace)
	}
	if name == "git" {
		return gitReason(args, depth, workspace)
	}
	return ""
}

func checkXargs(name string, args []string, replaceStr string, upstream [][]string, depth int, workspace string) string {
	recursiveRM := name == "rm" && hasFlag(args, "r", "recursive")
	recursivePerm := (name == "chmod" || name == "chown" || name == "chgrp") && hasFlag(args, "R", "recursive")
	plain := has(findDangerous, name)
	if !recursiveRM && !recursivePerm && !plain {
		return ""
	}
	var targets []string
	dangerousFind := false
	opaque := false
	for _, stage := range upstream {
		stripped, _, _, _, _, _, err := stripWrappers(stage)
		if err != nil || len(stripped) == 0 {
			opaque = true
			continue
		}
		producer := path.Base(stripped[0])
		pargs := stripped[1:]
		switch producer {
		case "echo", "printf":
			decode := producer == "printf" || (producer == "echo" && contains(pargs, "-e"))
			start := 0
			if producer == "printf" && len(pargs) > 0 && strings.Contains(pargs[0], "%") {
				start = 1
			}
			for _, rawArg := range pargs[start:] {
				if producer == "echo" && (rawArg == "-n" || rawArg == "-e" || rawArg == "-E") {
					continue
				}
				text := rawArg
				if decode {
					text = decodeCEscapes(rawArg)
				}
				for _, piece := range regexp.MustCompile(`[\s\x00]+`).Split(text, -1) {
					if piece != "" {
						targets = append(targets, piece)
					}
				}
			}
		case "find":
			roots := findRoots(pargs)
			targets = append(targets, roots...)
			if dangerousTargets(roots, workspace) {
				dangerousFind = true
			}
		default:
			opaque = true
		}
	}
	if plain && dangerousFind {
		return "piped find on a top-level or home path into xargs " + name
	}
	if recursiveRM || recursivePerm {
		if len(targets) > 0 {
			var substituted []string
			if replaceStr != "" {
				for _, target := range targets {
					for _, arg := range args {
						substituted = append(substituted, strings.ReplaceAll(arg, replaceStr, target))
					}
				}
			} else {
				substituted = append(append([]string{}, args...), targets...)
			}
			if dangerousTargets(substituted, workspace) {
				return "piped xargs " + name + " on a top-level or home path"
			}
		}
		if opaque {
			return "piped xargs recursive " + name + " with dynamic stdin targets"
		}
	}
	return ""
}

func findReason(args []string, depth int, workspace string) string {
	roots := findRoots(args)
	dangerousRoot := dangerousTargets(roots, workspace)
	if contains(args, "-delete") && dangerousRoot {
		return "find -delete on a top-level or home path"
	}
	for _, sub := range findExecCommands(args) {
		stripped, _, _, _, _, _, err := stripWrappers(sub)
		if err == nil && len(stripped) > 0 {
			execName := path.Base(stripped[0])
			if dangerousRoot && (has(findDangerous, execName) || has(shells, execName)) {
				return "find -exec " + execName + " on a top-level or home path"
			}
		}
		if anyContains(sub, "{}") {
			for _, root := range roots {
				concrete := make([]string, len(sub))
				for i, token := range sub {
					concrete[i] = strings.ReplaceAll(token, "{}", root)
				}
				reason, err := checkStage(concrete, depth+1, workspace, nil)
				if err != nil {
					return parseReason(err)
				}
				if reason != "" {
					return reason
				}
			}
		} else {
			reason, err := checkStage(sub, depth+1, workspace, nil)
			if err != nil {
				return parseReason(err)
			}
			if reason != "" {
				return reason
			}
		}
	}
	return ""
}

func findExecCommands(args []string) [][]string {
	var commands [][]string
	for i := 0; i < len(args); i++ {
		if !has(findExecFlags, args[i]) {
			continue
		}
		i++
		var sub []string
		for i < len(args) && args[i] != ";" && args[i] != "+" {
			sub = append(sub, args[i])
			i++
		}
		if len(sub) > 0 {
			commands = append(commands, sub)
		}
	}
	return commands
}

func stripWrappers(words []string) ([]string, []string, bool, string, map[string]string, bool, error) {
	index := 0
	var extra []string
	usedXargs := false
	xargsReplace := ""
	assignments := map[string]string{}
	xargsFromFile := false
	for index < len(words) {
		word := words[index]
		if strings.Contains(word, "=") && !strings.HasPrefix(word, "-") {
			key, value, _ := strings.Cut(word, "=")
			if isIdentifier(key) {
				assignments[key] = value
				index++
				continue
			}
		}
		wrapper := path.Base(word)
		if !has(wrappers, wrapper) {
			break
		}
		if wrapper == "xargs" {
			usedXargs = true
		}
		index++
		flagArgs := wrapperFlagArgs[wrapper]
		for index < len(words) && strings.HasPrefix(words[index], "-") {
			flag := words[index]
			index++
			if flag == "--" {
				break
			}
			if wrapper == "xargs" && flag == "--arg-file" && index < len(words) {
				xargsFromFile = true
				index++
				continue
			}
			if wrapper == "xargs" && strings.HasPrefix(flag, "--arg-file=") {
				xargsFromFile = true
				continue
			}
			if wrapper == "xargs" && strings.HasPrefix(flag, "-I") && len(flag) > 2 {
				xargsReplace = flag[2:]
				continue
			}
			if wrapper == "xargs" && strings.HasPrefix(flag, "--replace=") {
				xargsReplace = strings.SplitN(flag, "=", 2)[1]
				continue
			}
			if wrapper == "xargs" && (flag == "-i" || flag == "--replace") {
				xargsReplace = "{}"
				continue
			}
			if wrapper == "env" && strings.HasPrefix(flag, "--split-string=") {
				extra = append(extra, strings.SplitN(flag, "=", 2)[1])
				continue
			}
			if has(flagArgs, flag) && index < len(words) {
				if wrapper == "env" && (flag == "-S" || flag == "--split-string") {
					extra = append(extra, words[index])
				}
				if wrapper == "xargs" && flag == "-I" {
					xargsReplace = words[index]
				}
				if wrapper == "xargs" && flag == "-a" {
					xargsFromFile = true
				}
				index++
			}
		}
		for n := 0; n < wrapperPositionals[wrapper]; n++ {
			if index < len(words) {
				index++
			}
		}
	}
	return words[index:], extra, usedXargs, xargsReplace, assignments, xargsFromFile, nil
}

func splitShell(name string, args []string) (string, []string) {
	if name == "eval" {
		if len(args) == 0 {
			return "", nil
		}
		return strings.Join(args, " "), nil
	}
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg[1:], "c") && i+1 < len(args) {
			return args[i+1], args[i+2:]
		}
	}
	return "", nil
}

func shellReason(name string, args []string, depth int, workspace string, upstream [][]string, usedXargs bool) (string, error) {
	if reason := hereStringReason(args, depth, workspace); reason != "" {
		return reason, nil
	}
	script, positionals := splitShell(name, args)
	if len(upstream) > 0 && (script == "" || usedXargs) {
		return "shell reads its script or arguments from a pipe", nil
	}
	if script == "" {
		return sensitiveWords(args, workspace)
	}
	hides := script == "$" || (name == "eval" && anyDollar(args)) || scriptHidesSubstitution(script)
	if hides {
		return "shell script is built by command substitution", nil
	}
	if reason := destructive(script, depth+1, workspace); reason != "" {
		return reason, nil
	}
	if positional.MatchString(script) {
		for _, arg := range positionals {
			sensitive, err := sensitiveWords([]string{arg}, workspace)
			if err != nil {
				return "", err
			}
			if isDangerousPath(arg, workspace) || sensitive != "" {
				return "shell positional parameter is a top-level, home, or sensitive path", nil
			}
		}
	}
	return sensitiveWords(append([]string{script}, positionals...), workspace)
}

func hereStringReason(args []string, depth int, workspace string) string {
	for i, arg := range args {
		var body string
		hasBody := false
		if arg == "<<<" {
			hasBody = true
			if i+1 < len(args) {
				body = args[i+1]
			}
		} else if strings.HasPrefix(arg, "<<<") {
			hasBody = true
			body = arg[3:]
		}
		if !hasBody {
			continue
		}
		if body == "" {
			return "shell here-string could not be inspected safely"
		}
		if reason := destructive(body, depth+1, workspace); reason != "" {
			return reason
		}
	}
	return ""
}

func scriptHidesSubstitution(script string) bool {
	return strings.Contains(stripArithmetic(script), "$(") || strings.Contains(script, "`")
}

func stripArithmetic(script string) string {
	var out strings.Builder
	index := 0
	for index < len(script) {
		if strings.HasPrefix(script[index:], "$((") {
			end := matchingParen(script, index+2)
			if end < 0 {
				out.WriteByte(script[index])
				index++
				continue
			}
			out.WriteByte('0')
			index = end
			continue
		}
		out.WriteByte(script[index])
		index++
	}
	return out.String()
}

func matchingParen(text string, open int) int {
	depth := 0
	for index := open; index < len(text); index++ {
		switch text[index] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return index + 1
			}
		}
	}
	return -1
}

func xargsFileRisky(name string) bool {
	return has(shells, name) || name == "eval" || has(findDangerous, name)
}

func gitEnvReason(assignments map[string]string, depth int, workspace string) string {
	for name := range gitExecEnv {
		value, ok := assignments[name]
		if !ok {
			continue
		}
		if reason := destructive(value, depth+1, workspace); reason != "" {
			return reason
		}
	}
	rawCount := assignments["GIT_CONFIG_COUNT"]
	count, err := strconv.Atoi(rawCount)
	if err != nil || rawCount == "" || strings.TrimLeft(rawCount, "0123456789") != "" {
		return ""
	}
	if count > 64 {
		return "git config environment is too large to inspect safely"
	}
	for n := 0; n < count; n++ {
		key := assignments["GIT_CONFIG_KEY_"+strconv.Itoa(n)]
		value := assignments["GIT_CONFIG_VALUE_"+strconv.Itoa(n)]
		if reason := gitConfigReason(key+"="+value, depth, workspace); reason != "" {
			return reason
		}
	}
	return ""
}

func sensitiveWords(words []string, workspace string) (string, error) {
	for _, word := range words {
		variants, err := expandBraces(word)
		if err != nil {
			return "", parseErr("brace expansion")
		}
		for _, variant := range variants {
			pieces := []string{variant}
			stripped := redirPrefix.ReplaceAllString(variant, "")
			if stripped != "" && stripped != variant {
				pieces = append(pieces, stripped)
			}
			if strings.Contains(variant, "=") {
				_, value, _ := strings.Cut(variant, "=")
				pieces = append(pieces, value)
			}
			for _, piece := range pieces {
				concrete := asConcretePath(piece, workspace)
				if concrete != "" && IsSensitive(concrete) {
					return "command touches a sensitive credential path", nil
				}
			}
		}
	}
	return "", nil
}

func hasFlag(args []string, short, long string) bool {
	for _, raw := range args {
		if raw == "--" {
			break
		}
		variants, err := expandBraces(raw)
		if err != nil {
			return false
		}
		for _, arg := range variants {
			if arg == "--"+long {
				return true
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(strings.ToLower(arg[1:]), strings.ToLower(short)) {
				return true
			}
		}
	}
	return false
}

func dangerousTargets(args []string, workspace string) bool {
	after := false
	for _, raw := range args {
		if !after && raw == "--" {
			after = true
			continue
		}
		if !after && strings.HasPrefix(raw, "-") && raw != "-" {
			continue
		}
		variants, err := expandBraces(raw)
		if err != nil {
			return true
		}
		for _, expanded := range variants {
			if isDangerousPath(expanded, workspace) {
				return true
			}
		}
	}
	return false
}

func findRoots(args []string) []string {
	var roots []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") || arg == "(" || arg == "!" || arg == ")" {
			break
		}
		roots = append(roots, arg)
	}
	if len(roots) == 0 {
		return []string{"."}
	}
	return roots
}

func gitReason(args []string, depth int, workspace string) string {
	rest := append([]string{}, args...)
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		flag := rest[0]
		if flag == "-c" && len(rest) >= 2 {
			if reason := gitConfigReason(rest[1], depth, workspace); reason != "" {
				return reason
			}
			rest = rest[2:]
			continue
		}
		if strings.HasPrefix(flag, "-c") && len(flag) > 2 {
			if reason := gitConfigReason(flag[2:], depth, workspace); reason != "" {
				return reason
			}
			rest = rest[1:]
			continue
		}
		if flag == "-C" || flag == "--git-dir" || flag == "--work-tree" || flag == "--namespace" {
			if len(rest) >= 2 {
				rest = rest[2:]
				continue
			}
		}
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return ""
	}
	sub, tail := rest[0], rest[1:]
	if sub == "reset" && contains(tail, "--hard") {
		return "git reset --hard discards local changes"
	}
	if sub == "clean" {
		for _, arg := range tail {
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "f") {
				return "git clean -f deletes untracked files"
			}
		}
		if contains(tail, "--force") {
			return "git clean --force deletes untracked files"
		}
	}
	if sub == "push" {
		for _, arg := range tail {
			if arg == "-f" || arg == "--force" || strings.HasPrefix(arg, "--force=") || strings.HasPrefix(arg, "+") {
				if arg == "--force-with-lease" || strings.HasPrefix(arg, "--force-with-lease") {
					continue
				}
				if arg == "-f" || arg == "--force" || strings.HasPrefix(arg, "--force=") {
					return "git push --force rewrites remote history"
				}
				if strings.HasPrefix(arg, "+") {
					return "git push +ref rewrites remote history"
				}
			}
		}
	}
	return ""
}

func gitConfigReason(pair string, depth int, workspace string) string {
	key, value, ok := strings.Cut(pair, "=")
	if !ok {
		return ""
	}
	lowered := strings.ToLower(strings.TrimSpace(key))
	val := strings.TrimSpace(value)
	if strings.HasPrefix(val, "!") {
		return destructive(val[1:], depth+1, workspace)
	}
	if strings.HasPrefix(lowered, "alias.") {
		return destructive("git "+val, depth+1, workspace)
	}
	if has(gitCmdKeys, lowered) || strings.HasPrefix(lowered, "pager.") || hasSuffix(lowered, gitCmdSuffixes) {
		return destructive(val, depth+1, workspace)
	}
	return ""
}

func hasSuffix(value string, suffixes []string) bool {
	for _, suffix := range suffixes {
		if strings.HasSuffix(value, suffix) {
			return true
		}
	}
	return false
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func anyContains(items []string, needle string) bool {
	for _, item := range items {
		if strings.Contains(item, needle) {
			return true
		}
	}
	return false
}

func anyDollar(args []string) bool {
	for _, arg := range args {
		if arg == "$" || strings.HasSuffix(arg, "$") {
			return true
		}
	}
	return false
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
				return false
			}
			continue
		}
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// WindowsCommandReason flags cmd.exe forms the bash guard does not see.
// DestructiveReason calls it only on Windows. Tests call it directly.
func WindowsCommandReason(command, home string) string {
	return windowsCommandReason(command, home)
}

func windowsCommandReason(command, home string) string {
	// cmd.exe does not treat backslash as an escape, so this scan stays off
	// the bash tokenizer used for the rest of the guard.
	home = strings.TrimRight(filepathToSlash(home), "/")
	for _, stage := range splitCmdStages(command) {
		if len(stage) == 0 {
			continue
		}
		name := strings.ToLower(path.Base(stage[0]))
		args := stage[1:]
		switch name {
		case "format", "diskpart":
			return name + " rewrites disks"
		case "shutdown":
			return "shutdown stops the machine"
		case "del", "erase":
			if cmdFlag(args, "s") && dangerousWindowsTargets(args, home) {
				return "recursive del on a top-level or home path"
			}
		case "rd", "rmdir":
			if cmdFlag(args, "s") && dangerousWindowsTargets(args, home) {
				return "recursive rmdir on a top-level or home path"
			}
		}
	}
	return ""
}

func splitCmdStages(command string) [][]string {
	command = strings.NewReplacer("&&", "\n", "||", "\n", "|", "\n", "&", "\n", ";", "\n").Replace(command)
	var stages [][]string
	for _, line := range strings.Split(command, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			stages = append(stages, fields)
		}
	}
	return stages
}

func cmdFlag(args []string, letter string) bool {
	want := "/" + strings.ToLower(letter)
	for _, arg := range args {
		lower := strings.ToLower(arg)
		if lower == want || lower == "-"+strings.ToLower(letter) {
			return true
		}
	}
	return false
}

func dangerousWindowsTargets(args []string, home string) bool {
	for _, arg := range args {
		if isCmdFlag(arg) {
			continue
		}
		if dangerousWindowsPath(arg, home) {
			return true
		}
	}
	return false
}

func isCmdFlag(arg string) bool {
	if arg == "/" || arg == `\` {
		return false
	}
	if len(arg) >= 2 && (arg[0] == '/' || arg[0] == '-') && !strings.ContainsAny(arg, `:\`) {
		return true
	}
	return false
}

func dangerousWindowsPath(raw, home string) bool {
	text := strings.TrimSpace(raw)
	text = strings.TrimRight(text, `\/`)
	if text == "" || text == "/" || text == `\` || text == "*" || text == "." || text == ".." {
		return true
	}
	slash := filepathToSlash(text)
	if len(slash) == 2 && slash[1] == ':' {
		return true
	}
	if home != "" {
		homeSlash := strings.TrimRight(filepathToSlash(home), "/")
		if strings.EqualFold(strings.TrimRight(slash, "/"), homeSlash) {
			return true
		}
	}
	return false
}

func filepathToSlash(p string) string {
	return strings.ReplaceAll(p, `\`, "/")
}
