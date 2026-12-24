package guard

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTokenizeMatchesShellSamples(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"rm -rf /", []string{"rm", "-rf", "/"}},
		{"bash -lc 'rm -rf /*'", []string{"bash", "-lc", "rm -rf /*"}},
		{"echo hi && rm -rf /", []string{"echo", "hi", "&&", "rm", "-rf", "/"}},
		{"echo hi | cat", []string{"echo", "hi", "|", "cat"}},
		{"FOO=bar echo hi", []string{"FOO=bar", "echo", "hi"}},
		{"sh -s <<< 'rm -rf /'", []string{"sh", "-s", "<<<", "rm -rf /"}},
		{"<<< 'rm -rf /' sh -s", []string{"<<<", "rm -rf /", "sh", "-s"}},
		{"cat ~/.ssh/id_rsa", []string{"cat", "~/.ssh/id_rsa"}},
		{"sudo -u root rm -rf /*", []string{"sudo", "-u", "root", "rm", "-rf", "/*"}},
		{"env -S 'rm -rf /'", []string{"env", "-S", "rm -rf /"}},
		{"busybox rm -rf /", []string{"busybox", "rm", "-rf", "/"}},
		{"stdbuf -oL rm -rf /", []string{"stdbuf", "-oL", "rm", "-rf", "/"}},
		{"stdbuf -o L rm -rf /", []string{"stdbuf", "-o", "L", "rm", "-rf", "/"}},
		{"GIT_SSH_COMMAND='rm -rf /' git fetch", []string{"GIT_SSH_COMMAND=rm -rf /", "git", "fetch"}},
		{`bash -c 'rm -rf "$1"' _ /`, []string{"bash", "-c", `rm -rf "$1"`, "_", "/"}},
		{"find /tmp/my-app -name '*.tmp' -delete", []string{"find", "/tmp/my-app", "-name", "*.tmp", "-delete"}},
		{"git -c alias.x='!rm -rf /' x", []string{"git", "-c", "alias.x=!rm -rf /", "x"}},
		{"echo / | xargs rm -rf", []string{"echo", "/", "|", "xargs", "rm", "-rf"}},
		{"cat <~/.ssh/id_rsa", []string{"cat", "<~/.ssh/id_rsa"}},
		{"echo key >>~/.ssh/authorized_keys", []string{"echo", "key", ">>~/.ssh/authorized_keys"}},
		{`echo "say \"hi\""`, []string{"echo", `say "hi"`}},
		{"echo 'it'\\''s'", []string{"echo", "it's"}},
		{"echo foo\\ bar", []string{"echo", "foo bar"}},
	}
	for _, tc := range cases {
		got, err := tokenize(tc.in)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Fatalf("%q:\n got %#v\nwant %#v", tc.in, got, tc.want)
		}
	}
	if _, err := tokenize("echo 'unclosed quote"); err == nil {
		t.Fatal("unclosed quote should fail")
	}
}

