// Package updater checks GitHub Releases for new WhiteDesk builds and
// formats changelog notes for the Windows and macOS update dialogs.
package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"landesk/internal/config"
)

// ReleasesPageURL is the fallback GitHub Releases page for manual downloads.
const ReleasesPageURL = "https://github.com/" + config.GitHubRepo + "/releases/latest"

var (
	latestAPIURL          = "https://api.github.com/repos/" + config.GitHubRepo + "/releases/latest"
	latestWebURL          = ReleasesPageURL
	releasesAtomURL       = "https://github.com/" + config.GitHubRepo + "/releases.atom"
	releaseDLBaseURL      = "https://github.com/" + config.GitHubRepo + "/releases/download"
	expandedAssetsBaseURL = "https://github.com/" + config.GitHubRepo + "/releases/expanded_assets"
	apiRateLimitUntil     atomic.Int64
	allowTestHTTPURLs     bool
)

// ReleaseAsset describes a binary installer attached to a GitHub Release.
type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// ReleaseInfo describes the latest available release on GitHub.
type ReleaseInfo struct {
	Version        string
	TagName        string
	Title          string
	Notes          string
	RawBody        string
	ReleaseURL     string
	AssetName      string
	DownloadURL    string
	SetupAssetName string
	SetupURL       string
	ChecksumsURL   string
	PublishedAt    string
}

// ProgressFunc reports in-app update progress (percent < 0 indicates indeterminate activity).
type ProgressFunc func(stage string, percent int)

type githubRelease struct {
	TagName     string         `json:"tag_name"`
	Name        string         `json:"name"`
	Body        string         `json:"body"`
	HTMLURL     string         `json:"html_url"`
	PublishedAt string         `json:"published_at"`
	Assets      []ReleaseAsset `json:"assets"`
}

var (
	mdLinkRe            = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	expandedAssetHrefRe = regexp.MustCompile(`href="([^"]*/releases/download/[^"/?#]+/([^"/?#]+))"`)
	htmlOpenHeadingRe   = regexp.MustCompile(`(?i)<h[1-6][^>]*>`)
	htmlCloseHeadingRe  = regexp.MustCompile(`(?i)</h[1-6]>`)
	htmlOpenListItemRe  = regexp.MustCompile(`(?i)<li[^>]*>`)
	htmlLineBreakRe     = regexp.MustCompile(`(?i)<(?:br\s*/?|/(?:p|div|ul|ol|li))>`)
	htmlAnyTagRe        = regexp.MustCompile(`<[^>]+>`)
)

// SafeHTTPURL reports whether raw is an explicit http:// or https:// URL.
func SafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return false
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// SafeDownloadURL reports whether raw is an HTTPS URL hosted on official GitHub domains.
// Package tests may enable allowTestHTTPURLs to exercise local httptest servers.
func SafeDownloadURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Host == "" {
		return false
	}
	if allowTestHTTPURLs && (u.Scheme == "http" || u.Scheme == "https") {
		h := strings.ToLower(u.Hostname())
		if h == "127.0.0.1" || h == "localhost" || h == "::1" {
			return true
		}
	}
	if u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "github.com":
		return strings.HasPrefix(strings.ToLower(u.Path), "/"+strings.ToLower(config.GitHubRepo)+"/")
	case "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	default:
		return false
	}
}

type semver struct {
	nums [3]int
	pre  string
}

func parseVersion(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = strings.TrimSpace(s[idx+1:])
		s = s[:idx]
	}
	if s == "" {
		return semver{}, false
	}
	parts := strings.Split(s, ".")
	var out semver
	out.pre = pre
	for i := 0; i < len(parts) && i < 3; i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil || n < 0 {
			return semver{}, false
		}
		out.nums[i] = n
	}
	return out, true
}

