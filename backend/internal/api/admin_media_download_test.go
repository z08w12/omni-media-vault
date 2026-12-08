package api

import (
	"context"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/video-site/backend/internal/auth"
	"github.com/video-site/backend/internal/catalog"
	"github.com/video-site/backend/internal/drives/localupload"
	"github.com/video-site/backend/internal/proxy"
)

func TestAdminMediaDownload(t *testing.T) {
	ctx := context.Background()
	cat := openRemoteUploadAPICatalog(t)
	for _, role := range []string{"admin", "user"} {
		id, err := cat.CreateUser(ctx, role, "test-hash", role)
		if err != nil {
			t.Fatal(err)
		}
		if err := cat.CreateSessionUntil(ctx, role, time.Now().Add(time.Hour), id); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	for _, media := range []catalog.Video{
		{ID: "video", FileID: "archive.mp4", FileName: `collection\现场视频.mp4`, MediaKind: "video"},
		{ID: "image", FileID: "image.bin", Ext: ".png", MediaKind: "image"},
		{ID: "missing", FileID: "deleted.mp4"},
	} {
		media.DriveID = localupload.DriveID
		if err := cat.UpsertVideo(ctx, &media); err != nil {
			t.Fatal(err)
		}
		if media.ID != "missing" {
			if err := os.WriteFile(filepath.Join(root, media.FileID), []byte("abcdefgh"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	registry := proxy.NewRegistry()
	registry.Set(localupload.DriveID, localupload.New(root))
	router := chi.NewRouter()
	(&AdminServer{Catalog: cat, Auth: &auth.Authenticator{Catalog: cat}, MediaProxy: proxy.New(registry)}).Register(router)

	for _, test := range []struct {
		name, id, token, method, byteRange, body, filename string
		status                                             int
	}{
		{name: "anonymous", id: "video", method: http.MethodGet, status: http.StatusUnauthorized},
		{name: "regular user", id: "video", token: "user", method: http.MethodGet, status: http.StatusForbidden},
		{name: "original video", id: "video", token: "admin", method: http.MethodGet, status: http.StatusOK, body: "abcdefgh", filename: "现场视频.mp4"},
		{name: "image range", id: "image", token: "admin", method: http.MethodGet, status: http.StatusPartialContent, byteRange: "bytes=2-4", body: "cde", filename: "media.png"},
		{name: "attachment metadata", id: "video", token: "admin", method: http.MethodHead, status: http.StatusOK, filename: "现场视频.mp4"},
		{name: "missing record", id: "unknown", token: "admin", method: http.MethodGet, status: http.StatusNotFound},
		{name: "missing storage file", id: "missing", token: "admin", method: http.MethodGet, status: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(test.method, "/admin/api/videos/"+test.id+"/download", nil)
			if test.token != "" {
				req.AddCookie(&http.Cookie{Name: "vs_admin", Value: test.token})
			}
			if test.byteRange != "" {
				req.Header.Set("Range", test.byteRange)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			disposition := response.Header().Get("Content-Disposition")
			if test.filename == "" {
				if disposition != "" {
					t.Fatalf("unexpected Content-Disposition %q on error", disposition)
				}
				return
			}
			kind, params, err := mime.ParseMediaType(disposition)
			if err != nil || kind != "attachment" || params["filename"] != test.filename {
				t.Fatalf("invalid Content-Disposition %q: %v", disposition, err)
			}
			if response.Body.String() != test.body || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected body or cache policy: %q %v", response.Body.String(), response.Header())
			}
		})
	}
}