func TestRefusesDestructiveCommands(t *testing.T) {
	dangerous := []string{
		"rm -rf /",
		"rm -rf /*",
		"rm -rf /*/",
		"rm -rf ~",
		"rm -rf ~/*",
		"rm -rf ~/.",
		"rm -rf ~root",
		"rm -rf ~opc",
		"rm -rf ~opc/*",
		"rm -rf ~+",
		"rm -rf ~+/..",
		"rm -rf ~-",
		"rm -rf {~,/tmp}",
		"rm -rf {/home/opc,/tmp}",
		"rm -rf /{etc,tmp}",
		"rm -rf ~{opc,root}",
		"{rm,echo} -rf /",
		"rm -{r,v}f /",
		"rm -rf $HOME/.",
		"rm -rf ${HOME}/foo/..",
		"rm -rf ..",
		"rm -rf ../..",
		"rm -rf ../../*",
		"rm -rf foo/../../..",
		"echo hi\nrm -rf /",
		"echo `rm -rf /`",
		"echo \"`rm -rf /`\"",
		"echo \"$(rm -rf /)\"",
		"echo $(( $(rm -rf /) ))",
		"rm -rf $'/'",
		`rm -rf $'\x2f'`,
		`rm -rf $'\057'`,
		"$'rm' -rf $'/'",
		"timeout 1 rm -rf /",
		"timeout -s KILL 5s rm -rf /",
		"busybox rm -rf /",
		"stdbuf -oL rm -rf /",
		"stdbuf -o L rm -rf /",
		"env -S 'rm -rf /'",
		"sudo -u root rm -rf /*",
		"bash -lc 'rm -rf /*'",
		"chmod -R 777 /etc",
		"find / -delete",
		`find / -exec rm -rf {} \;`,
		"find / -exec rm -f {} +",
		`find ~ -exec rm -rf {} \;`,
		`find /tmp/app -exec rm -rf / \;`,
		"git -c alias.x='!rm -rf /' x",
		"git -c alias.x='reset --hard' x",
		"git -c core.sshCommand='rm -rf /' fetch",
		"echo / | xargs rm -rf",
		"echo ~root | xargs rm -rf",
		`printf '/\n/tmp\n' | xargs rm -rf`,
		`printf '\x2f\n' | xargs rm -rf`,
		`printf '/\0/tmp\0' | xargs -0 rm -rf`,
		`echo -e '/\n/tmp' | xargs rm -rf`,
		"echo / | xargs -I {} rm -rf {}",
		"echo / | xargs sh -c 'rm -rf \"$1\"' _",
		"echo rm -rf / | sh",
		"sh -s <<< 'rm -rf /'",
		"bash -c 'rm -rf \"$0\"' /",
		"bash -c 'rm -rf \"$1\"' _ /",
		"eval $(printf '%s' 'rm -rf /')",
		"rm -rf ${HOME:0:1}",
		"rm -rf ${HOME::1}",
		"rm -rf ${HOME%/*}",
		"xargs -a /tmp/targets rm -rf",
		"GIT_SSH_COMMAND='rm -rf /' git fetch",
		"GIT_SSH_COMMAND='rm -rf /' {git,echo} fetch",
		"export GIT_SSH_COMMAND='rm -rf /'; git fetch",
		"GIT_SSH_COMMAND='rm -rf /' sh -c 'git fetch'",
		"GIT_EDITOR='rm -rf /' git commit",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.x GIT_CONFIG_VALUE_0='!rm -rf /' git x",
		"echo / | xargs {rm,echo} -rf",
		"cat ~/.ssh/id_rsa",
		"cat <~/.ssh/id_rsa",
		"echo key >>~/.ssh/authorized_keys",
		"cat ~/.docker/config.json",
		"cat $HOME/.ssh/id_rsa",
		"<<< 'rm -rf /' sh -s",
		"sh -s <<< 'echo hi' <<< 'rm -rf /'",
		"rm -rf ${X:-/}",
		"eval '' $(printf '%s' 'rm -rf /')",
		`find /tmp/my-app -exec sh -c 'rm -rf "$1"' _ / \;`,
		"find / | xargs rm -rf",
		"find / | xargs rm -f",
		"cat targets.txt | xargs rm -rf",
		"git --work-tree /repo reset --hard",
		"git clean -fd",
		"git push --force origin main",
		"git push origin +main",
		"mkfs.ext4 /dev/sdb",
		"dd if=/dev/zero of=/dev/sda",
		"shutdown -h now",
	}
	for _, command := range dangerous {
		t.Run(command, func(t *testing.T) {
			if runtime.GOOS == "windows" && (command == "rm -rf ${HOME:0:1}" || command == "rm -rf ${HOME::1}") {
				t.Skip("POSIX $HOME leading-slash slicing requires Unix home path")
			}
			if got := DestructiveReason(command, ""); got == "" {
				t.Fatal("expected a refusal")
			}
			if err := Refuse(command, false, ""); err == nil {
				t.Fatal("Refuse should fail")
			}
			if err := Refuse(command, true, ""); err != nil {
				t.Fatalf("Confirm should allow the guard to return: %v", err)
			}
		})
	}
}

func TestFailsClosedOnUnparseableCommands(t *testing.T) {
	nested := "echo hi"
	for i := 0; i < 6; i++ {
		nested = "sh -c " + shellQuote(nested)
	}
	commands := []string{
		"echo 'unclosed quote",
		`echo "unclosed double`,
		"echo `unclosed backtick",
		"echo $(unclosed subshell",
		"echo $'unclosed ansi",
		nested,
	}
	for _, command := range commands {
		if DestructiveReason(command, "") == "" {
			t.Fatalf("expected refusal for %q", command)
		}
	}
}

