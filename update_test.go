package main

import (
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
	newPayload := []byte("ainet-v0.2.0-binary-fixture")
	sum := sha256.Sum256(newPayload)
	goodChecksum := hex.EncodeToString(sum[:]) + "  ainet-linux-amd64\n"
	badChecksum := strings.Repeat("0", 64) + "  ainet-linux-amd64\n"
	serveBad := false

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			rel := githubRelease{
				TagName: "v0.2.0",
				HTMLURL: "https://github.com/owner/repo/releases/tag/v0.2.0",
				Body:    "Bug fixes",
			}
			rel.Assets = []struct {
				Name               string `json:"name"`
				BrowserDownloadURL string `json:"browser_download_url"`
				Size               int64  `json:"size"`
			}{
				{Name: "ainet-linux-amd64", BrowserDownloadURL: srv.URL + "/download/ainet-linux-amd64", Size: int64(len(newPayload))},
				{Name: checksumAssetName, BrowserDownloadURL: srv.URL + "/download/SHA256SUMS.txt", Size: int64(len(goodChecksum))},
			}
			json.NewEncoder(w).Encode(rel)
		case "/download/ainet-linux-amd64":
			w.Write(newPayload)
		case "/download/SHA256SUMS.txt":
			if serveBad {
				w.Write([]byte(badChecksum))
			} else {
				w.Write([]byte(goodChecksum))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exe := filepath.Join(dir, "ainet-linux-amd64")
	if err := os.WriteFile(exe, []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}

	// Tampered checksum must fail and keep original binary intact.
	serveBad = true
	if _, err := applyUpdateWith(t.Context(), srv.URL, "owner/repo", "v0.1.0", "linux", "amd64", nil, exe); err == nil {
		t.Fatal("tampered binary should fail SHA-256 verification")
	}
	if data, _ := os.ReadFile(exe); string(data) != "old-binary" {
		t.Fatalf("original binary modified on bad checksum: %q", string(data))
	}

	// Valid checksum must replace executable atomically.
	serveBad = false
	info, err := applyUpdateWith(t.Context(), srv.URL, "owner/repo", "v0.1.0", "linux", "amd64", nil, exe)
	if err != nil || !info.Applied || info.Latest != "v0.2.0" {
		t.Fatalf("update failed: %+v, err=%v", info, err)
	}
	if data, _ := os.ReadFile(exe); string(data) != string(newPayload) {
		t.Fatalf("updated binary mismatch: %q", string(data))
	}
}
