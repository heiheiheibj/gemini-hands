// Package upgrade checks GitHub Releases for newer gemini-hands versions and
// performs safe atomic self-replacement (including Windows running-exe rename).
package upgrade

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultRepo is the default GitHub repository checked for releases and branch builds.
const DefaultRepo = "heiheiheibj/gemini-hands"

// DefaultBranch is the branch checked when no newer GitHub Release exists.
const DefaultBranch = "main"

// APIBaseURL and RawBaseURL can be overridden in tests.
var (
	APIBaseURL = "https://api.github.com"
	RawBaseURL = "https://raw.githubusercontent.com"
)

// Asset represents a single downloadable file attached to a GitHub release.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// ReleaseInfo summarizes a release or branch-commit check result.
type ReleaseInfo struct {
	Repo           string
	Source         string // "release" or "branch:main"
	CurrentVersion string
	LatestVersion  string
	TagName        string
	HasUpdate      bool
	ReleaseURL     string
	PublishedAt    time.Time
	Notes          string
	AssetName      string
	AssetURL       string
	ChecksumURL    string
	CheckedAt      time.Time
}

type githubRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	HTMLURL     string    `json:"html_url"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

// ResolveRepo returns repo if non-empty, else GEMINI_HANDS_UPGRADE_REPO, else DefaultRepo.
func ResolveRepo(repo string) string {
	if s := strings.TrimSpace(repo); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("GEMINI_HANDS_UPGRADE_REPO")); s != "" {
		return s
	}
	return DefaultRepo
}

// CheckLatest queries GitHub Releases for the latest version of repo and
// compares it with currentVersion.
func CheckLatest(ctx context.Context, repo, currentVersion string) (ReleaseInfo, error) {
	return CheckLatestForPlatform(ctx, repo, currentVersion, runtime.GOOS, runtime.GOARCH)
}

// CheckLatestForPlatform queries both GitHub Releases and the default branch
// (internal/version/version.go + committed bin/ binary) and returns whichever
// has the newer version. This allows both formal GitHub Releases and direct
// "compile + git commit + git push" workflows to trigger automatic upgrades.
func CheckLatestForPlatform(ctx context.Context, repo, currentVersion, goos, goarch string) (ReleaseInfo, error) {
	repo = ResolveRepo(repo)
	cur := normalizeVersion(currentVersion)

	relInfo, relErr := checkGitHubRelease(ctx, repo, cur, goos, goarch)
	branchInfo, branchErr := checkGitHubBranch(ctx, repo, DefaultBranch, cur, goos, goarch)

	switch {
	case relErr == nil && branchErr == nil:
		// Prefer whichever has a higher version; on ties prefer formal Release.
		if CompareSemver(branchInfo.LatestVersion, relInfo.LatestVersion) > 0 && branchInfo.AssetURL != "" {
			return branchInfo, nil
		}
		if relInfo.AssetURL == "" && branchInfo.AssetURL != "" && CompareSemver(branchInfo.LatestVersion, relInfo.LatestVersion) >= 0 {
			return branchInfo, nil
		}
		return relInfo, nil
	case relErr == nil:
		return relInfo, nil
	case branchErr == nil:
		return branchInfo, nil
	default:
		return ReleaseInfo{
			Repo:           repo,
			CurrentVersion: cur,
			CheckedAt:      time.Now(),
		}, fmt.Errorf("检查更新失败（Release: %v；分支 %s: %v）", relErr, DefaultBranch, branchErr)
	}
}

func checkGitHubRelease(ctx context.Context, repo, cur, goos, goarch string) (ReleaseInfo, error) {
	info := ReleaseInfo{
		Repo:           repo,
		Source:         "release",
		CurrentVersion: cur,
		CheckedAt:      time.Now(),
	}
	url := strings.TrimRight(APIBaseURL, "/") + "/repos/" + repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gemini-hands/"+cur)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return info, fmt.Errorf("查询 GitHub Release 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return info, fmt.Errorf("仓库 %s 尚未发布正式 Release（HTTP 404）", repo)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return info, fmt.Errorf("GitHub API 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&rel); err != nil {
		return info, fmt.Errorf("解析 Release 响应失败: %w", err)
	}

	info.TagName = strings.TrimSpace(rel.TagName)
	info.LatestVersion = normalizeVersion(rel.TagName)
	info.ReleaseURL = strings.TrimSpace(rel.HTMLURL)
	info.PublishedAt = rel.PublishedAt
	info.Notes = trimNotes(rel.Body, 600)
	info.HasUpdate = CompareSemver(info.LatestVersion, cur) > 0

	asset, checksum := SelectAsset(rel.Assets, goos, goarch)
	if asset != nil {
		info.AssetName = asset.Name
		info.AssetURL = asset.BrowserDownloadURL
	}
	if checksum != nil {
		info.ChecksumURL = checksum.BrowserDownloadURL
	}
	return info, nil
}

var versionGoRE = regexp.MustCompile(`var\s+Version\s*=\s*"([^"]+)"`)