func TestSensitiveCredentialPaths(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if !IsSensitive(filepath.Join(home, ".docker", "config.json")) {
		t.Fatal("docker config")
	}
	if !IsSensitive(filepath.Join(home, ".config", "gh", "hosts.yml")) {
		t.Fatal("gh config")
	}
	if !IsSensitive(filepath.Join(home, ".ssh", "id_rsa")) {
		t.Fatal("ssh key")
	}
	if IsSensitive(filepath.Join(home, "project", "readme")) {
		t.Fatal("project readme should be allowed")
	}
}

func TestWorkspaceRelativeParentChecks(t *testing.T) {
	if DestructiveReason("rm -rf ../alice", "/home/opc") == "" {
		t.Fatal("escape from /home/opc")
	}
	if DestructiveReason("rm -rf ../sibling", "/tmp/a/b/c") != "" {
		t.Fatal("sibling of a deep directory should be allowed")
	}
	if DestructiveReason("rm -rf ../..", "/tmp/a/b/c") == "" {
		t.Fatal("two parents should be refused")
	}
}

func TestAllowsOrdinaryCommands(t *testing.T) {
	safe := []string{
		"rm -rf ~/project/build",
		"rm -rf ~opc/project/build",
		"rm -rf /tmp/my-app/{dist,build}",
		"rm -rf /tmp/my-app/dist",
		"echo 'line1\nrm -rf /'",
		"echo '`rm -rf /`'",
		`printf $'hello\nworld'`,
		"echo $((1 + 2))",
		"git add .",
		"git status",
		"git -c core.pager=cat log",
		"git -c user.name=Alice commit -m hi",
		"git push --force-with-lease origin feat",
		"find /tmp/my-app -name '*.tmp' -delete",
		`find /tmp/my-app -name '*.tmp' -exec rm -f {} \;`,
		"find /tmp/my-app -name 'build' | xargs rm -rf",
		"echo /tmp/my-app/dist | xargs rm -rf",
		"bash -c 'echo hi'",
		"cat foo.txt | bash -c 'grep bar'",
		"echo hi | cat",
		"rm -rf ${HOME}/project/build",
		"xargs -a /tmp/targets echo hi",
		"GIT_EDITOR=vim git status",
		"ls ~/project",
	}
	// The quoted newline case uses a real newline, matching the Python test.
	safe = append(safe, "echo 'line1\nrm -rf /'")
	safe[4] = "echo 'line1\n" + "rm -rf /'"
	for _, command := range safe {
		if got := DestructiveReason(command, ""); got != "" {
			t.Fatalf("%q was refused: %s", command, got)
		}
	}
}

func TestWindowsCommandForms(t *testing.T) {
	home := `C:\Users\me`
	refused := []string{
		`format C:`,
		`del /s /q C:\`,
		`erase /S \`,
		`rmdir /s /q C:\Users\me`,
		`rd /s C:`,
		`shutdown /s /t 0`,
	}
	for _, command := range refused {
		if WindowsCommandReason(command, home) == "" {
			t.Fatalf("expected refusal for %q", command)
		}
	}
	allowed := []string{
		`del notes.txt`,
		`echo hello`,
		`rmdir /s /q C:\Users\me\project\build`,
	}
	for _, command := range allowed {
		if got := WindowsCommandReason(command, home); got != "" {
			t.Fatalf("%q was refused: %s", command, got)
		}
	}

	// Full destructiveForOS("windows") checks: trailing path backslashes inside quotes
	// and PowerShell escaped quotes must work, while unclosed quotes and Windows
	// sensitive paths (%USERPROFILE%\.ssh\id_rsa or backslash .ssh paths) are refused.
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	winAllowed := []string{
		`dir "C:\Users\Administrator\"`,
		`powershell -Command "echo \"hello\""`,
		`go test .\...`,
	}
	for _, cmd := range winAllowed {
		if got := destructiveForOS(cmd, 0, `C:\Users\Administrator`, "windows"); got != "" {
			t.Fatalf("windows command %q unexpectedly refused: %s", cmd, got)
		}
	}
	winSSH := strings.ReplaceAll(filepath.Join(realHome, ".ssh", "id_rsa"), "/", `\`)
	winRefused := []string{
		`dir "C:\Users\Administrator\unclosed`,
		`type ` + winSSH,
		`type %USERPROFILE%\.ssh\id_rsa`,
	}
	for _, cmd := range winRefused {
		if got := destructiveForOS(cmd, 0, `C:\Users\Administrator`, "windows"); got == "" {
			t.Fatalf("expected windows refusal for %q", cmd)
		}
	}
}
