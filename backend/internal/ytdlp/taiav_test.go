package ytdlp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type taiAVTestTransport func(*http.Request) (*http.Response, error)

func (transport taiAVTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestResolveTaiAVPlayback(t *testing.T) {
	const page = "https://taiav.com/video/example"
	const markup = "<title>示例 &amp; 标题</title><script>var hd = 'auto';" +
		"$.ajax({type: 'GET', url:`/api/getmovie?type=${hd}&amp;id=abcdef123456abcdef123456`," +
		"success: function(data) { m3u8 = data.m3u8; }});</script>"
	for _, tc := range []struct{ name, html, payload, wantManifest, wantError string }{
		{"public playlist", markup, `{"m3u8":"/media/video.m3u8?token=test"}`, "https://taiav.com/media/video.m3u8?token=test", ""},
		{"unrelated playback URL", markup, `{"m3u8":"https://other.example/video.m3u8"}`, "", "播放清单地址无效"},
		{"no public stream", markup, `{"message":"未公开"}`, "", "未提供公开可用"},
		{"unknown player", "<title>Example</title>", "", "", errTaiAVPlayerMissing.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apiCalls := 0
			client := &http.Client{Transport: taiAVTestTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Hostname() != "taiav.com" || req.Header.Get("Cookie") != "" {
					t.Fatalf("unexpected target or credentials: %s", req.URL.Hostname())
				}
				var body string
				switch req.URL.Path {
				case "/video/example":
					body = tc.html
				case "/api/getmovie":
					apiCalls++
					if req.URL.Query().Get("id") != "abcdef123456abcdef123456" || req.URL.Query().Get("type") != "auto" ||
						req.Header.Get("X-Requested-With") != "XMLHttpRequest" || req.Referer() != page {
						t.Fatalf("unexpected playback request: %s", req.URL)
					}
					body = tc.payload
				default:
					t.Fatalf("unexpected request path: %s", req.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			got, err := resolveTaiAVPlayback(context.Background(), client, taiAVPage(page+"?private=value"))
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want %q", err, tc.wantError)
				}
				if tc.payload == "" && (apiCalls != 0 || !errors.Is(err, errTaiAVPlayerMissing)) {
					t.Fatal("unrecognized page should fall back without calling the playback API")
				}
				return
			}
			if err != nil || apiCalls != 1 || got.manifest != tc.wantManifest || got.title != "示例 & 标题" || got.referer != page {
				t.Fatalf("playback = %+v; API calls = %d; %v", got, apiCalls, err)
			}
		})
	}
}

func TestTaiAVPageLeavesOtherLinksToExistingExtractors(t *testing.T) {
	for _, source := range []string{
		"https://example.com/video/example", "https://taiav.com.evil.example/video", "https://taiav.com:8080/video",
		"https://member@taiav.com/video", "https://taiav.com/file.m3u8", "https://taiav.com/file.mp4",
	} {
		if taiAVPage(source) != nil {
			t.Errorf("unexpected site-specific resolution for %q", source)
		}
	}
}