// CompareVersions compares two SemVer strings (with optional leading "v"),
// returning >0 if a > b, <0 if a < b, and 0 if equal.
func CompareVersions(a, b string) int {
	va, okA := parseVersion(a)
	vb, okB := parseVersion(b)
	if !okA && !okB {
		return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if !okA {
		return -1
	}
	if !okB {
		return 1
	}
	for i := 0; i < 3; i++ {
		if va.nums[i] > vb.nums[i] {
			return 1
		}
		if va.nums[i] < vb.nums[i] {
			return -1
		}
	}
	if va.pre == "" && vb.pre != "" {
		return 1
	}
	if va.pre != "" && vb.pre == "" {
		return -1
	}
	return strings.Compare(va.pre, vb.pre)
}

// FormatNotes cleans GitHub Release Markdown into readable plain text for
// native Win32 and Cocoa scrollable text panes.
func FormatNotes(md string) string {
	s := strings.ReplaceAll(md, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")

	out := make([]string, 0, len(lines))
	blankRun := 0
	for _, raw := range lines {
		ln := strings.TrimRight(raw, " \t")
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			if len(out) > 0 && blankRun == 0 {
				out = append(out, "")
				blankRun = 1
			}
			continue
		}
		blankRun = 0

		// Convert markdown headings (# Heading) to clear section headers.
		if strings.HasPrefix(trimmed, "#") {
			h := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			h = stripInlineMD(h)
			if h != "" {
				out = append(out, "【"+h+"】")
			}
			continue
		}

		// Convert unordered bullets (- / *) while preserving leading indentation.
		leadLen := len(ln) - len(strings.TrimLeft(ln, " "))
		rest := ln[leadLen:]
		if strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "* ") {
			indent := strings.Repeat(" ", leadLen)
			body := stripInlineMD(strings.TrimSpace(rest[2:]))
			out = append(out, indent+"• "+body)
			continue
		}

		out = append(out, stripInlineMD(ln))
	}

	res := strings.TrimSpace(strings.Join(out, "\n"))
	if res == "" {
		return "本次更新包含性能优化与问题修复，点击“立即更新”即可在应用内完成升级。"
	}
	return res
}

func stripInlineMD(s string) string {
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	return s
}

// SelectDownloadURL chooses the best self-update installer asset URL for the
// target OS, falling back to the release web page if no direct asset matches.
func SelectDownloadURL(goos string, assets []ReleaseAsset, htmlURL string) string {
	_, u := SelectSelfUpdateAsset(goos, assets, htmlURL)
	return u
}

// SelectSelfUpdateAsset picks the preferred archive/executable for silent in-app
// self-updating (macOS prefers .zip; Windows prefers standalone Portable .exe).
func SelectSelfUpdateAsset(goos string, assets []ReleaseAsset, htmlURL string) (name, url string) {
	switch goos {
	case "darwin":
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.Contains(nm, "macos") && strings.HasSuffix(nm, ".zip") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.Name, a.BrowserDownloadURL
			}
		}
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, ".zip") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.Name, a.BrowserDownloadURL
			}
		}
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, ".dmg") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.Name, a.BrowserDownloadURL
			}
		}
	case "windows":
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.Contains(nm, "portable") && strings.HasSuffix(nm, ".exe") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.Name, a.BrowserDownloadURL
			}
		}
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, ".exe") && !strings.HasSuffix(nm, "setup.exe") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.Name, a.BrowserDownloadURL
			}
		}
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, ".exe") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.Name, a.BrowserDownloadURL
			}
		}
	}
	if SafeHTTPURL(htmlURL) {
		return "", htmlURL
	}
	return "", ReleasesPageURL
}

func findSetupAsset(assets []ReleaseAsset) (name, url string) {
	for _, a := range assets {
		nm := strings.ToLower(a.Name)
		if strings.HasSuffix(nm, "setup.exe") && SafeHTTPURL(a.BrowserDownloadURL) {
			return a.Name, a.BrowserDownloadURL
		}
	}
	return "", ""
}

func findChecksumsAsset(assets []ReleaseAsset) string {
	for _, a := range assets {
		nm := strings.ToLower(strings.TrimSpace(a.Name))
		if (nm == "sha256sums.txt" || strings.HasSuffix(nm, "sha256sums.txt")) && SafeHTTPURL(a.BrowserDownloadURL) {
			return a.BrowserDownloadURL
		}
	}
	return ""
}

// ParseSHA256Sums extracts the expected 64-char lowercase hex SHA-256 digest
// for filename from a GNU/BSD sha256sum manifest.
func ParseSHA256Sums(content, filename string) string {
	want := strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/")))
	if want == "" {
		return ""
	}
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := fields[0]
		if !isHex64(sum) {
			continue
		}
		entryName := strings.TrimSpace(strings.TrimPrefix(fields[1], "*"))
		entryBase := strings.ToLower(filepath.Base(strings.ReplaceAll(entryName, "\\", "/")))
		if entryBase == want {
			return strings.ToLower(sum)
		}
	}
	return ""
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// FetchExpectedSHA256 downloads checksumsURL and returns the digest for assetName.
func FetchExpectedSHA256(ctx context.Context, checksumsURL, assetName string) (string, error) {
	if checksumsURL == "" || assetName == "" {
		return "", nil
	}
	if !SafeDownloadURL(checksumsURL) {
		return "", fmt.Errorf("无效校验文件地址")
	}
	subCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(subCtx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "WhiteDesk/"+strings.TrimSpace(config.AppVersion))

	cli := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 12 * time.Second,
		},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("获取 SHA256 校验失败 (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	digest := ParseSHA256Sums(string(body), assetName)
	if digest == "" {
		return "", fmt.Errorf("校验清单中未找到 %s", assetName)
	}
	return digest, nil
}

