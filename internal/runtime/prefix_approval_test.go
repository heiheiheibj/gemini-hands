package runtime

import "testing"

func TestSafeApprovalPrefix(t *testing.T) {
	if got := SafeApprovalPrefix("git push origin main"); got != "git push" {
		t.Fatalf("got %q, want git push", got)
	}
	if got := SafeApprovalPrefix("go test ./..."); got != "go test" {
		t.Fatalf("got %q, want go test", got)
	}
	for _, blocked := range []string{
		"rm -rf /tmp/a",
		"del /f foo.txt",
		"git status && rm -rf /",
		"powershell -Command Get-Date",
		"cmd /c dir",
		"shutdown /r /t 0",
	} {
		if got := SafeApprovalPrefix(blocked); got != "" {
			t.Fatalf("expected empty prefix for %q, got %q", blocked, got)
		}
	}
}

func TestDecideApprovalWithRemember(t *testing.T) {
	rt := New(1000, t.TempDir())
	item := rt.RequestApproval("s1", "git push origin dev", "push")
	if !rt.DecideApprovalWithRemember(item.ID, true, true) {
		t.Fatal("expected DecideApprovalWithRemember to succeed")
	}
	if !rt.HasAllowedPrefix("s1", "git push origin main") {
		t.Fatal("expected remembered prefix to allow subsequent git push in same session")
	}
	if rt.HasAllowedPrefix("s2", "git push origin main") {
		t.Fatal("remembered prefix must not leak to another session")
	}
	if rt.HasAllowedPrefix("s1", "git push origin main && rm -rf /") {
		t.Fatal("chained command must never match remembered prefix")
	}
}