func checkGitHubBranch(ctx context.Context, repo, branch, cur, goos, goarch string) (ReleaseInfo, error) {
	info := ReleaseInfo{
		Repo:           repo,
		Source:         "branch:" + branch,
		CurrentVersion: cur,
		ReleaseURL:     "https://github.com/" + repo + "/tree/" + branch,
		CheckedAt:      time.Now(),
	}
	rawBase := strings.TrimRight(RawBaseURL, "/") + "/" + repo + "/" + branch
	client := &http.Client{Timeout: 15 * time.Second}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawBase+"/internal/version/version.go", nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("User-Agent", "gemini-hands/"+cur)
	resp, err := client.Do(req)
	if err != nil {
		return info, fmt.Errorf("读取分支版本失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, fmt.Errorf("读取分支 version.go 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return info, err
	}
	m := versionGoRE.FindSubmatch(body)
	if len(m) < 2 {
		return info, errors.New("未在分支 internal/version/version.go 中解析到 Version")
	}
	info.LatestVersion = normalizeVersion(string(m[1]))
	info.TagName = "v" + info.LatestVersion
	info.HasUpdate = CompareSemver(info.LatestVersion, cur) > 0
	info.Notes = fmt.Sprintf("来自 GitHub %s 分支最新提交", branch)

	// Probe candidate pre-compiled binary paths committed in bin/.
	var candidates []string
	if goos == "windows" {
		candidates = []string{
			fmt.Sprintf("bin/gemini-hands-windows-%s.exe", goarch),
			"bin/gemini-hands.exe",
		}
	} else {
		candidates = []string{
			fmt.Sprintf("bin/gemini-hands-%s-%s", goos, goarch),
			"bin/gemini-hands",
		}
	}
	for _, relPath := range candidates {
		candURL := rawBase + "/" + relPath
		hReq, hErr := http.NewRequestWithContext(ctx, http.MethodHead, candURL, nil)
		if hErr != nil {
			continue
		}
		hReq.Header.Set("User-Agent", "gemini-hands/"+cur)
		hResp, hErr := client.Do(hReq)
		if hErr == nil {
			hResp.Body.Close()
			if hResp.StatusCode == http.StatusOK {
				info.AssetName = filepath.Base(relPath)
				info.AssetURL = candURL
				break
			}
		}
	}
	return info, nil
}

// CompareSemver compares two semantic versions (with or without leading "v").
// Returns 1 if a > b, -1 if a < b, 0 if equal.
func CompareSemver(a, b string) int {
	ma, preA := parseSemver(a)
	mb, preB := parseSemver(b)
	for i := 0; i < 3; i++ {
		if ma[i] > mb[i] {
			return 1
		}
		if ma[i] < mb[i] {
			return -1
		}
	}
	if preA == preB {
		return 0
	}
	// A release without prerelease tag is newer than a prerelease of the same version.
	if preA == "" && preB != "" {
		return 1
	}
	if preA != "" && preB == "" {
		return -1
	}
	if preA > preB {
		return 1
	}
	return -1
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	if idx := strings.IndexByte(v, ' '); idx > 0 {
		v = v[:idx]
	}
	return v
}

func parseSemver(v string) ([3]int, string) {
	v = normalizeVersion(v)
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = v[idx+1:]
		v = v[:idx]
	}
	var nums [3]int
	parts := strings.Split(v, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		nums[i] = n
	}
	return nums, pre
}

func trimNotes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

