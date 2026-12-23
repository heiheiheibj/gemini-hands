package tunnel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExtractGzipBinary(t *testing.T) {
	binDir := t.TempDir()
	payload := []byte("#!/bin/sh\necho fake-cloudflared\n")
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	p1, err := extractGzipBinary(gzBuf.Bytes(), binDir, "linux")
	if err != nil {
		t.Fatalf("extractGzipBinary failed: %v", err)
	}
	got, err := os.ReadFile(p1)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("extracted mismatch: got=%q err=%v", got, err)
	}
	info, err := os.Stat(p1)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		t.Fatalf("expected executable bit on %s", p1)
	}
	// Second call reuses existing file without overwriting.
	p2, err := extractGzipBinary(gzBuf.Bytes(), binDir, "linux")
	if err != nil || p2 != p1 {
		t.Fatalf("expected cached path %s, got %s (%v)", p1, p2, err)
	}
}

func makeFakeTGZ(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestEnsureCloudflaredDownloadAndPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	t.Setenv("GEMINI_HANDS_CLOUDFLARED", "")

	// Serve both .tgz (darwin) and raw (linux/windows) with AppleDouble trap in tgz.
	tgzBytes := makeFakeTGZ(t, map[string]string{
		"._cloudflared": "appledouble-garbage",
		"cloudflared":   "#!/bin/sh\necho cloudflared version 2026.99.0\n",
	})
	rawBytes := []byte("#!/bin/sh\necho cloudflared version 2026.99.0\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".tgz"):
			_, _ = w.Write(tgzBytes)
		default:
			_, _ = w.Write(rawBytes)
		}
	}))
	defer srv.Close()

	// Isolate PATH so system cloudflared doesn't intercept.
	t.Setenv("PATH", t.TempDir())

	hasEmbedded := len(embeddedCloudflaredGzip()) > 0

	// 1. Download darwin/arm64 tgz (use ForceDownload when running under -tags embed_cloudflared)
	info, err := EnsureCloudflared(context.Background(), EnsureOptions{
		AutoDownload:  true,
		ForceDownload: hasEmbedded,
		Version:       "2026.99.0",
		BaseURL:       srv.URL,
		GOOS:          "darwin",
		GOARCH:        "arm64",
		SkipChecksum:  true,
	})
	if err != nil {
		t.Fatalf("download tgz failed: %v", err)
	}
	if info.Source != "downloaded" {
		t.Fatalf("expected downloaded source, got %q", info.Source)
	}
	data, err := os.ReadFile(info.Path)
	if err != nil || strings.Contains(string(data), "appledouble") || !strings.Contains(string(data), "2026.99.0") {
		t.Fatalf("unexpected extracted binary content: %q (%v)", data, err)
	}

	// 2. Subsequent EnsureCloudflared finds embedded (if bundled) or managed binary without hitting server.
	if runtime.GOOS != "windows" {
		again, err := EnsureCloudflared(context.Background(), EnsureOptions{AutoDownload: false})
		if err != nil {
			t.Fatalf("expected lookup to succeed, got %v", err)
		}
		wantSource := "managed"
		if hasEmbedded {
			wantSource = "embedded"
		}
		if again.Source != wantSource {
			t.Fatalf("expected %s source, got %q", wantSource, again.Source)
		}
	}

	// 3. Checksum mismatch for pinned DefaultCloudflaredVersion rejects download.
	if err := os.RemoveAll(CloudflaredBinDir()); err != nil {
		t.Fatal(err)
	}
	_, err = EnsureCloudflared(context.Background(), EnsureOptions{
		AutoDownload:  true,
		ForceDownload: hasEmbedded,
		Version:       DefaultCloudflaredVersion,
		BaseURL:       srv.URL,
		GOOS:          "linux",
		GOARCH:        "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got %v", err)
	}

	// 4. GEMINI_HANDS_CLOUDFLARED takes highest precedence.
	customBin := filepath.Join(t.TempDir(), "custom-cf")
	if err := os.WriteFile(customBin, rawBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_HANDS_CLOUDFLARED", customBin)
	envInfo, err := EnsureCloudflared(context.Background(), EnsureOptions{})
	if err != nil {
		t.Fatalf("env override failed: %v", err)
	}
	if envInfo.Source != "env" || envInfo.Path != customBin {
		t.Fatalf("unexpected env info: %+v", envInfo)
	}

	// 5. Verify embedded helper hash matches expected format.
	sum := sha256.Sum256(tgzBytes)
	wantSuffix := hex.EncodeToString(sum[:])[:12]
	if p := embeddedExtractPath(CloudflaredBinDir(), tgzBytes, "linux"); !strings.Contains(p, wantSuffix) {
		t.Fatalf("unexpected embedded extract path: %s", p)
	}
}
