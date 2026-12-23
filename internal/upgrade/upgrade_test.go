package upgrade

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.1.14", "0.1.13", 1},
		{"v0.2.0", "0.1.99", 1},
		{"1.0.0", "0.9.9", 1},
		{"0.1.13", "v0.1.13", 0},
		{"0.1.13", "0.1.14", -1},
		{"0.2.0", "0.2.0-rc1", 1},
		{"0.2.0-rc1", "0.2.0", -1},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSelectAsset(t *testing.T) {
	assets := []Asset{
		{Name: "gemini-hands-linux-amd64.tar.gz", BrowserDownloadURL: "https://example/linux.tar.gz"},
		{Name: "gemini-hands-windows-amd64.exe", BrowserDownloadURL: "https://example/win.exe"},
		{Name: "gemini-hands-windows-amd64.zip", BrowserDownloadURL: "https://example/win.zip"},
		{Name: "checksums.txt", BrowserDownloadURL: "https://example/checksums.txt"},
	}
	best, chk := SelectAsset(assets, "windows", "amd64")
	if best == nil || best.Name != "gemini-hands-windows-amd64.exe" {
		t.Fatalf("expected windows .exe, got %+v", best)
	}
	if chk == nil || chk.Name != "checksums.txt" {
		t.Fatalf("expected checksums.txt, got %+v", chk)
	}
}

