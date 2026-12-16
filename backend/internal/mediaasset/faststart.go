package mediaasset

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const maxFaststartTopLevelBoxes = 64

// NeedsMP4Faststart reports whether path is an MP4/MOV container whose moov atom
// appears after its mdat atom. Non-MP4 files and already-faststart files return false, nil.
func NeedsMP4Faststart(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	fileSize := st.Size()
	if fileSize < 12 {
		return false, nil
	}

	var head [12]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	if string(head[4:8]) != "ftyp" {
		return false, nil
	}

	var (
		pos        int64
		hasMoov    bool
		hasMdat    bool
		moovOffset int64
		mdatOffset int64
	)

	for i := 0; i < maxFaststartTopLevelBoxes && pos+8 <= fileSize; i++ {
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return false, err
		}
		var boxHdr [8]byte
		if _, err := io.ReadFull(f, boxHdr[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return false, err
		}

		size32 := binary.BigEndian.Uint32(boxHdr[0:4])
		boxType := string(boxHdr[4:8])

		var boxSize int64
		switch size32 {
		case 0:
			boxSize = fileSize - pos
		case 1:
			if pos+16 > fileSize {
				return false, nil
			}
			var extHdr [8]byte
			if _, err := io.ReadFull(f, extHdr[:]); err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					return false, nil
				}
				return false, err
			}
			size64 := binary.BigEndian.Uint64(extHdr[:])
			if size64 < 16 || size64 > uint64(fileSize-pos) {
				return false, nil
			}
			boxSize = int64(size64)
		default:
			if size32 < 8 {
				return false, nil
			}
			boxSize = int64(size32)
		}

		if boxType == "moov" && !hasMoov {
			hasMoov = true
			moovOffset = pos
		} else if boxType == "mdat" && !hasMdat {
			hasMdat = true
			mdatOffset = pos
		}

		if hasMoov && hasMdat {
			return moovOffset > mdatOffset, nil
		}
		if boxSize <= 0 || pos > fileSize-boxSize {
			break
		}
		pos += boxSize
	}

	return hasMoov && hasMdat && moovOffset > mdatOffset, nil
}

// EnsureMP4Faststart losslessly remuxes an MP4/MOV file with moov at the beginning
// when NeedsMP4Faststart reports true. If no change is needed, it returns the current size and false.
func EnsureMP4Faststart(ctx context.Context, ffmpegPath, path string) (int64, bool, error) {
	if strings.TrimSpace(ffmpegPath) == "" {
		ffmpegPath = "ffmpeg"
	}

	info, err := os.Stat(path)
	if err != nil {
		return 0, false, err
	}
	origSize := info.Size()

	needs, err := NeedsMP4Faststart(path)
	if err != nil {
		return origSize, false, err
	}
	if !needs {
		return origSize, false, nil
	}

	tmpPath := path + ".faststart.tmp.mp4"
	cleanup := func() {
		_ = os.Remove(tmpPath)
	}
	cleanup()
	defer cleanup()

	if err := runFFmpegFaststart(ctx, ffmpegPath, path, tmpPath, true); err != nil {
		cleanup()
		if fallbackErr := runFFmpegFaststart(ctx, ffmpegPath, path, tmpPath, false); fallbackErr != nil {
			return origSize, false, fmt.Errorf("ffmpeg faststart failed (map 0: %v; fallback: %w)", err, fallbackErr)
		}
	}

	st, err := os.Stat(tmpPath)
	if err != nil {
		return origSize, false, fmt.Errorf("stat faststart output: %w", err)
	}
	if st.Size() <= 0 {
		return origSize, false, errors.New("faststart output is empty")
	}

	stillNeeds, err := NeedsMP4Faststart(tmpPath)
	if err != nil {
		return origSize, false, fmt.Errorf("verify faststart output: %w", err)
	}
	if stillNeeds {
		return origSize, false, errors.New("faststart output still has moov after mdat")
	}

	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return origSize, false, fmt.Errorf("chmod faststart output: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return origSize, false, fmt.Errorf("replace original file with faststart output: %w", err)
	}

	return st.Size(), true, nil
}

func runFFmpegFaststart(ctx context.Context, ffmpegPath, srcPath, dstPath string, mapAll bool) error {
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-y",
		"-i", srcPath,
		"-c", "copy",
	}
	if mapAll {
		args = append(args, "-map", "0")
	}
	args = append(args, "-movflags", "+faststart", "-f", "mp4", dstPath)

	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}
