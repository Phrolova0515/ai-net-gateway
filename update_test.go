package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOfficialReleaseKey(t *testing.T) {
	// Signed SHA256SUMS.txt from the previously shipped official release.
	const signed = `Phrolova0515/ai-net-gateway
v0.4.0
384ff51a1e44fa2740bfcf82fbc50949a5d4a4d065e004c69b5727989fea5bba  ainet.exe
f49d44788cbe7328d40cde420a1c1e7a5a2f08681456b4a79086d0a1e50e3697  ainet-linux-amd64
926d5ef6de245d365e4d8b50beeb9c90dc0c909ed7100009f275c3a17009b209  ainet-linux-arm64
c55c02b385407980fe645f81c8e5800474134d969e88b77b71bd37f7eebf3498  AI-Net-macOS-arm64.zip
`
	sig, err := base64.StdEncoding.DecodeString("pAUB/6kfF158Jw+tv/bpC6Gkvb0qzNUZmiYHDSExc0ScvcM+7xNR3N41WjXUTFnT+8jsmGwZ+z2BxJPBJobVAQ==")
	if err != nil {
		t.Fatal(err)
	}
	key := updateKey(officialRepo, "")
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(signed), sig) {
		t.Fatal("preview key did not verify the official v0.4.0 signature")
	}
	if releaseRepo == officialRepo && !key.Equal(releaseUpdater().publicKey) {
		t.Fatal("build key differs from the official update key")
	}
	if updateKey("owner/fork", "") != nil || updateKey(officialRepo, "malformed") != nil {
		t.Fatal("unexpected fallback to official trust")
	}
}

