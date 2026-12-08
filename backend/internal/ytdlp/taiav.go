package ytdlp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const taiAVUserAgent = "Mozilla/5.0"

var (
	errTaiAVPlayerMissing = errors.New("网页没有提供可识别的播放器")
	taiAVPlaybackURL      = regexp.MustCompile("(?i)\\burl\\s*:\\s*`/api/getmovie\\?type=\\$\\{hd\\}&id=([a-f0-9]{24})`")
	taiAVDefaultQuality   = regexp.MustCompile(`(?i)\b(?:var|let|const)\s+hd\s*=\s*['"]([a-z0-9_-]{1,16})['"]`)
	taiAVTitle            = regexp.MustCompile(`(?is)<title\b[^>]*>([^<]*)</title>`)
)

type taiAVPlayback struct {
	manifest string
	referer  string
	title    string
}

func taiAVPage(raw string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	u.Scheme = "https"
	if !validTaiAVURL(u) {
		return nil
	}
	path := strings.ToLower(u.Path)
	if strings.HasSuffix(path, ".m3u8") || strings.HasSuffix(path, ".mp4") {
		return nil
	}
	u.Fragment = ""
	return u
}

func validTaiAVURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") &&
		(strings.EqualFold(u.Hostname(), "taiav.com") || strings.EqualFold(u.Hostname(), "www.taiav.com"))
}

func resolveTaiAVPlayback(ctx context.Context, client *http.Client, page *url.URL) (taiAVPlayback, error) {
	var result taiAVPlayback
	if !validTaiAVURL(page) {
		return result, errors.New("网页地址无效")
	}
	data, effectivePage, err := readTaiAVResource(ctx, client, page, "", 2<<20)
	if err != nil {
		return result, fmt.Errorf("网页读取失败：%w", err)
	}
	markup := html.UnescapeString(string(data))
	player := taiAVPlaybackURL.FindStringSubmatch(markup)
	quality := taiAVDefaultQuality.FindStringSubmatch(markup)
	if len(player) == 0 || len(quality) == 0 {
		return result, errTaiAVPlayerMissing
	}

	endpoint := effectivePage.ResolveReference(&url.URL{Path: "/api/getmovie"})
	endpoint.RawQuery = url.Values{"id": {player[1]}, "type": {quality[1]}}.Encode()
	referer := *effectivePage
	referer.RawQuery = ""
	referer.ForceQuery = false
	referer.Fragment = ""
	result.referer = referer.String()
	data, _, err = readTaiAVResource(ctx, client, endpoint, result.referer, 64<<10)
	if err != nil {
		return taiAVPlayback{}, fmt.Errorf("网页播放接口读取失败：%w", err)
	}
	var playerResponse struct {
		Manifest string `json:"m3u8"`
	}
	if err := json.Unmarshal(data, &playerResponse); err != nil {
		return taiAVPlayback{}, errors.New("网页播放接口未返回有效数据")
	}
	if strings.TrimSpace(playerResponse.Manifest) == "" {
		return taiAVPlayback{}, errors.New("网页未提供公开可用的播放清单")
	}
	manifest, err := effectivePage.Parse(strings.TrimSpace(playerResponse.Manifest))
	if err != nil || !validTaiAVURL(manifest) || !strings.HasSuffix(strings.ToLower(manifest.Path), ".m3u8") {
		return taiAVPlayback{}, errors.New("网页返回的播放清单地址无效")
	}
	manifest.Fragment = ""
	result.manifest = manifest.String()
	if title := taiAVTitle.FindStringSubmatch(markup); len(title) > 0 {
		result.title = strings.TrimSpace(title[1])
	}
	return result, nil
}

func readTaiAVResource(ctx context.Context, client *http.Client, u *url.URL, referer string, limit int64) ([]byte, *url.URL, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, errors.New("请求地址无效")
	}
	request.Header.Set("User-Agent", taiAVUserAgent)
	if referer != "" {
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Referer", referer)
		request.Header.Set("X-Requested-With", "XMLHttpRequest")
	} else {
		request.Header.Set("Accept", "text/html")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, errors.New("无法连接站点")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, nil, errors.New("站点响应读取失败或超过大小限制")
	}
	return data, response.Request.URL, nil
}

func newTaiAVClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{},
		Timeout:   15 * time.Second,
		CheckRedirect: func(request *http.Request, previous []*http.Request) error {
			if len(previous) >= 3 || !validTaiAVURL(request.URL) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}
