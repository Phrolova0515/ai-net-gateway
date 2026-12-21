package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var (
	appVersion  = "dev"
	releaseRepo = "Phrolova0515/ai-net-gateway"
	releaseAPI  = "https://api.github.com"
)

type updateInfo struct {
	Current     string `json:"current"`
	Latest      string `json:"latest,omitempty"`
	Available   bool   `json:"available"`
	CanInstall  bool   `json:"canInstall"`
	ReleaseURL  string `json:"releaseUrl,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Asset       string `json:"asset,omitempty"`
	PublishedAt string `json:"publishedAt,omitempty"`
	Message     string `json:"message,omitempty"`
	Applied     bool   `json:"applied,omitempty"`
}

type githubRelease struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
	} `json:"assets"`
}

const (
	checksumAssetName = "SHA256SUMS.txt"
	maxChecksumBytes  = 64 << 10
	maxBinaryBytes    = 128 << 20
)

func releaseAssetName(goos, goarch string) string {
	switch goos + "/" + goarch {
	case "windows/amd64":
		return "ainet.exe"
	case "darwin/arm64":
		return "ainet-macos-arm64"
	case "linux/amd64":
		return "ainet-linux-amd64"
	case "linux/arm64":
		return "ainet-linux-arm64"
	default:
		return ""
	}
}

func allowedReleaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "github.com", "api.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com", "uploads.github.com":
		return true
	default:
		return false
	}
}

func allowedRepoHTMLURL(raw, repo string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.EqualFold(u.Hostname(), "github.com") {
		return false
	}
	return strings.HasPrefix(u.Path, "/"+repo+"/")
}

func updateHTTPClient(timeout time.Duration, checkHost func(string) bool) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			if checkHost != nil && !checkHost(req.URL.String()) {
				return errors.New("拒绝跳转到非信任地址")
			}
			return nil
		},
	}
}

type semver struct {
	nums [3]int
	pre  string
	ok   bool
}

func parseSemver(v string) semver {
	v = strings.TrimSpace(strings.TrimPrefix(v, "v"))
	if v == "" {
		return semver{}
	}
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	var pre string
	if i := strings.IndexByte(v, '-'); i >= 0 {
		pre = v[i+1:]
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return semver{}
	}
	var out semver
	for i := range parts {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return semver{}
		}
		out.nums[i] = n
	}
	out.pre = pre
	out.ok = true
	return out
}

// isNewerVersion returns true when latest is strictly newer than current.
func isNewerVersion(current, latest string) bool {
	if strings.TrimSpace(latest) == "" {
		return false
	}
	cur := parseSemver(current)
	lat := parseSemver(latest)
	if !lat.ok {
		return strings.TrimSpace(current) != strings.TrimSpace(latest)
	}
	if !cur.ok {
		// Development or custom builds can always see a formal release as available.
		return true
	}
	for i := range 3 {
		if lat.nums[i] != cur.nums[i] {
			return lat.nums[i] > cur.nums[i]
		}
	}
	if cur.pre != "" && lat.pre == "" {
		return true
	}
	if cur.pre == "" && lat.pre != "" {
		return false
	}
	return lat.pre > cur.pre
}

func parseChecksum(data []byte, asset string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
		if name != asset {
			continue
		}
		if len(sum) != 64 {
			return "", errors.New("校验和格式无效")
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return "", errors.New("校验和编码无效")
		}
		return sum, nil
	}
	return "", fmt.Errorf("未在 %s 中找到 %s 的校验和", checksumAssetName, asset)
}

func fetchLatestRelease(ctx context.Context, apiBase, repo string, checkHost func(string) bool) (githubRelease, error) {
	if repo == "" {
		return githubRelease{}, errors.New("未配置 GitHub 更新仓库")
	}
	endpoint := strings.TrimRight(apiBase, "/") + "/repos/" + repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return githubRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ai-net-gateway/"+appVersion)
	resp, err := updateHTTPClient(15*time.Second, checkHost).Do(req)
	if err != nil {
		return githubRelease{}, errors.New("无法连接 GitHub 检查更新，请检查网络或代理设置")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return githubRelease{}, errors.New("GitHub 仓库尚未发布正式版本（Release）")
	}
	if resp.StatusCode == 403 || resp.StatusCode == 429 {
		return githubRelease{}, errors.New("GitHub API 请求频率受限，请稍后再试")
	}
	if resp.StatusCode != 200 {
		return githubRelease{}, fmt.Errorf("检查更新失败（HTTP %d）", resp.StatusCode)
	}
	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&rel); err != nil {
		return githubRelease{}, errors.New("无法解析 GitHub 发布信息")
	}
	if rel.TagName == "" {
		return githubRelease{}, errors.New("未找到有效的发布版本号")
	}
	return rel, nil
}

func buildUpdateInfo(rel githubRelease, current, repo, goos, goarch string) (updateInfo, string, string) {
	assetName := releaseAssetName(goos, goarch)
	var binURL, sumURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName:
			binURL = a.BrowserDownloadURL
		case checksumAssetName:
			sumURL = a.BrowserDownloadURL
		}
	}
	notes := strings.TrimSpace(rel.Body)
	if len(notes) > 2000 {
		notes = notes[:2000] + "\n…"
	}
	htmlURL := rel.HTMLURL
	if !allowedRepoHTMLURL(htmlURL, repo) {
		htmlURL = "https://github.com/" + repo + "/releases"
	}
	avail := isNewerVersion(current, rel.TagName)
	canInstall := avail && assetName != "" && binURL != "" && sumURL != ""
	msg := "当前已是最新版本。"
	if avail {
		if canInstall {
			msg = "发现新版本，已提供 SHA-256 校验文件，可直接下载更新。"
		} else if assetName == "" {
			msg = "发现新版本，当前系统暂不支持自动替换，请前往 GitHub 下载。"
		} else {
			msg = "发现新版本，但发布包缺少对应平台产物或 SHA256SUMS.txt，请前往 GitHub 手动下载。"
		}
	}
	return updateInfo{
		Current:     current,
		Latest:      rel.TagName,
		Available:   avail,
		CanInstall:  canInstall,
		ReleaseURL:  htmlURL,
		Notes:       notes,
		Asset:       assetName,
		PublishedAt: rel.PublishedAt,
		Message:     msg,
	}, binURL, sumURL
}

func checkUpdate(ctx context.Context) (updateInfo, error) {
	rel, err := fetchLatestRelease(ctx, releaseAPI, releaseRepo, allowedReleaseURL)
	if err != nil {
		return updateInfo{Current: appVersion}, err
	}
	info, _, _ := buildUpdateInfo(rel, appVersion, releaseRepo, runtime.GOOS, runtime.GOARCH)
	return info, nil
}

func downloadBytes(ctx context.Context, rawURL string, limit int64, checkHost func(string) bool) ([]byte, error) {
	if checkHost != nil && !checkHost(rawURL) {
		return nil, errors.New("拒绝从非信任地址下载")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ai-net-gateway/"+appVersion)
	resp, err := updateHTTPClient(20*time.Second, checkHost).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("下载失败（HTTP %d）", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("下载内容超出大小限制")
	}
	return data, nil
}

func downloadVerifiedBinary(ctx context.Context, rawURL, expectedSHA256, targetDir string, checkHost func(string) bool) (string, error) {
	if checkHost != nil && !checkHost(rawURL) {
		return "", errors.New("拒绝从非信任地址下载更新包")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ai-net-gateway/"+appVersion)
	resp, err := updateHTTPClient(3*time.Minute, checkHost).Do(req)
	if err != nil {
		return "", errors.New("下载更新包失败，请检查网络后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("下载更新包失败（HTTP %d）", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(targetDir, ".ainet-update-*")
	if err != nil {
		return "", fmt.Errorf("当前程序目录不可写，请手动前往 GitHub 更新：%w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmpPath)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxBinaryBytes+1))
	closeErr := tmp.Close()
	if err != nil {
		return "", fmt.Errorf("下载中断：%w", err)
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n == 0 || n > maxBinaryBytes {
		return "", errors.New("更新包大小异常，已取消替换")
	}
	got := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(got), []byte(expectedSHA256)) != 1 {
		return "", errors.New("更新包 SHA-256 校验失败，已中止安装")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0755); err != nil {
			return "", err
		}
	}
	cleanup = false
	return tmpPath, nil
}

func replaceExecutable(exePath, tmpPath, goos string) error {
	if goos == "windows" {
		oldPath := exePath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exePath, oldPath); err != nil {
			return fmt.Errorf("无法替换当前程序文件：%w", err)
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			_ = os.Rename(oldPath, exePath)
			return fmt.Errorf("写入新版本失败，已恢复原文件：%w", err)
		}
		return nil
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		return fmt.Errorf("无法替换当前程序文件：%w", err)
	}
	return nil
}

func applyUpdate(ctx context.Context) (updateInfo, error) {
	return applyUpdateWith(ctx, releaseAPI, releaseRepo, appVersion, runtime.GOOS, runtime.GOARCH, allowedReleaseURL, "")
}

func applyUpdateWith(ctx context.Context, apiBase, repo, current, goos, goarch string, checkHost func(string) bool, overrideExe string) (updateInfo, error) {
	rel, err := fetchLatestRelease(ctx, apiBase, repo, checkHost)
	if err != nil {
		return updateInfo{Current: current}, err
	}
	info, binURL, sumURL := buildUpdateInfo(rel, current, repo, goos, goarch)
	if !info.Available {
		return info, nil
	}
	if !info.CanInstall {
		return info, errors.New(info.Message)
	}
	exePath := overrideExe
	if exePath == "" {
		p, err := os.Executable()
		if err != nil {
			return info, err
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		exePath = p
	}
	sumData, err := downloadBytes(ctx, sumURL, maxChecksumBytes, checkHost)
	if err != nil {
		return info, fmt.Errorf("获取 SHA-256 校验文件失败：%w", err)
	}
	expectedSum, err := parseChecksum(sumData, info.Asset)
	if err != nil {
		return info, err
	}
	tmpPath, err := downloadVerifiedBinary(ctx, binURL, expectedSum, filepath.Dir(exePath), checkHost)
	if err != nil {
		return info, err
	}
	if err := replaceExecutable(exePath, tmpPath, goos); err != nil {
		_ = os.Remove(tmpPath)
		return info, err
	}
	info.Applied = true
	info.Message = fmt.Sprintf("已校验并安装 %s，请退出后重新打开 AI Net 使用新版本。", info.Latest)
	return info, nil
}

func cleanupOldBinary() {
	if runtime.GOOS != "windows" {
		return
	}
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	_ = os.Remove(exePath + ".old")
}
