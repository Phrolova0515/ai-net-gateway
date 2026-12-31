package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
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
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// Pin the existing official update key for builds made without release
// ldflags, including desktop previews. Never learn trust from a download.
const (
	officialRepo       = "Phrolova0515/ai-net-gateway"
	officialReleaseKey = "MCowBQYDK2VwAyEArwbctRGf05GImqWkvrnBMgKgwTSWyq3aW/t+B+psITg="
)

var (
	appVersion       = "dev"
	releaseRepo      = officialRepo
	releaseAPI       = "https://api.github.com"
	releasePublicKey string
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
	Selection   string `json:"selection,omitempty"`

	binaryURL, checksumsURL, signatureURL string
}

type releaseAsset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
	Size               int64  `json:"size"`
}

type githubRelease struct {
	ID          int64          `json:"id"`
	TagName     string         `json:"tag_name"`
	HTMLURL     string         `json:"html_url"`
	Body        string         `json:"body"`
	PublishedAt string         `json:"published_at"`
	Draft       bool           `json:"draft"`
	Prerelease  bool           `json:"prerelease"`
	Assets      []releaseAsset `json:"assets"`
}

const (
	checksumAssetName  = "SHA256SUMS.txt"
	signatureAssetName = checksumAssetName + ".sig"
	maxChecksumBytes   = 64 << 10
	maxBinaryBytes     = 128 << 20
)

