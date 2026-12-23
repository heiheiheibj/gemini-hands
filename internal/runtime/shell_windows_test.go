//go:build windows

package runtime

import (
	"strings"
	"testing"
)

func TestShellCommandPreservesDoubleQuotes(t *testing.T) {
	cmd := shellCommand(`echo "hello world" && echo "second arg"`)
	setSysProcAttr(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cmd failed: %v, out=%q", err, string(out))
	}
	got := string(out)
	if !strings.Contains(got, `"hello world"`) || !strings.Contains(got, `"second arg"`) {
		t.Fatalf("unexpected output: %q", got)
	}
}

func TestDecodeConsoleOutputUTF8AndNonUTF8(t *testing.T) {
	utf8In := []byte("你好 Gemini Hands")
	if got := decodeConsoleOutput(utf8In); got != "你好 Gemini Hands" {
		t.Fatalf("UTF-8 passthrough failed: got %q", got)
	}
	// GBK bytes for "中文" = 0xD6 0xD0 0xCE 0xC4 (invalid UTF-8).
	// On zh-CN Windows (CP936), this decodes to "中文"; on other locales, it must
	// still return valid UTF-8 without panicking.
	gbkBytes := []byte{0xD6, 0xD0, 0xCE, 0xC4}
	got := formatOutput(gbkBytes)
	if got == "" {
		t.Fatal("formatOutput returned empty string for non-UTF-8 input")
	}
}