// DownloadFile downloads downloadURL to dstPath with live byte progress and
// optional SHA-256 verification. Incomplete or mismatched files are removed.
func DownloadFile(ctx context.Context, downloadURL, dstPath, expectedSHA256 string, onProgress func(downloaded, total int64)) error {
	if !SafeDownloadURL(downloadURL) {
		return fmt.Errorf("无效的更新下载地址")
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "WhiteDesk/"+strings.TrimSpace(config.AppVersion))

	cli := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 25 * time.Second,
		},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载安装包失败 (HTTP %d)", resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	removeOnErr := true
	defer func() {
		_ = f.Close()
		if removeOnErr {
			_ = os.Remove(dstPath)
		}
	}()

	hasher := sha256.New()
	mw := io.MultiWriter(f, hasher)
	total := resp.ContentLength
	var downloaded int64
	var lastReported int64
	lastTick := time.Now()
	buf := make([]byte, 32<<10)

	if onProgress != nil {
		onProgress(0, total)
	}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := mw.Write(buf[:n]); wErr != nil {
				return wErr
			}
			downloaded += int64(n)
			if onProgress != nil && (downloaded-lastReported >= 64<<10 || time.Since(lastTick) >= 80*time.Millisecond) {
				onProgress(downloaded, total)
				lastReported = downloaded
				lastTick = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if onProgress != nil {
		onProgress(downloaded, total)
	}
	if total > 0 && downloaded != total {
		return fmt.Errorf("下载不完整（%d / %d 字节）", downloaded, total)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if expectedSHA256 != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(actual, expectedSHA256) {
			return fmt.Errorf("安装包 SHA256 校验不匹配，已中止安装")
		}
	}
	removeOnErr = false
	return nil
}

func formatMB(n int64) string {
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

// CheckLatest queries GitHub Releases for the newest release and compares it
// against currentVersion, falling back to non-API github.com web endpoints when
// api.github.com is rate-limited (HTTP 403/429) or unreachable.
func CheckLatest(ctx context.Context, currentVersion string) (*ReleaseInfo, bool, error) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
	}

	var apiErr error
	if time.Now().Unix() >= apiRateLimitUntil.Load() {
		apiCtx, apiCancel := context.WithTimeout(ctx, 5*time.Second)
		info, hasUpdate, err := checkLatestFromURL(apiCtx, latestAPIURL, currentVersion)
		apiCancel()
		if err == nil {
			return info, hasUpdate, nil
		}
		apiErr = err
	}

	info, hasUpdate, webErr := checkLatestFromWeb(ctx, currentVersion)
	if webErr == nil {
		return info, hasUpdate, nil
	}
	if apiErr != nil {
		return nil, false, fmt.Errorf("%v；网页回退失败：%v", apiErr, webErr)
	}
	return nil, false, webErr
}

func newHTTPClient(respHeaderTimeout time.Duration, noRedirect bool) *http.Client {
	cli := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: respHeaderTimeout,
		},
	}
	if noRedirect {
		cli.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return cli
}

func recordRateLimit(resp *http.Response) bool {
	if resp == nil || (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests) {
		return false
	}
	remaining := strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining"))
	resetRaw := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset"))
	if resp.StatusCode != http.StatusTooManyRequests && remaining != "0" && resetRaw == "" {
		return false
	}
	until := time.Now().Add(10 * time.Minute).Unix()
	if resetUnix, err := strconv.ParseInt(resetRaw, 10, 64); err == nil && resetUnix > time.Now().Unix() {
		until = resetUnix
	}
	apiRateLimitUntil.Store(until)
	return true
}

