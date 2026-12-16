package mediaasset

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildBox32(boxType string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(8+len(payload)))
	buf.WriteString(boxType)
	buf.Write(payload)
	return buf.Bytes()
}

func buildBox64(boxType string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(1))
	buf.WriteString(boxType)
	_ = binary.Write(&buf, binary.BigEndian, uint64(16+len(payload)))
	buf.Write(payload)
	return buf.Bytes()
}

func TestNeedsMP4Faststart(t *testing.T) {
	dir := t.TempDir()

	t.Run("moov before mdat returns false", func(t *testing.T) {
		p := filepath.Join(dir, "fast.mp4")
		var data bytes.Buffer
		data.Write(buildBox32("ftyp", []byte("isom\x00\x00\x02\x00isom")))
		data.Write(buildBox32("moov", make([]byte, 16)))
		data.Write(buildBox32("mdat", make([]byte, 32)))
		if err := os.WriteFile(p, data.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		needs, err := NeedsMP4Faststart(p)
		if err != nil || needs {
			t.Fatalf("NeedsMP4Faststart = (%v, %v), want (false, nil)", needs, err)
		}
	})

	t.Run("moov after mdat returns true", func(t *testing.T) {
		p := filepath.Join(dir, "slow.media")
		var data bytes.Buffer
		data.Write(buildBox32("ftyp", []byte("isom\x00\x00\x02\x00isom")))
		data.Write(buildBox32("free", make([]byte, 8)))
		data.Write(buildBox32("mdat", make([]byte, 64)))
		data.Write(buildBox32("moov", make([]byte, 16)))
		if err := os.WriteFile(p, data.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		needs, err := NeedsMP4Faststart(p)
		if err != nil || !needs {
			t.Fatalf("NeedsMP4Faststart = (%v, %v), want (true, nil)", needs, err)
		}
	})

	t.Run("64-bit extended mdat followed by moov returns true", func(t *testing.T) {
		p := filepath.Join(dir, "ext64.mp4")
		var data bytes.Buffer
		data.Write(buildBox32("ftyp", []byte("isom\x00\x00\x02\x00isom")))
		data.Write(buildBox64("mdat", make([]byte, 48)))
		data.Write(buildBox32("moov", make([]byte, 16)))
		if err := os.WriteFile(p, data.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		needs, err := NeedsMP4Faststart(p)
		if err != nil || !needs {
			t.Fatalf("NeedsMP4Faststart = (%v, %v), want (true, nil)", needs, err)
		}
	})

	t.Run("non-MP4 files return false", func(t *testing.T) {
		jpegPath := filepath.Join(dir, "photo.jpg")
		if err := os.WriteFile(jpegPath, append([]byte{0xff, 0xd8, 0xff, 0xe0}, make([]byte, 32)...), 0o644); err != nil {
			t.Fatal(err)
		}
		needs, err := NeedsMP4Faststart(jpegPath)
		if err != nil || needs {
			t.Fatalf("JPEG NeedsMP4Faststart = (%v, %v), want (false, nil)", needs, err)
		}

		textPath := filepath.Join(dir, "note.txt")
		if err := os.WriteFile(textPath, []byte("hello world"), 0o644); err != nil {
			t.Fatal(err)
		}
		needs, err = NeedsMP4Faststart(textPath)
		if err != nil || needs {
			t.Fatalf("text NeedsMP4Faststart = (%v, %v), want (false, nil)", needs, err)
		}
	})
}