func TestCheckLatestAndApplyZipWithChecksum(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, err := zw.Create("gemini-hands.exe")
	if err != nil {
		t.Fatal(err)
	}
	newBinary := []byte("NEW-BINARY-CONTENT-v0.2.0")
	if _, err := fw.Write(newBinary); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	sumLine := hex.EncodeToString(sum[:]) + "  gemini-hands-windows-amd64.zip\n"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/heiheiheibj/gemini-hands/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				HTMLURL: "https://github.com/heiheiheibj/gemini-hands/releases/tag/v0.2.0",
				Body:    "Release notes for v0.2.0",
				Assets: []Asset{
					{Name: "gemini-hands-windows-amd64.zip", BrowserDownloadURL: srv.URL + "/dl/win.zip"},
					{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/win.zip":
			_, _ = w.Write(zipBytes)
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(sumLine))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origBase := APIBaseURL
	origRaw := RawBaseURL
	APIBaseURL = srv.URL
	RawBaseURL = srv.URL + "/raw"
	defer func() {
		APIBaseURL = origBase
		RawBaseURL = origRaw
	}()

	info, err := CheckLatestForPlatform(context.Background(), "heiheiheibj/gemini-hands", "0.1.13", "windows", "amd64")
	if err != nil {
		t.Fatalf("CheckLatest failed: %v", err)
	}
	if !info.HasUpdate || info.LatestVersion != "0.2.0" {
		t.Fatalf("unexpected info: %+v", info)
	}

	tmpDir := t.TempDir()
	targetExe := filepath.Join(tmpDir, "gemini-hands.exe")
	if err := os.WriteFile(targetExe, []byte("OLD-BINARY"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := Apply(context.Background(), info, targetExe)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !res.ChecksumVerified || res.ChecksumWarning != "" {
		t.Fatalf("expected verified checksum with no warning, got %+v", res)
	}
	gotNew, err := os.ReadFile(targetExe)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotNew) != string(newBinary) {
		t.Fatalf("targetExe content = %q, want %q", string(gotNew), string(newBinary))
	}
	gotOld, err := os.ReadFile(res.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOld) != "OLD-BINARY" {
		t.Fatalf("backup content = %q, want OLD-BINARY", string(gotOld))
	}
}

func TestCheckLatestBranchFallbackAndApplyExe(t *testing.T) {
	exePayload := []byte("MZ-NEW-EXE-v0.1.14")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/heiheiheibj/gemini-hands/releases/latest":
			http.NotFound(w, r)
		case "/raw/heiheiheibj/gemini-hands/main/internal/version/version.go":
			_, _ = w.Write([]byte("package version\nvar Version = \"0.1.14\"\n"))
		case "/raw/heiheiheibj/gemini-hands/main/bin/gemini-hands.exe":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(exePayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origAPI := APIBaseURL
	origRaw := RawBaseURL
	APIBaseURL = srv.URL
	RawBaseURL = srv.URL + "/raw"
	defer func() {
		APIBaseURL = origAPI
		RawBaseURL = origRaw
	}()

	info, err := CheckLatestForPlatform(context.Background(), "heiheiheibj/gemini-hands", "0.1.13", "windows", "amd64")
	if err != nil {
		t.Fatalf("branch fallback CheckLatest failed: %v", err)
	}
	if !info.HasUpdate || info.LatestVersion != "0.1.14" || info.Source != "branch:main" || info.AssetName != "gemini-hands.exe" {
		t.Fatalf("unexpected branch info: %+v", info)
	}

	tmpDir := t.TempDir()
	targetExe := filepath.Join(tmpDir, "gemini-hands.exe")
	if err := os.WriteFile(targetExe, []byte("MZ-OLD"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Apply(context.Background(), info, targetExe)
	if err != nil {
		t.Fatalf("Apply from branch failed: %v", err)
	}
	if res.ChecksumVerified || !strings.Contains(res.ChecksumWarning, "本次下载未做 SHA-256 校验") {
		t.Fatalf("branch apply should report unverified checksum warning, got %+v", res)
	}
	got, err := os.ReadFile(targetExe)
	if err != nil || string(got) != string(exePayload) {
		t.Fatalf("upgraded binary mismatch: got=%q err=%v", got, err)
	}
}

func TestApplyMissingChecksumAndMismatch(t *testing.T) {
	payload := []byte("NEW-EXE-v0.3.0")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/app.exe":
			_, _ = w.Write(payload)
		case "/dl/checksums-empty.txt":
			_, _ = w.Write([]byte("deadbeef  other-file.exe\n"))
		case "/dl/checksums-bad.txt":
			_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  gemini-hands-windows-amd64.exe\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Case 1: no checksum URL at all -> warns, still installs.
	tmp1 := t.TempDir()
	exe1 := filepath.Join(tmp1, "gemini-hands.exe")
	if err := os.WriteFile(exe1, []byte("OLD-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	res1, err := Apply(context.Background(), ReleaseInfo{
		Source:      "release",
		AssetName:   "gemini-hands-windows-amd64.exe",
		AssetURL:    srv.URL + "/dl/app.exe",
	}, exe1)
	if err != nil {
		t.Fatalf("Apply without checksum file should succeed with warning, got err: %v", err)
	}
	if res1.ChecksumVerified || !strings.Contains(res1.ChecksumWarning, "本次下载未做 SHA-256 校验") {
		t.Fatalf("expected unverified warning when checksum URL missing, got %+v", res1)
	}

	// Case 2: checksum file exists but omits the target asset -> warns, still installs.
	tmp2 := t.TempDir()
	exe2 := filepath.Join(tmp2, "gemini-hands.exe")
	if err := os.WriteFile(exe2, []byte("OLD-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	res2, err := Apply(context.Background(), ReleaseInfo{
		Source:      "release",
		AssetName:   "gemini-hands-windows-amd64.exe",
		AssetURL:    srv.URL + "/dl/app.exe",
		ChecksumURL: srv.URL + "/dl/checksums-empty.txt",
	}, exe2)
	if err != nil {
		t.Fatalf("Apply with missing checksum entry should succeed with warning, got err: %v", err)
	}
	if res2.ChecksumVerified || !strings.Contains(res2.ChecksumWarning, "本次下载未做 SHA-256 校验") {
		t.Fatalf("expected unverified warning when checksum entry missing, got %+v", res2)
	}

	// Case 3: checksum mismatch -> refuses install and keeps old binary intact.
	tmp3 := t.TempDir()
	exe3 := filepath.Join(tmp3, "gemini-hands.exe")
	if err := os.WriteFile(exe3, []byte("OLD-3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), ReleaseInfo{
		Source:      "release",
		AssetName:   "gemini-hands-windows-amd64.exe",
		AssetURL:    srv.URL + "/dl/app.exe",
		ChecksumURL: srv.URL + "/dl/checksums-bad.txt",
	}, exe3); err == nil || !strings.Contains(err.Error(), "SHA-256 校验不匹配") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
	stillOld, err := os.ReadFile(exe3)
	if err != nil || string(stillOld) != "OLD-3" {
		t.Fatalf("target binary should remain untouched after mismatch: got=%q err=%v", stillOld, err)
	}
}