func checkLatestFromURL(ctx context.Context, endpoint, currentVersion string) (*ReleaseInfo, bool, error) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "WhiteDesk/"+strings.TrimSpace(currentVersion))

	resp, err := newHTTPClient(8*time.Second, false).Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if endpoint == latestAPIURL && recordRateLimit(resp) {
			return nil, false, fmt.Errorf("GitHub API 限流 (状态码 %d)", resp.StatusCode)
		}
		return nil, false, fmt.Errorf("GitHub API 返回状态码 %d", resp.StatusCode)
	}

	var rel githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, false, fmt.Errorf("解析更新信息失败: %w", err)
	}

	tag := strings.TrimSpace(rel.TagName)
	ver := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
	if ver == "" {
		ver = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(rel.Name), "v"), "V")
	}
	if ver == "" {
		return nil, false, fmt.Errorf("未从 GitHub Release 中获取到有效版本号")
	}

	title := strings.TrimSpace(rel.Name)
	if title == "" {
		title = "WhiteDesk " + tag
	}
	pub := strings.TrimSpace(rel.PublishedAt)
	if len(pub) >= 10 {
		pub = pub[:10]
	}
	relURL := rel.HTMLURL
	if !SafeHTTPURL(relURL) {
		relURL = ReleasesPageURL
	}

	assetName, dlURL := SelectSelfUpdateAsset(runtime.GOOS, rel.Assets, relURL)
	setupName, setupURL := findSetupAsset(rel.Assets)
	info := &ReleaseInfo{
		Version:        ver,
		TagName:        tag,
		Title:          title,
		Notes:          FormatNotes(rel.Body),
		RawBody:        rel.Body,
		ReleaseURL:     relURL,
		AssetName:      assetName,
		DownloadURL:    dlURL,
		SetupAssetName: setupName,
		SetupURL:       setupURL,
		ChecksumsURL:   findChecksumsAsset(rel.Assets),
		PublishedAt:    pub,
	}
	return info, CompareVersions(info.Version, currentVersion) > 0, nil
}

func checkLatestFromWeb(ctx context.Context, currentVersion string) (*ReleaseInfo, bool, error) {
	tag, relURL, err := resolveLatestTagFromWeb(ctx, latestWebURL, currentVersion)
	if err != nil {
		return nil, false, err
	}
	ver := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
	if ver == "" {
		return nil, false, fmt.Errorf("未从 GitHub Releases 页面获取到有效版本号")
	}
	if !SafeHTTPURL(relURL) {
		relURL = ReleasesPageURL
	}

	var (
		assets []ReleaseAsset
		title  string
		pub    string
		body   string
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		assets = fetchWebReleaseAssets(ctx, tag, currentVersion)
	}()
	go func() {
		defer wg.Done()
		title, pub, body = fetchAtomReleaseEntry(ctx, releasesAtomURL, tag, currentVersion)
	}()
	wg.Wait()

	if title == "" {
		title = "WhiteDesk " + tag
	}
	assetName, dlURL := SelectSelfUpdateAsset(runtime.GOOS, assets, relURL)
	setupName, setupURL := findSetupAsset(assets)
	info := &ReleaseInfo{
		Version:        ver,
		TagName:        tag,
		Title:          title,
		Notes:          FormatNotes(body),
		RawBody:        body,
		ReleaseURL:     relURL,
		AssetName:      assetName,
		DownloadURL:    dlURL,
		SetupAssetName: setupName,
		SetupURL:       setupURL,
		ChecksumsURL:   findChecksumsAsset(assets),
		PublishedAt:    pub,
	}
	return info, CompareVersions(info.Version, currentVersion) > 0, nil
}

func resolveLatestTagFromWeb(ctx context.Context, webURL, currentVersion string) (tag, relURL string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, webURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "WhiteDesk/"+strings.TrimSpace(currentVersion))

	resp, err := newHTTPClient(8*time.Second, true).Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if loc == "" {
			return "", "", fmt.Errorf("GitHub Releases 页面未返回重定向地址")
		}
		resolved, pErr := req.URL.Parse(loc)
		if pErr != nil {
			return "", "", pErr
		}
		const marker = "/releases/tag/"
		idx := strings.Index(resolved.Path, marker)
		if idx < 0 {
			return "", "", fmt.Errorf("无法从重定向地址识别最新版本：%s", resolved.Path)
		}
		rawTag := strings.Trim(resolved.Path[idx+len(marker):], "/")
		if slash := strings.IndexByte(rawTag, '/'); slash >= 0 {
			rawTag = rawTag[:slash]
		}
		tag, err = url.PathUnescape(rawTag)
		if err != nil || strings.TrimSpace(tag) == "" {
			return "", "", fmt.Errorf("无法解析最新版本标签：%q", rawTag)
		}
		return strings.TrimSpace(tag), resolved.String(), nil
	}

	if resp.StatusCode == http.StatusOK {
		var payload struct {
			TagName string `json:"tag_name"`
		}
		if dErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); dErr != nil {
			return "", "", fmt.Errorf("解析 GitHub Releases JSON 失败: %w", dErr)
		}
		tag = strings.TrimSpace(payload.TagName)
		if tag == "" {
			return "", "", fmt.Errorf("GitHub Releases JSON 缺少 tag_name")
		}
		relURL = req.URL.Scheme + "://" + req.URL.Host + "/" + config.GitHubRepo + "/releases/tag/" + url.PathEscape(tag)
		return tag, relURL, nil
	}

	return "", "", fmt.Errorf("GitHub Releases 页面返回状态码 %d", resp.StatusCode)
}

