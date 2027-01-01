package utils

import (
	"bytes"
	"encoding/binary"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"watgbridge/state"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

func TestTgPrepareVideo(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	state.State.Logger = zap.NewNop()

	dir := t.TempDir()
	makeVideo := func(name string, args ...string) string {
		path := filepath.Join(dir, name)
		if out, err := exec.Command("ffmpeg", append(append([]string{"-v", "error"}, args...), path)...).CombinedOutput(); err != nil {
			t.Fatalf("failed to make %s: %v: %s", name, err, out)
		}
		return path
	}
	// ffmpeg writes the index at the end unless told otherwise
	plain := makeVideo("plain.mp4", "-f", "lavfi", "-i", "testsrc2=size=480x270:rate=25:duration=3",
		"-f", "lavfi", "-i", "sine=duration=3", "-c:v", "mpeg4", "-c:a", "aac")
	rotated := makeVideo("rotated.mp4", "-display_rotation", "90", "-i", plain, "-c", "copy")
	streamable := makeVideo("streamable.mp4", "-i", plain, "-c", "copy", "-movflags", "+faststart")

	for _, tt := range []struct {
		name, path    string
		width, height int64
		changed       bool
	}{
		{"index at the end", plain, 480, 270, true},
		{"rotated", rotated, 270, 480, true},
		{"ready to stream", streamable, 480, 270, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := os.ReadFile(tt.path)
			if err != nil {
				t.Fatal(err)
			}

			// The file is trusted over what the sender reported
			got, meta := TgPrepareVideo(data, &waE2E.VideoMessage{
				Seconds: proto.Uint32(99), Width: proto.Uint32(1), Height: proto.Uint32(1),
			})

			if meta.Duration != 3 || meta.Width != tt.width || meta.Height != tt.height || !meta.SupportsStreaming {
				t.Errorf("unexpected metadata : %d s, %dx%d, streaming %v", meta.Duration, meta.Width, meta.Height, meta.SupportsStreaming)
			}
			if !mp4IndexComesFirst(got) {
				t.Error("expected the index to come first")
			}
			if changed := !bytes.Equal(got, data); changed != tt.changed {
				t.Errorf("expected changed to be %v, got %v", tt.changed, changed)
			}

			thumbnail, err := jpeg.DecodeConfig(bytes.NewReader(meta.Thumbnail))
			if err != nil {
				t.Fatalf("expected a JPEG thumbnail, got error : %v", err)
			}
			if max(thumbnail.Width, thumbnail.Height) != 320 || (thumbnail.Width > thumbnail.Height) != (tt.width > tt.height) {
				t.Errorf("unexpected thumbnail size %dx%d", thumbnail.Width, thumbnail.Height)
			}

			// Moving the index must not lose the rotation or the audio
			again := TgVideoMeta{}
			path := filepath.Join(t.TempDir(), "sent.mp4")
			if err := os.WriteFile(path, got, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := probeVideo(path, &again); err != nil {
				t.Fatal(err)
			}
			if again.Duration != 3 || again.Width != tt.width || again.Height != tt.height {
				t.Errorf("unexpected metadata in the sent file : %d s, %dx%d", again.Duration, again.Width, again.Height)
			}
			if !bytes.Contains(got, []byte("mp4a")) {
				t.Error("expected the sent file to have audio")
			}
		})
	}
}

func TestTgPrepareVideoFallsBackToWhatsAppMetadata(t *testing.T) {
	state.State.Logger = zap.NewNop()
	data := []byte("not a video")

	got, meta := TgPrepareVideo(data, &waE2E.VideoMessage{
		Seconds: proto.Uint32(12), Width: proto.Uint32(100), Height: proto.Uint32(200), JPEGThumbnail: []byte("thumbnail"),
	})

	if !bytes.Equal(got, data) {
		t.Errorf("expected the video to be left as is, got %q", got)
	}
	if meta.Duration != 12 || meta.Width != 100 || meta.Height != 200 || string(meta.Thumbnail) != "thumbnail" || meta.SupportsStreaming {
		t.Errorf("unexpected metadata : %+v", meta)
	}
}

func TestMp4IndexComesFirst(t *testing.T) {
	box := func(kind string, payload int) []byte {
		data := binary.BigEndian.AppendUint32(nil, uint32(8+payload))
		return append(append(data, kind...), make([]byte, payload)...)
	}
	largeBox := func(kind string, payload int) []byte {
		data := append(binary.BigEndian.AppendUint32(nil, 1), kind...)
		return append(binary.BigEndian.AppendUint64(data, uint64(16+payload)), make([]byte, payload)...)
	}
	join := func(boxes ...[]byte) []byte { return bytes.Join(boxes, nil) }

	for _, tt := range []struct {
		name string
		data []byte
		want bool
	}{
		{"index first", join(box("ftyp", 16), box("moov", 40), box("mdat", 90)), true},
		{"index last", join(box("ftyp", 16), box("mdat", 90), box("moov", 40)), false},
		{"after a large box", join(box("ftyp", 16), largeBox("free", 50), box("moov", 40)), true},
		{"no index", join(box("ftyp", 16), box("free", 8)), false},
		{"size past the end", box("ftyp", 16)[:12], false},
		{"size of zero", join(make([]byte, 8), box("moov", 40)), false},
		{"not an MP4", []byte("not a video"), false},
		{"empty", nil, false},
	} {
		if got := mp4IndexComesFirst(tt.data); got != tt.want {
			t.Errorf("%s : expected %v, got %v", tt.name, tt.want, got)
		}
	}
}
