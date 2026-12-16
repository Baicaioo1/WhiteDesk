package updater

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.2.0", "1.1.1", 1},
		{"1.10.0", "1.2.0", 1},
		{"1.1.1", "v1.1.1", 0},
		{"1.1.0", "1.2.0", -1},
		{"2.0.0", "1.99.99", 1},
		{"1.2.0", "1.2.0-rc1", 1},
		{"1.2.0-beta", "1.2.0", -1},
		{"v1.2.0+build42", "1.2.0", 0},
	}
	for _, tc := range cases {
		got := CompareVersions(tc.a, tc.b)
		if (tc.want > 0 && got <= 0) || (tc.want < 0 && got >= 0) || (tc.want == 0 && got != 0) {
			t.Fatalf("CompareVersions(%q, %q) = %d, want sign %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestFormatNotes(t *testing.T) {
	raw := "## 本次更新内容\r\n- **Mac 权限修复**：自动识别升级签名变化\r\n- `Updater` 支持[查看详情](https://example.com)\r\n\r\n\r\n* 检查更新弹窗\r\n"
	got := FormatNotes(raw)
	if !strings.Contains(got, "【本次更新内容】") {
		t.Fatalf("missing heading format: %q", got)
	}
	if !strings.Contains(got, "• Mac 权限修复：自动识别升级签名变化") {
		t.Fatalf("missing bullet format: %q", got)
	}
	if strings.Contains(got, "**") || strings.Contains(got, "`") || strings.Contains(got, "https://example.com") {
		t.Fatalf("inline markdown not stripped cleanly: %q", got)
	}
	if strings.Contains(got, "\n\n\n") || strings.Contains(got, "\r") {
		t.Fatalf("extra blank lines or CR remain: %q", got)
	}

	if def := FormatNotes("   \n\n  "); def == "" {
		t.Fatal("empty notes did not return fallback text")
	}
}

func TestSelectDownloadURL(t *testing.T) {
	assets := []ReleaseAsset{
		{Name: "SHA256SUMS.txt", BrowserDownloadURL: "https://github.com/test/SHA256SUMS.txt"},
		{Name: "WhiteDesk-Windows-x64-Portable.exe", BrowserDownloadURL: "https://github.com/test/Portable.exe"},
		{Name: "WhiteDesk-Windows-x64-Setup.exe", BrowserDownloadURL: "https://github.com/test/Setup.exe"},
		{Name: "WhiteDesk-macOS-Universal.zip", BrowserDownloadURL: "https://github.com/test/macOS.zip"},
		{Name: "WhiteDesk-macOS-Universal.dmg", BrowserDownloadURL: "https://github.com/test/macOS.dmg"},
	}

	if got := SelectDownloadURL("darwin", assets, "https://github.com/test/rel"); got != "https://github.com/test/macOS.dmg" {
		t.Fatalf("darwin download = %q, want .dmg", got)
	}
	if got := SelectDownloadURL("windows", assets, "https://github.com/test/rel"); got != "https://github.com/test/Setup.exe" {
		t.Fatalf("windows download = %q, want Setup.exe", got)
	}

	unsafe := []ReleaseAsset{
		{Name: "WhiteDesk-macOS-Universal.dmg", BrowserDownloadURL: "file:///tmp/evil.dmg"},
	}
	if got := SelectDownloadURL("darwin", unsafe, "https://github.com/test/rel"); got != "https://github.com/test/rel" {
		t.Fatalf("unsafe asset URL was not rejected: %q", got)
	}
	if got := SelectDownloadURL("darwin", unsafe, "javascript:alert(1)"); got != ReleasesPageURL {
		t.Fatalf("unsafe html_url was not rejected: %q", got)
	}
}

func TestCheckLatestFromURL(t *testing.T) {
	var payload githubRelease
	var status = http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("missing User-Agent header")
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	payload = githubRelease{
		TagName:     "v1.2.0",
		Name:        "WhiteDesk v1.2.0",
		Body:        "### 本次更新\n- 修复 Mac 升级权限\n- 新增更新弹窗",
		HTMLURL:     "https://github.com/Baicaioo1/WhiteDesk/releases/tag/v1.2.0",
		PublishedAt: "2026-12-17T02:00:00Z",
		Assets: []ReleaseAsset{
			{Name: "WhiteDesk-macOS-Universal.dmg", BrowserDownloadURL: "https://example.com/WhiteDesk.dmg"},
			{Name: "WhiteDesk-Windows-x64-Setup.exe", BrowserDownloadURL: "https://example.com/WhiteDesk-Setup.exe"},
		},
	}

	info, hasUpdate, err := checkLatestFromURL(context.Background(), srv.URL, "1.1.1")
	if err != nil {
		t.Fatalf("checkLatestFromURL error: %v", err)
	}
	if !hasUpdate {
		t.Fatal("hasUpdate = false for 1.2.0 vs 1.1.1, want true")
	}
	if info.Version != "1.2.0" || info.PublishedAt != "2026-12-17" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if !strings.Contains(info.Notes, "• 修复 Mac 升级权限") {
		t.Fatalf("unexpected formatted notes: %q", info.Notes)
	}
	if runtime.GOOS == "darwin" && info.DownloadURL != "https://example.com/WhiteDesk.dmg" {
		t.Fatalf("darwin download URL = %q", info.DownloadURL)
	}
	if runtime.GOOS == "windows" && info.DownloadURL != "https://example.com/WhiteDesk-Setup.exe" {
		t.Fatalf("windows download URL = %q", info.DownloadURL)
	}

	_, hasSame, err := checkLatestFromURL(context.Background(), srv.URL, "1.2.0")
	if err != nil || hasSame {
		t.Fatalf("expected hasUpdate=false and nil err on equal version, got (%v, %v)", hasSame, err)
	}

	status = http.StatusInternalServerError
	if _, _, err := checkLatestFromURL(context.Background(), srv.URL, "1.1.1"); err == nil {
		t.Fatal("expected error on HTTP 500 response")
	}
}