// SelectAsset picks the best matching binary/archive asset and optional checksum file.
func SelectAsset(assets []Asset, goos, goarch string) (best *Asset, checksum *Asset) {
	osTokens := osMatchTokens(goos)
	archTokens := archMatchTokens(goarch)

	bestScore := -1
	for i := range assets {
		a := &assets[i]
		lower := strings.ToLower(a.Name)
		if strings.Contains(lower, "checksum") || strings.Contains(lower, "sha256") {
			if checksum == nil {
				checksum = a
			}
			continue
		}
		if !matchesAny(lower, osTokens) {
			continue
		}
		if !matchesAny(lower, archTokens) {
			continue
		}
		score := 10
		if goos == "windows" {
			if strings.HasSuffix(lower, ".exe") {
				score += 20
			} else if strings.HasSuffix(lower, ".zip") {
				score += 15
			}
		} else {
			if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
				score += 20
			} else if strings.HasSuffix(lower, ".zip") {
				score += 15
			} else if !strings.Contains(filepath.Base(lower), ".") {
				score += 18
			}
		}
		if score > bestScore {
			bestScore = score
			best = a
		}
	}
	return best, checksum
}

func osMatchTokens(goos string) []string {
	switch goos {
	case "windows":
		return []string{"windows", "win64", "win32", ".exe"}
	case "darwin":
		return []string{"darwin", "macos", "osx"}
	default:
		return []string{goos}
	}
}

func archMatchTokens(goarch string) []string {
	switch goarch {
	case "amd64":
		return []string{"amd64", "x86_64", "x64", "win64"}
	case "arm64":
		return []string{"arm64", "aarch64"}
	case "386":
		return []string{"386", "x86", "win32"}
	default:
		return []string{goarch}
	}
}

func matchesAny(s string, tokens []string) bool {
	for _, tok := range tokens {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

// ApplyResult reports the outcome of downloading and replacing the binary.
type ApplyResult struct {
	BackupPath       string
	ChecksumVerified bool
	ChecksumWarning  string
}

// Apply downloads the release asset, verifies its SHA-256 checksum if published,
// and atomically replaces targetExe. On Windows, the running binary is renamed
// to targetExe+".old" before moving the new binary into place.
// When no checksum is available (e.g. branch builds or releases without a
// checksum entry), Apply still installs but populates ChecksumWarning so the
// caller can display a visible warning.
func Apply(ctx context.Context, info ReleaseInfo, targetExe string) (ApplyResult, error) {
	var res ApplyResult
	if strings.TrimSpace(info.AssetURL) == "" {
		return res, errors.New("当前平台未找到对应的安装包资产")
	}
	var err error
	if strings.TrimSpace(targetExe) == "" {
		targetExe, err = os.Executable()
		if err != nil {
			return res, fmt.Errorf("定位当前可执行文件失败: %w", err)
		}
	}
	targetExe, err = filepath.Abs(targetExe)
	if err != nil {
		return res, err
	}
	dir := filepath.Dir(targetExe)

	tmpDownload, err := os.CreateTemp(dir, "gemini-hands-dl-*")
	if err != nil {
		return res, fmt.Errorf("创建临时下载文件失败: %w", err)
	}
	tmpDownloadPath := tmpDownload.Name()
	defer os.Remove(tmpDownloadPath)

	client := &http.Client{Timeout: 5 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.AssetURL, nil)
	if err != nil {
		tmpDownload.Close()
		return res, err
	}
	req.Header.Set("User-Agent", "gemini-hands/"+info.CurrentVersion)
	resp, err := client.Do(req)
	if err != nil {
		tmpDownload.Close()
		return res, fmt.Errorf("下载更新包失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		tmpDownload.Close()
		return res, fmt.Errorf("下载更新包返回 HTTP %d", resp.StatusCode)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpDownload, hasher), resp.Body); err != nil {
		tmpDownload.Close()
		return res, fmt.Errorf("写入更新包失败: %w", err)
	}
	if err := tmpDownload.Close(); err != nil {
		return res, err
	}

	if info.ChecksumURL != "" {
		gotHex := hex.EncodeToString(hasher.Sum(nil))
		verified, warn, err := verifyChecksum(ctx, client, info.ChecksumURL, info.AssetName, gotHex)
		if err != nil {
			return res, err
		}
		res.ChecksumVerified = verified
		res.ChecksumWarning = warn
	} else if strings.HasPrefix(info.Source, "branch:") {
		res.ChecksumWarning = "本次下载未做 SHA-256 校验（分支直接构建不包含校验文件）"
	} else {
		res.ChecksumWarning = "本次下载未做 SHA-256 校验（该 Release 未提供 checksums 文件）"
	}

	stagedPath, cleanupStaged, err := extractBinaryIfNeeded(tmpDownloadPath, info.AssetName, dir)
	if err != nil {
		return res, err
	}
	if cleanupStaged {
		defer os.Remove(stagedPath)
	}

	if runtime.GOOS != "windows" {
		_ = os.Chmod(stagedPath, 0o755)
	}

	res.BackupPath = targetExe + ".old"
	_ = os.Remove(res.BackupPath)
	if _, statErr := os.Stat(targetExe); statErr == nil {
		if err := os.Rename(targetExe, res.BackupPath); err != nil {
			return res, fmt.Errorf("备份当前程序失败（请检查权限）: %w", err)
		}
	}
	if err := os.Rename(stagedPath, targetExe); err != nil {
		// Attempt rollback.
		_ = os.Rename(res.BackupPath, targetExe)
		return res, fmt.Errorf("替换新版本程序失败: %w", err)
	}
	return res, nil
}

func verifyChecksum(ctx context.Context, client *http.Client, checksumURL, assetName, gotHex string) (verified bool, warning string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumURL, nil)
	if err != nil {
		return false, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "", fmt.Errorf("获取校验文件失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, "本次下载未做 SHA-256 校验（未找到 checksums 文件）", nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("获取校验文件返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return false, "", err
	}
	expected := parseChecksumFor(string(raw), assetName)
	if expected == "" {
		return false, fmt.Sprintf("本次下载未做 SHA-256 校验（校验文件中未列出 %s）", filepath.Base(assetName)), nil
	}
	if !strings.EqualFold(expected, gotHex) {
		return false, "", fmt.Errorf("SHA-256 校验不匹配: 期望 %s, 实际 %s", expected, gotHex)
	}
	return true, "", nil
}

func parseChecksumFor(content, assetName string) string {
	base := filepath.Base(assetName)
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[len(fields)-1], "*")
		if filepath.Base(name) == base {
			return strings.TrimSpace(fields[0])
		}
	}
	return ""
}

