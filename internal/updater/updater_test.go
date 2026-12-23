package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

	if nm, got := SelectSelfUpdateAsset("darwin", assets, "https://github.com/test/rel"); got != "https://github.com/test/macOS.zip" || nm != "WhiteDesk-macOS-Universal.zip" {
		t.Fatalf("darwin self-update = (%q, %q), want .zip", nm, got)
	}
	if nm, got := SelectSelfUpdateAsset("windows", assets, "https://github.com/test/rel"); got != "https://github.com/test/Portable.exe" || nm != "WhiteDesk-Windows-x64-Portable.exe" {
		t.Fatalf("windows self-update = (%q, %q), want Portable.exe", nm, got)
	}
	if snm, sgot := findSetupAsset(assets); sgot != "https://github.com/test/Setup.exe" || snm != "WhiteDesk-Windows-x64-Setup.exe" {
		t.Fatalf("setup asset = (%q, %q), want Setup.exe", snm, sgot)
	}
	if csum := findChecksumsAsset(assets); csum != "https://github.com/test/SHA256SUMS.txt" {
		t.Fatalf("checksums asset = %q", csum)
	}

	dmgOnly := []ReleaseAsset{
		{Name: "WhiteDesk-macOS-Universal.dmg", BrowserDownloadURL: "https://github.com/test/macOS.dmg"},
	}
	if got := SelectDownloadURL("darwin", dmgOnly, "https://github.com/test/rel"); got != "https://github.com/test/macOS.dmg" {
		t.Fatalf("darwin dmg fallback = %q", got)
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

func TestParseSHA256Sums(t *testing.T) {
	manifest := "# comment\n" +
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  WhiteDesk-Windows-x64-Portable.exe\n" +
		"BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB *dist/WhiteDesk-macOS-Universal.zip\n" +
		"short  bad.zip\n"
	if got := ParseSHA256Sums(manifest, "WhiteDesk-macOS-Universal.zip"); got != strings.Repeat("b", 64) {
		t.Fatalf("ParseSHA256Sums macOS = %q", got)
	}
	if got := ParseSHA256Sums(manifest, "WhiteDesk-Windows-x64-Portable.exe"); got != strings.Repeat("a", 64) {
		t.Fatalf("ParseSHA256Sums windows = %q", got)
	}
	if got := ParseSHA256Sums(manifest, "missing.zip"); got != "" {
		t.Fatalf("missing file returned %q, want empty", got)
	}
}

func TestDownloadFileChecksumAndCancel(t *testing.T) {
	saveUpdaterEndpoints(t)
	payload := bytes.Repeat([]byte("WhiteDeskSelfUpdatePayload!"), 4096)
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "update.bin")
	var lastDL int64
	if err := DownloadFile(context.Background(), srv.URL, dst, wantHex, func(dl, _ int64) {
		lastDL = dl
	}); err != nil {
		t.Fatalf("DownloadFile failed: %v", err)
	}
	if lastDL != int64(len(payload)) {
		t.Fatalf("progress downloaded = %d, want %d", lastDL, len(payload))
	}

	// Mismatched checksum must fail and remove the partial/corrupt file.
	badDst := filepath.Join(t.TempDir(), "bad.bin")
	if err := DownloadFile(context.Background(), srv.URL, badDst, strings.Repeat("0", 64), nil); err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if _, err := os.Stat(badDst); !os.IsNotExist(err) {
		t.Fatalf("corrupt download was not removed: %v", err)
	}

	// Cancelled context must fail cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelDst := filepath.Join(t.TempDir(), "cancel.bin")
	if err := DownloadFile(ctx, srv.URL, cancelDst, wantHex, nil); err == nil {
		t.Fatal("expected cancelled context error")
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

func saveUpdaterEndpoints(t *testing.T) {
	t.Helper()
	origAPI := latestAPIURL
	origWeb := latestWebURL
	origAtom := releasesAtomURL
	origDL := releaseDLBaseURL
	origExp := expandedAssetsBaseURL
	origAllowHTTP := allowTestHTTPURLs
	allowTestHTTPURLs = true
	apiRateLimitUntil.Store(0)
	t.Cleanup(func() {
		latestAPIURL = origAPI
		latestWebURL = origWeb
		releasesAtomURL = origAtom
		releaseDLBaseURL = origDL
		expandedAssetsBaseURL = origExp
		allowTestHTTPURLs = origAllowHTTP
		apiRateLimitUntil.Store(0)
	})
}

func TestCheckLatestFallbackOnRateLimit403(t *testing.T) {
	saveUpdaterEndpoints(t)

	var apiHits atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer apiSrv.Close()

	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Baicaioo1/WhiteDesk/releases/latest":
			http.Redirect(w, r, "/Baicaioo1/WhiteDesk/releases/tag/v1.2.6", http.StatusFound)
		case "/Baicaioo1/WhiteDesk/releases/download/v1.2.6/SHA256SUMS.txt":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(
				strings.Repeat("a", 64) + "  WhiteDesk-Windows-x64-Portable.exe\n" +
					strings.Repeat("b", 64) + "  WhiteDesk-Windows-x64-Setup.exe\n" +
					strings.Repeat("c", 64) + "  WhiteDesk-macOS-Universal.dmg\n" +
					strings.Repeat("d", 64) + "  WhiteDesk-macOS-Universal.zip\n",
			))
		case "/Baicaioo1/WhiteDesk/releases.atom":
			w.Header().Set("Content-Type", "application/atom+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v1.2.6</id>
    <updated>2026-12-23T19:08:11Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/Baicaioo1/WhiteDesk/releases/tag/v1.2.6"/>
    <title>WhiteDesk v1.2.6</title>
    <content type="html">&lt;h3&gt;中文更新摘要&lt;/h3&gt;&lt;ul&gt;&lt;li&gt;&lt;strong&gt;修复双开&lt;/strong&gt;：移除 &lt;code&gt;open -n&lt;/code&gt; &amp;amp; 刷缓存&lt;/li&gt;&lt;/ul&gt;</content>
  </entry>
</feed>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer webSrv.Close()

	latestAPIURL = apiSrv.URL
	latestWebURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/latest"
	releasesAtomURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases.atom"
	releaseDLBaseURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/download"
	expandedAssetsBaseURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/expanded_assets"

	info, hasUpdate, err := CheckLatest(context.Background(), "1.2.5")
	if err != nil {
		t.Fatalf("CheckLatest fallback failed: %v", err)
	}
	if !hasUpdate || info.Version != "1.2.6" || info.PublishedAt != "2026-12-23" {
		t.Fatalf("unexpected fallback info: hasUpdate=%v info=%+v", hasUpdate, info)
	}
	if !strings.Contains(info.Notes, "【中文更新摘要】") || !strings.Contains(info.Notes, "• 修复双开：移除 open -n & 刷缓存") {
		t.Fatalf("unexpected fallback notes: %q", info.Notes)
	}
	if info.ChecksumsURL != webSrv.URL+"/Baicaioo1/WhiteDesk/releases/download/v1.2.6/SHA256SUMS.txt" {
		t.Fatalf("unexpected ChecksumsURL: %q", info.ChecksumsURL)
	}
	if info.SetupURL != webSrv.URL+"/Baicaioo1/WhiteDesk/releases/download/v1.2.6/WhiteDesk-Windows-x64-Setup.exe" {
		t.Fatalf("unexpected SetupURL: %q", info.SetupURL)
	}
	if runtime.GOOS == "darwin" && info.AssetName != "WhiteDesk-macOS-Universal.zip" {
		t.Fatalf("darwin AssetName = %q", info.AssetName)
	}
	if runtime.GOOS == "windows" && info.AssetName != "WhiteDesk-Windows-x64-Portable.exe" {
		t.Fatalf("windows AssetName = %q", info.AssetName)
	}

	// Second call must skip the rate-limited API until X-RateLimit-Reset passes.
	if _, has2, err := CheckLatest(context.Background(), "1.2.5"); err != nil || !has2 {
		t.Fatalf("second CheckLatest failed: hasUpdate=%v err=%v", has2, err)
	}
	if got := apiHits.Load(); got != 1 {
		t.Fatalf("apiHits = %d, want 1 (rate-limit cooldown should skip API)", got)
	}
}

func TestCheckLatestWebFallbackExpandedAssets(t *testing.T) {
	saveUpdaterEndpoints(t)

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer apiSrv.Close()

	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Baicaioo1/WhiteDesk/releases/latest":
			http.Redirect(w, r, "/Baicaioo1/WhiteDesk/releases/tag/v1.2.6", http.StatusFound)
		case "/Baicaioo1/WhiteDesk/releases/expanded_assets/v1.2.6":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<ul>
<li><a href="/Baicaioo1/WhiteDesk/releases/download/v1.2.6/WhiteDesk-macOS-Universal.zip">zip</a></li>
<li><a href="/Baicaioo1/WhiteDesk/releases/download/v1.2.6/WhiteDesk-Windows-x64-Portable.exe">exe</a></li>
<li><a href="/Baicaioo1/WhiteDesk/releases/download/v1.2.6/WhiteDesk-Windows-x64-Setup.exe">setup</a></li>
<li><a href="/Baicaioo1/WhiteDesk/releases/download/v1.2.5/WhiteDesk-macOS-Universal.zip">old</a></li>
</ul>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer webSrv.Close()

	latestAPIURL = apiSrv.URL
	latestWebURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/latest"
	releasesAtomURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases.atom"
	releaseDLBaseURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/download"
	expandedAssetsBaseURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/expanded_assets"

	info, hasUpdate, err := CheckLatest(context.Background(), "1.2.5")
	if err != nil || !hasUpdate {
		t.Fatalf("expanded_assets fallback failed: hasUpdate=%v err=%v", hasUpdate, err)
	}
	if (runtime.GOOS == "darwin" || runtime.GOOS == "windows") && !strings.Contains(info.DownloadURL, "/releases/download/v1.2.6/") {
		t.Fatalf("unexpected DownloadURL from expanded_assets: %q", info.DownloadURL)
	}
	if assets := fetchWebReleaseAssets(context.Background(), "v1.2.6", "1.2.5"); len(assets) != 3 {
		t.Fatalf("expected 3 v1.2.6 assets (excluding v1.2.5), got %d: %+v", len(assets), assets)
	}
	if info.SetupURL != webSrv.URL+"/Baicaioo1/WhiteDesk/releases/download/v1.2.6/WhiteDesk-Windows-x64-Setup.exe" {
		t.Fatalf("unexpected SetupURL from expanded_assets: %q", info.SetupURL)
	}
}

func TestCheckLatestWebFallback200JSON(t *testing.T) {
	saveUpdaterEndpoints(t)

	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Baicaioo1/WhiteDesk/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v1.2.6"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer webSrv.Close()

	latestAPIURL = webSrv.URL + "/api-down"
	latestWebURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/latest"
	releasesAtomURL = webSrv.URL + "/none.atom"
	releaseDLBaseURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/download"
	expandedAssetsBaseURL = webSrv.URL + "/Baicaioo1/WhiteDesk/releases/expanded_assets"

	info, hasUpdate, err := CheckLatest(context.Background(), "1.2.5")
	if err != nil || !hasUpdate || info.TagName != "v1.2.6" {
		t.Fatalf("200 JSON fallback failed: hasUpdate=%v info=%+v err=%v", hasUpdate, info, err)
	}
}

func TestHTMLNotesToMarkdown(t *testing.T) {
	raw := `<h2>Title &amp; Notes</h2><ul><li><strong>One</strong>: <code>a &quot;b&quot;</code></li><li>Two<br/>Next</li></ul>`
	got := FormatNotes(htmlNotesToMarkdown(raw))
	for _, want := range []string{"【Title & Notes】", `• One: a "b"`, "• Two", "Next"} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatted html notes missing %q in %q", want, got)
		}
	}
}

func TestSafeDownloadURLWhitelist(t *testing.T) {
	orig := allowTestHTTPURLs
	allowTestHTTPURLs = false
	defer func() { allowTestHTTPURLs = orig }()

	okURLs := []string{
		"https://github.com/Baicaioo1/WhiteDesk/releases/download/v1.2.7/WhiteDesk-macOS-Universal.zip",
		"https://objects.githubusercontent.com/github-production-release-asset/12345",
		"https://release-assets.githubusercontent.com/github-production-release-asset/12345",
	}
	for _, u := range okURLs {
		if !SafeDownloadURL(u) {
			t.Fatalf("expected SafeDownloadURL(%q) = true", u)
		}
	}
	badURLs := []string{
		"http://github.com/Baicaioo1/WhiteDesk/releases/download/v1.2.7/a.zip",
		"http://127.0.0.1:8080/a.zip",
		"https://github.com/OtherUser/OtherRepo/releases/download/v1.0/a.zip",
		"https://evil.example.com/WhiteDesk.exe",
		"file:///tmp/WhiteDesk.dmg",
	}
	for _, u := range badURLs {
		if SafeDownloadURL(u) {
			t.Fatalf("expected SafeDownloadURL(%q) = false", u)
		}
	}
}