func releaseAssetName(goos, goarch string) string {
	switch goos + "/" + goarch {
	case "windows/amd64":
		return "ainet.exe"
	case "darwin/arm64":
		return "AI-Net-macOS-arm64.zip"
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

func isNewerVersion(current, latest string) bool {
	if !semver.IsValid(latest) || semver.Canonical(latest) != latest {
		return false
	}
	if semver.Prerelease(latest) != "" && semver.Prerelease(current) == "" {
		return false
	}
	return current == "dev" || (semver.IsValid(current) && semver.Compare(latest, current) > 0)
}

func trustedKey(encoded string) ed25519.PublicKey {
	der, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil
	}
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil
	}
	pub, _ := k.(ed25519.PublicKey)
	return pub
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

func buildUpdateInfo(rel githubRelease, current, repo, goos, goarch string, key ed25519.PublicKey) updateInfo {
	name := releaseAssetName(goos, goarch)
	byName := make(map[string]releaseAsset)
	for _, a := range rel.Assets {
		byName[a.Name] = a
	}
	bin, sum, sig := byName[name], byName[checksumAssetName], byName[signatureAssetName]
	notes := strings.TrimSpace(rel.Body)
	if len(notes) > 2000 {
		notes = strings.ToValidUTF8(notes[:2000], "") + "\n…"
	}
	page := rel.HTMLURL
	if !allowedRepoHTMLURL(page, repo) {
		page = "https://github.com/" + repo + "/releases"
	}
	info := updateInfo{
		Current: current, Latest: rel.TagName, Asset: name, Notes: notes, PublishedAt: rel.PublishedAt, ReleaseURL: page,
		Available: !rel.Draft && !rel.Prerelease && isNewerVersion(current, rel.TagName),
		binaryURL: bin.BrowserDownloadURL, checksumsURL: sum.BrowserDownloadURL, signatureURL: sig.BrowserDownloadURL,
	}
	switch {
	case !info.Available:
		info.Message = "没有可安装的新版。"
	case name == "" || info.binaryURL == "" || info.checksumsURL == "":
		info.Message = "缺少适用的安装包或校验文件，请前往 GitHub 手动下载。"
	case len(key) != ed25519.PublicKeySize:
		info.Message = "当前客户端未内置有效的发布公钥，请从官方发布页手动安装一次带公钥的版本。"
	case info.signatureURL == "":
		info.Message = "新版缺少 SHA256SUMS.txt.sig 发布签名，已暂停安装。请等待发布者补齐签名。"
	default:
		// Pin the exact release and asset revisions displayed by the console.
		data, _ := json.Marshal([]any{repo, rel.ID, rel.TagName, bin, sum, sig})
		info.Selection = fmt.Sprintf("%x", sha256.Sum256(data))
		info.CanInstall = true
		info.Message = "安装前将验证发布签名和安装包的 SHA-256 校验值。"
	}
	return info
}

type updater struct {
	api, repo, current, osName, arch string
	publicKey                        ed25519.PublicKey
	checkHost                        func(string) bool
}

func updateKey(repo, encoded string) ed25519.PublicKey {
	if encoded == "" && repo == officialRepo {
		encoded = officialReleaseKey
	}
	return trustedKey(encoded)
}

func releaseUpdater() updater {
	return updater{releaseAPI, releaseRepo, appVersion, runtime.GOOS, runtime.GOARCH, updateKey(releaseRepo, releasePublicKey), allowedReleaseURL}
}

func (u updater) check(ctx context.Context) (updateInfo, error) {
	rel, err := fetchLatestRelease(ctx, u.api, u.repo, u.checkHost)
	if err != nil {
		return updateInfo{Current: u.current}, err
	}
	if rel.Draft || rel.Prerelease || semver.Canonical(rel.TagName) != rel.TagName || semver.Prerelease(rel.TagName) != "" {
		return updateInfo{}, errors.New("发布标签不是正式版本，请前往 GitHub 检查")
	}
	return buildUpdateInfo(rel, u.current, u.repo, u.osName, u.arch, u.publicKey), nil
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

func downloadVerifiedAsset(ctx context.Context, rawURL, expectedSHA256, targetDir string, checkHost func(string) bool) (string, error) {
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
	cleanup = false
	return tmpPath, nil
}

func executablePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

func (u updater) apply(ctx context.Context, selection, exePath string) (updateInfo, error) {
	if selection == "" {
		return updateInfo{}, errors.New("请先检查并确认更新版本")
	}
	info, err := u.check(ctx)
	if err != nil {
		return info, err
	}
	if !info.CanInstall || info.Selection != selection {
		return info, errors.New("发布版本或文件已变化，请重新检查后再确认安装")
	}
	if exePath == "" {
		exePath, err = executablePath()
		if err != nil {
			return info, err
		}
	}
	sums, err := downloadBytes(ctx, info.checksumsURL, maxChecksumBytes, u.checkHost)
	if err != nil {
		return info, fmt.Errorf("获取 SHA-256 校验文件失败：%w", err)
	}
	sig, err := downloadBytes(ctx, info.signatureURL, ed25519.SignatureSize, u.checkHost)
	if err != nil {
		return info, fmt.Errorf("获取发布签名失败：%w", err)
	}
	signed := append([]byte(u.repo+"\n"+info.Latest+"\n"), sums...)
	if !ed25519.Verify(u.publicKey, signed, sig) {
		return info, errors.New("发布签名无效，已中止安装")
	}
	expected, err := parseChecksum(sums, info.Asset)
	if err != nil {
		return info, err
	}
	target := exePath
	if u.osName == "darwin" {
		target = macInstallTarget(exePath)
	}
	tmp, err := downloadVerifiedAsset(ctx, info.binaryURL, expected, filepath.Dir(target), u.checkHost)
	if err != nil {
		return info, err
	}
	defer os.Remove(tmp)
	if err := ctx.Err(); err != nil {
		return info, err
	}
	if u.osName == "darwin" {
		err = installMacArchive(ctx, tmp, target, info.Latest, swapBundle)
	} else {
		err = replaceExecutable(exePath, tmp, u.osName)
	}
	if err != nil {
		return info, err
	}
	info.Applied = true
	info.Available = false
	info.CanInstall = false
	info.Selection = ""
	info.Message = fmt.Sprintf("已校验并安装 %s，请退出后重新打开 AI Net 使用新版本。", info.Latest)
	return info, nil
}
