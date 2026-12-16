package proxy

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func minimalMP4Header() []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(16))
	buf.WriteString("ftyp")
	buf.WriteString("isom")
	_ = binary.Write(&buf, binary.BigEndian, uint32(0))
	buf.WriteString("moov")
	buf.Write(make([]byte, 32))
	return buf.Bytes()
}

func TestServeLocalAccel(t *testing.T) {
	dataDir := t.TempDir()
	libDir := filepath.Join(dataDir, "telegram", "library")
	uploadsDir := filepath.Join(dataDir, "uploads")
	previewsDir := filepath.Join(dataDir, "previews", "thumbs")
	backupsDir := filepath.Join(dataDir, "backups")
	for _, dir := range []string{libDir, uploadsDir, previewsDir, backupsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	mediaPath := filepath.Join(libDir, "tg-123.media")
	if err := os.WriteFile(mediaPath, minimalMP4Header(), 0o644); err != nil {
		t.Fatal(err)
	}

	specialName := "测试 视频#1%.mp4"
	specialPath := filepath.Join(uploadsDir, specialName)
	if err := os.WriteFile(specialPath, minimalMP4Header(), 0o644); err != nil {
		t.Fatal(err)
	}

	thumbPath := filepath.Join(previewsDir, "v1.jpg")
	if err := os.WriteFile(thumbPath, []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}, 0o644); err != nil {
		t.Fatal(err)
	}

	privatePath := filepath.Join(uploadsDir, "private.mp4")
	if err := os.WriteFile(privatePath, minimalMP4Header(), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dataDir, "video-site.db")
	if err := os.WriteFile(dbPath, []byte("sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	backupFile := filepath.Join(backupsDir, "a.tar")
	if err := os.WriteFile(backupFile, []byte("tar"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := New(NewRegistry())
	p.SetNginxAccel(dataDir, "/_internal_media")

	t.Run("telegram .media MP4 emits X-Accel-Redirect with sniffed video/mp4", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/p/stream/telegram-local/tg-123.media", nil)
		req.Header.Set("X-Nginx-Accel", "1")
		rr := httptest.NewRecorder()

		handled := p.ServeLocalAccel(rr, req, mediaPath, "")
		if !handled {
			t.Fatal("expected ServeLocalAccel to handle request")
		}
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		if got := rr.Header().Get("X-Accel-Redirect"); got != "/_internal_media/telegram/library/tg-123.media" {
			t.Fatalf("X-Accel-Redirect = %q", got)
		}
		if got := rr.Header().Get("Content-Type"); got != "video/mp4" {
			t.Fatalf("Content-Type = %q, want video/mp4", got)
		}
		if got := rr.Header().Get("Accept-Ranges"); got != "bytes" {
			t.Fatalf("Accept-Ranges = %q, want bytes", got)
		}
	})

	t.Run("escapes special filename characters and preserves download disposition", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/p/upload/1", nil)
		req.Header.Set("X-Nginx-Accel", "1")
		rr := httptest.NewRecorder()

		handled := p.ServeLocalAccel(rr, req, specialPath, "clip.mp4")
		if !handled {
			t.Fatal("expected ServeLocalAccel to handle special filename")
		}
		want := "/_internal_media/uploads/%E6%B5%8B%E8%AF%95%20%E8%A7%86%E9%A2%91%231%25.mp4"
		if got := rr.Header().Get("X-Accel-Redirect"); got != want {
			t.Fatalf("X-Accel-Redirect = %q, want %q", got, want)
		}
		if rr.Header().Get("Content-Disposition") == "" {
			t.Fatal("expected Content-Disposition to be set for downloadName")
		}
	})

	t.Run("preserves existing Cache-Control header in ServeLocal", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/p/thumb/v1?v=1", nil)
		req.Header.Set("X-Nginx-Accel", "1")
		rr := httptest.NewRecorder()
		rr.Header().Set("Cache-Control", "private, max-age=31536000, immutable")

		p.ServeLocal(rr, req, thumbPath)
		if got := rr.Header().Get("Cache-Control"); got != "private, max-age=31536000, immutable" {
			t.Fatalf("Cache-Control = %q", got)
		}
		if got := rr.Header().Get("X-Accel-Redirect"); got != "/_internal_media/previews/thumbs/v1.jpg" {
			t.Fatalf("X-Accel-Redirect = %q", got)
		}
	})

	t.Run("falls back to Go serving without X-Nginx-Accel header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/p/thumb/v1", nil)
		rr := httptest.NewRecorder()

		p.ServeLocal(rr, req, thumbPath)
		if got := rr.Header().Get("X-Accel-Redirect"); got != "" {
			t.Fatalf("expected no X-Accel-Redirect, got %q", got)
		}
		if rr.Code != http.StatusOK || rr.Body.Len() == 0 {
			t.Fatalf("expected fallback body, code=%d len=%d", rr.Code, rr.Body.Len())
		}
	})

	t.Run("rejects non-whitelisted data paths", func(t *testing.T) {
		for _, pth := range []string{dbPath, backupFile} {
			req := httptest.NewRequest(http.MethodGet, "/p/test", nil)
			req.Header.Set("X-Nginx-Accel", "1")
			rr := httptest.NewRecorder()
			if p.ServeLocalAccel(rr, req, pth, "") {
				t.Fatalf("expected %q to be rejected by whitelist", pth)
			}
			if rr.Header().Get("X-Accel-Redirect") != "" {
				t.Fatalf("unexpected X-Accel-Redirect for %q", pth)
			}
		}
	})

	t.Run("falls back when file is not world-readable on Unix", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX 0600 other-read permission bit is not enforced by os.Chmod on Windows")
		}
		req := httptest.NewRequest(http.MethodGet, "/p/upload/private", nil)
		req.Header.Set("X-Nginx-Accel", "1")
		rr := httptest.NewRecorder()
		if p.ServeLocalAccel(rr, req, privatePath, "") {
			t.Fatal("expected 0600 file to fall back to Go serving")
		}
	})
}
