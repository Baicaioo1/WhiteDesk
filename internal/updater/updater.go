// Package updater checks GitHub Releases for new WhiteDesk builds and
// formats changelog notes for the Windows and macOS update dialogs.
package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"landesk/internal/config"
)

// ReleasesPageURL is the fallback GitHub Releases page for manual downloads.
const ReleasesPageURL = "https://github.com/" + config.GitHubRepo + "/releases/latest"

var latestAPIURL = "https://api.github.com/repos/" + config.GitHubRepo + "/releases/latest"

// ReleaseAsset describes a binary installer attached to a GitHub Release.
type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// ReleaseInfo describes the latest available release on GitHub.
type ReleaseInfo struct {
	Version     string
	TagName     string
	Title       string
	Notes       string
	RawBody     string
	ReleaseURL  string
	DownloadURL string
	PublishedAt string
}

type githubRelease struct {
	TagName     string         `json:"tag_name"`
	Name        string         `json:"name"`
	Body        string         `json:"body"`
	HTMLURL     string         `json:"html_url"`
	PublishedAt string         `json:"published_at"`
	Assets      []ReleaseAsset `json:"assets"`
}

var mdLinkRe = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)

// SafeHTTPURL reports whether raw is an explicit http:// or https:// URL.
func SafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return false
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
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
		return "本次更新包含性能优化与问题修复，点击“前往下载更新”即可获取最新安装包。"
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

// SelectDownloadURL chooses the best installer asset URL for the target OS,
// falling back to the release web page if no direct asset matches.
func SelectDownloadURL(goos string, assets []ReleaseAsset, htmlURL string) string {
	switch goos {
	case "darwin":
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, ".dmg") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.BrowserDownloadURL
			}
		}
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.Contains(nm, "macos") && strings.HasSuffix(nm, ".zip") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.BrowserDownloadURL
			}
		}
	case "windows":
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, "setup.exe") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.BrowserDownloadURL
			}
		}
		for _, a := range assets {
			nm := strings.ToLower(a.Name)
			if strings.HasSuffix(nm, ".exe") && SafeHTTPURL(a.BrowserDownloadURL) {
				return a.BrowserDownloadURL
			}
		}
	}
	if SafeHTTPURL(htmlURL) {
		return htmlURL
	}
	return ReleasesPageURL
}

// CheckLatest queries GitHub Releases for the newest release and compares it
// against currentVersion.
func CheckLatest(ctx context.Context, currentVersion string) (*ReleaseInfo, bool, error) {
	return checkLatestFromURL(ctx, latestAPIURL, currentVersion)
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

	cli := &http.Client{Timeout: 8 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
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

	info := &ReleaseInfo{
		Version:     ver,
		TagName:     tag,
		Title:       title,
		Notes:       FormatNotes(rel.Body),
		RawBody:     rel.Body,
		ReleaseURL:  relURL,
		DownloadURL: SelectDownloadURL(runtime.GOOS, rel.Assets, relURL),
		PublishedAt: pub,
	}
	return info, CompareVersions(info.Version, currentVersion) > 0, nil
}