func fetchWebReleaseAssets(ctx context.Context, tag, currentVersion string) []ReleaseAsset {
	escTag := url.PathEscape(tag)
	dlBase := strings.TrimRight(releaseDLBaseURL, "/") + "/" + escTag
	sumsURL := dlBase + "/SHA256SUMS.txt"
	ua := "WhiteDesk/" + strings.TrimSpace(currentVersion)

	if body, _, ok := httpGetSmall(ctx, sumsURL, ua, 256<<10); ok {
		seen := make(map[string]bool)
		var out []ReleaseAsset
		for _, rawLine := range strings.Split(string(body), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 || !isHex64(fields[0]) {
				continue
			}
			entryName := strings.TrimSpace(strings.TrimPrefix(fields[1], "*"))
			base := filepath.Base(strings.ReplaceAll(entryName, "\\", "/"))
			key := strings.ToLower(base)
			if base == "" || base == "." || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ReleaseAsset{
				Name:               base,
				BrowserDownloadURL: dlBase + "/" + url.PathEscape(base),
			})
		}
		if len(out) > 0 {
			if !seen["sha256sums.txt"] {
				out = append(out, ReleaseAsset{Name: "SHA256SUMS.txt", BrowserDownloadURL: sumsURL})
			}
			return out
		}
	}

	expURL := strings.TrimRight(expandedAssetsBaseURL, "/") + "/" + escTag
	body, baseURL, ok := httpGetSmall(ctx, expURL, ua, 512<<10)
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	var out []ReleaseAsset
	for _, m := range expandedAssetHrefRe.FindAllStringSubmatch(string(body), -1) {
		rawHref := html.UnescapeString(m[1])
		if !strings.Contains(rawHref, "/releases/download/"+escTag+"/") && !strings.Contains(rawHref, "/releases/download/"+tag+"/") {
			continue
		}
		name, err := url.PathUnescape(m[2])
		if err != nil || strings.TrimSpace(name) == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		resolved, err := baseURL.Parse(rawHref)
		if err != nil || !SafeHTTPURL(resolved.String()) {
			continue
		}
		seen[key] = true
		out = append(out, ReleaseAsset{Name: name, BrowserDownloadURL: resolved.String()})
	}
	return out
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID      string     `xml:"id"`
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
	Content string     `xml:"content"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
}

func fetchAtomReleaseEntry(ctx context.Context, atomURL, tag, currentVersion string) (title, pub, body string) {
	data, _, ok := httpGetSmall(ctx, atomURL, "WhiteDesk/"+strings.TrimSpace(currentVersion), 512<<10)
	if !ok {
		return "", "", ""
	}
	var feed atomFeed
	if err := xml.Unmarshal(data, &feed); err != nil {
		return "", "", ""
	}
	escTag := url.PathEscape(tag)
	for _, e := range feed.Entries {
		matched := strings.HasSuffix(strings.TrimSpace(e.ID), "/"+tag)
		if !matched {
			for _, l := range e.Links {
				href := strings.TrimSpace(l.Href)
				if strings.HasSuffix(href, "/releases/tag/"+tag) || strings.HasSuffix(href, "/releases/tag/"+escTag) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		title = strings.TrimSpace(e.Title)
		pub = strings.TrimSpace(e.Updated)
		if len(pub) >= 10 {
			pub = pub[:10]
		}
		return title, pub, htmlNotesToMarkdown(e.Content)
	}
	return "", "", ""
}

func httpGetSmall(ctx context.Context, rawURL, ua string, limit int64) ([]byte, *url.URL, bool) {
	if !SafeHTTPURL(rawURL) {
		return nil, nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, false
	}
	req.Header.Set("User-Agent", ua)
	resp, err := newHTTPClient(8*time.Second, false).Do(req)
	if err != nil {
		return nil, nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, nil, false
	}
	return data, resp.Request.URL, true
}

func htmlNotesToMarkdown(s string) string {
	s = htmlOpenHeadingRe.ReplaceAllString(s, "\n## ")
	s = htmlCloseHeadingRe.ReplaceAllString(s, "\n")
	s = htmlOpenListItemRe.ReplaceAllString(s, "\n- ")
	s = htmlLineBreakRe.ReplaceAllString(s, "\n")
	s = htmlAnyTagRe.ReplaceAllString(s, "")
	return strings.TrimSpace(html.UnescapeString(s))
}