func extractBinaryIfNeeded(downloadPath, assetName, dir string) (string, bool, error) {
	lower := strings.ToLower(assetName)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return extractFromZip(downloadPath, dir)
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return extractFromTarGz(downloadPath, dir)
	default:
		return downloadPath, false, nil
	}
}

func isBinaryEntry(name string) bool {
	base := strings.ToLower(filepath.Base(name))
	return base == "gemini-hands" || base == "gemini-hands.exe"
}

func extractFromZip(zipPath, dir string) (string, bool, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", false, fmt.Errorf("解压 zip 失败: %w", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !isBinaryEntry(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", false, err
		}
		defer rc.Close()
		out, err := os.CreateTemp(dir, "gemini-hands-bin-*")
		if err != nil {
			return "", false, err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			os.Remove(out.Name())
			return "", false, err
		}
		if err := out.Close(); err != nil {
			os.Remove(out.Name())
			return "", false, err
		}
		return out.Name(), true, nil
	}
	return "", false, errors.New("zip 包内未找到 gemini-hands 可执行文件")
}

func extractFromTarGz(tgzPath, dir string) (string, bool, error) {
	f, err := os.Open(tgzPath)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", false, fmt.Errorf("解压 tar.gz 失败: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", false, err
		}
		if hdr.Typeflag != tar.TypeReg || !isBinaryEntry(hdr.Name) {
			continue
		}
		out, err := os.CreateTemp(dir, "gemini-hands-bin-*")
		if err != nil {
			return "", false, err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			os.Remove(out.Name())
			return "", false, err
		}
		if err := out.Close(); err != nil {
			os.Remove(out.Name())
			return "", false, err
		}
		return out.Name(), true, nil
	}
	return "", false, errors.New("tar.gz 包内未找到 gemini-hands 可执行文件")
}

// CleanupOldBinary removes any leftover .old executable from a previous Windows self-upgrade.
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	_ = os.Remove(exe + ".old")
}