func TestPreviewUpdateEligibility(t *testing.T) {
	for _, platform := range []struct{ osName, arch, version string }{
		{"darwin", "arm64", "v0.4.0-desktop.2"}, {"windows", "amd64", "v0.4.0-desktop.1"},
	} {
		rel := githubRelease{TagName: "v0.5.0", Assets: []releaseAsset{
			{Name: releaseAssetName(platform.osName, platform.arch), BrowserDownloadURL: "https://github.com/bin"},
			{Name: checksumAssetName, BrowserDownloadURL: "https://github.com/sums"},
			{Name: signatureAssetName, BrowserDownloadURL: "https://github.com/sig"},
		}}
		check := func(key ed25519.PublicKey) updateInfo {
			return buildUpdateInfo(rel, platform.version, officialRepo, platform.osName, platform.arch, key)
		}
		key := updateKey(officialRepo, "")
		if r := check(key); !r.CanInstall || r.Selection == "" {
			t.Fatal(platform, r)
		}
		if r := check(nil); r.CanInstall || r.Selection != "" || !strings.Contains(r.Message, "公钥") {
			t.Fatal(platform, r)
		}
		rel.Assets = rel.Assets[:2]
		if r := check(key); r.CanInstall || r.Selection != "" || !strings.Contains(r.Message, signatureAssetName) {
			t.Fatal(platform, r)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	cases := []struct {
		cur, lat string
		want     bool
	}{
		{"v0.1.0", "v0.1.0", false},
		{"v0.1.0", "v0.1.1", true},
		{"v0.1.9", "v0.2.0", true},
		{"v1.0.0", "v0.9.9", false},
		{"v1.0.0-rc.1", "v1.0.0", true},
		{"v1.0.0", "v1.0.0-rc.1", false},
		{"dev", "v0.1.0", true},
		{"v1.0.0", "v1.1.0-beta.1", false},
		{"v1.0.0", "v-next", false},
		{"v1.1.0-rc.9", "v1.1.0-rc.10", true},
		{"v1.0.0", "v2", false},
		{"v0.1.0", "", false},
	}
	for _, tc := range cases {
		if got := isNewerVersion(tc.cur, tc.lat); got != tc.want {
			t.Errorf("isNewerVersion(%q, %q) = %v, want %v", tc.cur, tc.lat, got, tc.want)
		}
	}
}

func TestAllowedReleaseURLs(t *testing.T) {
	for _, u := range []string{
		"https://github.com/Phrolova0515/ai-net-gateway/releases/tag/v0.2.0",
		"https://objects.githubusercontent.com/some/asset",
		"https://release-assets.githubusercontent.com/some/asset",
	} {
		if !allowedReleaseURL(u) {
			t.Errorf("should allow %s", u)
		}
	}
	for _, u := range []string{
		"http://github.com/Phrolova0515/ai-net-gateway/releases",
		"https://evil.example.com/ainet.exe",
		"https://user:pass@github.com/Phrolova0515/ai-net-gateway/releases",
	} {
		if allowedReleaseURL(u) {
			t.Errorf("should reject %s", u)
		}
	}
	if !allowedRepoHTMLURL("https://github.com/Phrolova0515/ai-net-gateway/releases/tag/v0.2.0", "Phrolova0515/ai-net-gateway") {
		t.Fatal("valid release html url rejected")
	}
	if allowedRepoHTMLURL("https://github.com/other/repo/releases", "Phrolova0515/ai-net-gateway") {
		t.Fatal("foreign repo url accepted")
	}
}

func TestParseChecksum(t *testing.T) {
	payload := []byte("new-binary-content")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	sums := hexSum + "  bin/ainet.exe\n" + strings.Repeat("a", 64) + " *ainet-linux-amd64\n"
	got, err := parseChecksum([]byte(sums), "ainet.exe")
	if err != nil || got != hexSum {
		t.Fatalf("got %q, err %v", got, err)
	}
	if _, err := parseChecksum([]byte(sums), "missing.bin"); err == nil {
		t.Fatal("expected error for missing asset")
	}
}

func TestApplyUpdateVerifiedAndTampered(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	const asset = "ainet-linux-amd64"
	payload := []byte("ainet-v0.2.0-binary-fixture")
	sum := sha256.Sum256(payload)
	good := hex.EncodeToString(sum[:]) + "  " + asset + "\n"
	var scenario atomic.Value
	scenario.Store("valid")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := scenario.Load().(string)
		base := "http://" + r.Host + "/"
		sums := good
		if mode == "bad hash" {
			sums = strings.Repeat("0", 64) + "  " + asset + "\n"
		}
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			rel := githubRelease{TagName: "v0.2.0", Assets: []releaseAsset{
				{ID: 1, Name: asset, BrowserDownloadURL: base + asset},
				{ID: 2, Name: checksumAssetName, BrowserDownloadURL: base + checksumAssetName},
				{ID: 3, Name: signatureAssetName, BrowserDownloadURL: base + signatureAssetName},
			}}
			switch mode {
			case "new tag":
				rel.TagName = "v0.3.0"
			case "new asset":
				rel.Assets[0].ID++
			case "unsigned":
				rel.Assets = rel.Assets[:2]
			case "preview":
				rel.Prerelease = true
			}
			json.NewEncoder(w).Encode(rel)
		case "/" + asset:
			w.Write(payload)
		case "/" + checksumAssetName:
			w.Write([]byte(sums))
		case "/" + signatureAssetName:
			signed := "owner/repo\nv0.2.0\n" + sums
			if mode == "bad signature" {
				signed += "modified"
			}
			w.Write(ed25519.Sign(priv, []byte(signed)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u := updater{api: srv.URL, repo: "owner/repo", current: "v0.1.0", osName: "linux", arch: "amd64"}
	ctx := t.Context()
	if info, err := u.check(ctx); err != nil || info.CanInstall || !info.Available {
		t.Fatal("missing key must require manual update", info, err)
	}
	u.publicKey = trustedKey(base64.StdEncoding.EncodeToString(der))
	info, err := u.check(ctx)
	if err != nil || !info.CanInstall || info.Selection == "" {
		t.Fatal(info, err)
	}
	exe := filepath.Join(t.TempDir(), asset)
	if err := os.WriteFile(exe, []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"bad hash", "bad signature", "new tag", "new asset", "unsigned", "preview"} {
		scenario.Store(mode)
		if _, err := u.apply(ctx, info.Selection, exe); err == nil {
			t.Fatalf("accepted %s", mode)
		}
		if data, err := os.ReadFile(exe); err != nil || string(data) != "old-binary" {
			t.Fatal("installed invalid release", mode, err)
		}
	}
	scenario.Store("valid")
	result, err := u.apply(ctx, info.Selection, exe)
	if err != nil || !result.Applied || result.CanInstall || result.Available || result.Latest != "v0.2.0" {
		t.Fatal(result, err)
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != string(payload) {
		t.Fatal("wrong binary", err)
	}
}

func TestWindowsBackupOwnership(t *testing.T) {
	dir := t.TempDir()
	exe, tmp := filepath.Join(dir, "app.exe"), filepath.Join(dir, "download")
	backup := filepath.Join(exe+".ainet-rollback", "previous.exe")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(p, s string) {
		t.Helper()
		if b, err := os.ReadFile(p); err != nil || string(b) != s {
			t.Fatal(p, err)
		}
	}
	write(exe, "before")
	write(exe+".old", "independent")
	write(tmp, "after")
	if err := replaceExecutable(exe, tmp, "windows"); err != nil {
		t.Fatal(err)
	}
	check(exe, "after")
	check(backup, "before")
	write(backup, "changed")
	cleanupRollback(exe)
	check(backup, "changed")
	write(backup, "before")
	write(exe, "different")
	cleanupRollback(exe)
	check(backup, "before")
	write(exe, "after")
	cleanupRollback(exe)
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatal("backup not retired", err)
	}
	check(exe+".old", "independent")
}

func TestFailedInstallation(t *testing.T) {
	for _, failRestore := range []bool{false, true} {
		dir := t.TempDir()
		exe, tmp := filepath.Join(dir, "app.exe"), filepath.Join(dir, "download")
		backup := filepath.Join(exe+".ainet-rollback", "previous.exe")
		for path, data := range map[string]string{exe: "original", tmp: "replacement"} {
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		err := replaceWindows(exe, tmp, func(from, to string) error {
			if from == tmp || (from == backup && failRestore) {
				return os.ErrPermission
			}
			return os.Rename(from, to)
		})
		if err == nil {
			t.Fatal("simulated failure not reported")
		}
		where := exe
		if failRestore {
			where = backup
			if !strings.Contains(err.Error(), backup) {
				t.Fatal("no recovery path", err)
			}
		}
		if data, err := os.ReadFile(where); err != nil || string(data) != "original" {
			t.Fatal("lost original", err)
		}
	}
}

func TestStartupConfirmation(t *testing.T) {
	ready := false
	a := application{addr: host, owner: "test", onReady: func() { ready = true }}
	send := func(key, action string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://"+host+"/setup", strings.NewReader(`{"action":"`+action+`"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+key)
		a.ServeHTTP(w, r)
		return w
	}
	if w := send("test", "status"); ready || !strings.Contains(w.Body.String(), `"confirmStartup":true`) {
		t.Fatal(w.Body.String())
	}
	if w := send("wrong", "ready"); w.Code != 401 || ready {
		t.Fatal("accepted unauthenticated confirmation")
	}
	if w := send("test", "ready"); w.Code != 204 || !ready {
		t.Fatal("confirmation failed")
	}
}

func TestPendingRestart(t *testing.T) {
	a := application{addr: host, owner: "test"}
	a.installed.Store(&updateInfo{Applied: true, Latest: "v1.0.1"})
	for action, want := range map[string]int{"check-update": 200, "apply-update": 409} {
		r := httptest.NewRequest("POST", "http://"+host+"/setup", strings.NewReader(`{"action":"`+action+`"}`))
		r.Header.Set("Authorization", "Bearer test")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != want || (want == 200 && !strings.Contains(w.Body.String(), `"applied":true`)) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestServiceModeBlocksWebUpdateAndQuit(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "https://github.com/owner/repo/releases/download/v0.3.0/"
		json.NewEncoder(w).Encode(githubRelease{
			TagName: "v0.3.0",
			Assets: []releaseAsset{
				{ID: 1, Name: releaseAssetName("linux", "amd64"), BrowserDownloadURL: base + "ainet-linux-amd64"},
				{ID: 2, Name: "ainet.exe", BrowserDownloadURL: base + "ainet.exe"},
				{ID: 3, Name: "AI-Net-macOS-arm64.zip", BrowserDownloadURL: base + "AI-Net-macOS-arm64.zip"},
				{ID: 4, Name: "ainet-linux-arm64", BrowserDownloadURL: base + "ainet-linux-arm64"},
				{ID: 5, Name: checksumAssetName, BrowserDownloadURL: base + checksumAssetName},
				{ID: 6, Name: signatureAssetName, BrowserDownloadURL: base + signatureAssetName},
			},
		})
	}))
	defer srv.Close()

	origAPI, origRepo, origVer, origKey := releaseAPI, releaseRepo, appVersion, releasePublicKey
	releaseAPI = srv.URL
	releaseRepo = "owner/repo"
	appVersion = "v0.2.0"
	releasePublicKey = base64.StdEncoding.EncodeToString(der)
	defer func() {
		releaseAPI, releaseRepo, appVersion, releasePublicKey = origAPI, origRepo, origVer, origKey
	}()

	a := application{addr: host, owner: "test", serviceMode: true, quit: make(chan struct{}, 1)}
	send := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "http://"+host+"/setup", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer test")
		r.Header.Set("Content-Type", "application/json")
		a.ServeHTTP(w, r)
		return w
	}

	// Web UI quit must be rejected in service mode (prevents exit-0 stopping Restart=on-failure service).
	if w := send(`{"action":"quit"}`); w.Code != 409 {
		t.Fatalf("expected 409 for quit in serviceMode, got %d (%s)", w.Code, w.Body.String())
	}
	select {
	case <-a.quit:
		t.Fatal("quit channel signaled in serviceMode")
	default:
	}

	// Web UI apply-update must be rejected in service mode regardless of client payload fields.
	if w := send(`{"action":"apply-update","selection":"abc"}`); w.Code != 409 {
		t.Fatalf("expected 409 for apply-update in serviceMode, got %d (%s)", w.Code, w.Body.String())
	}
	if w := send(`{"action":"apply-update","selection":"abc","managed":true}`); w.Code != 409 {
		t.Fatalf("expected 409 even when client claims managed=true, got %d (%s)", w.Code, w.Body.String())
	}

	// Web UI check-update disables direct install and guides user to terminal menu regardless of client fields.
	if w := send(`{"action":"check-update"}`); w.Code != 200 || strings.Contains(w.Body.String(), `"canInstall":true`) || !strings.Contains(w.Body.String(), "终端菜单") {
		t.Fatalf("unexpected check-update response: %d %s", w.Code, w.Body.String())
	}
	if w := send(`{"action":"check-update","managed":true}`); w.Code != 200 || strings.Contains(w.Body.String(), `"canInstall":true`) {
		t.Fatalf("expected serviceMode check-update to ignore client flags: %d %s", w.Code, w.Body.String())
	}
}
