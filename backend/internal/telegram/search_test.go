package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFindCommand(t *testing.T) {
	cases := []struct {
		input     string
		wantFind  bool
		wantQuery string
		wantMode  string
	}{
		{"/find 北北学姐", true, "北北学姐", "default"},
		{"/find@z08w12_bot -v 黑丝 4K", true, "黑丝 4K", "video"},
		{"/so -a 写真", true, "写真", "all"},
		{"/search", true, "", "default"},
		{"/find -v", true, "", "video"},
		{"/status", false, "", ""},
		{"普通文本", false, "", ""},
	}
	for _, tc := range cases {
		isFind, q, mode := parseFindCommand(tc.input)
		if isFind != tc.wantFind || q != tc.wantQuery || mode != tc.wantMode {
			t.Fatalf("parseFindCommand(%q) = (%v, %q, %q), want (%v, %q, %q)",
				tc.input, isFind, q, mode, tc.wantFind, tc.wantQuery, tc.wantMode)
		}
	}
}

func TestRenderSearchPageAndCallbackSave(t *testing.T) {
	s, cat := testService(t)
	ctx := context.Background()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "sendMessage", "editMessageText":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]int{"message_id": 99}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
		}
	}))
	defer server.Close()
	s.client = &client{base: server.URL, token: "123:token", http: server.Client()}

	items := []MTProtoSearchItem{
		{
			Channel:   "crds555",
			ChannelID: "-1003537976891",
			ChatTitle: "极品汇总 <测试>",
			MsgID:     837,
			URL:       "https://t.me/crds555/837",
			UniqueID:  "tg:crds555_837",
			Kind:      "photo_comments",
			Replies:   3,
			Views:     12500,
			Title:     "#北北学姐 #黑丝 完整流出",
		},
		{
			Channel:   "-1001234567890",
			ChannelID: "-1001234567890",
			ChatTitle: "私密频道",
			MsgID:     42,
			URL:       "https://t.me/c/1234567890/42",
			UniqueID:  "tg:c_1234567890_42",
			Kind:      "video",
			Duration:  315,
			Size:      180 * 1024 * 1024,
			Title:     "4K 原片",
		},
	}

	sess := s.newSearchSession(42, 42, "北北学姐", "default", items)
	text, markup := renderSearchPage(sess)
	if !strings.Contains(text, "极品汇总 &lt;测试&gt;") || !strings.Contains(text, "💬3") || !strings.Contains(text, "05:15") || !strings.Contains(text, "180MB") {
		t.Fatalf("unexpected rendered text: %s", text)
	}
	if markup == nil || markup["inline_keyboard"] == nil {
		t.Fatal("missing inline keyboard")
	}

	// Simulate clicking "⬇️ #1" callback button
	cbUpdate := update{
		ID: 501,
		CallbackQuery: &callbackQuery{
			ID:   "cb-1",
			From: user{ID: 42},
			Message: &message{
				ID: 99,
				Chat: struct {
					ID   int64  `json:"id"`
					Type string `json:"type"`
				}{ID: 42, Type: "private"},
			},
			Data: searchCallbackPrefix + sess.ID + ":s:0",
		},
	}
	if err := s.accept(ctx, cbUpdate); err != nil {
		t.Fatalf("accept callback save failed: %v", err)
	}

	jobs, err := cat.ListImportJobs(ctx, "telegram", "", 0, 30)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected 1 queued job after callback save, got %d (err=%v)", len(jobs), err)
	}
	if jobs[0].RequestedTitle != "#北北学姐 #黑丝 完整流出" {
		t.Fatalf("unexpected job title: %q", jobs[0].RequestedTitle)
	}
	if !sess.Queued[0] {
		t.Fatal("expected session item 0 to be marked queued")
	}
}
