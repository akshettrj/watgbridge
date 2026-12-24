package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

func TestAudioFormats(t *testing.T) {
	out := filepath.Join(t.TempDir(), "a.ogg")
	if msg, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=d=1", "-c:a", "libopus", out).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg unavailable: %v %s", err, msg)
	}
	opus, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !isOggOpus(opus) || isOggOpus([]byte("ID3")) || isOggOpus(nil) {
		t.Fatal("OGG Opus detection is wrong")
	}
	if got := waAudioMimeType("audio/ogg", opus); got != oggOpusMimeType {
		t.Fatal(got)
	}
	if got := waAudioMimeType("audio/mpeg", []byte("ID3")); got != "audio/mpeg" {
		t.Fatal(got)
	}

	mp3 := &gotgbot.Message{Audio: &gotgbot.Audio{MimeType: "audio/mpeg"}}
	if audioAsDocumentIfUnplayable(mp3) != mp3 {
		t.Fatal("MP3 changed")
	}
	flac := &gotgbot.Message{Caption: "c", Audio: &gotgbot.Audio{FileId: "F", FileName: "x.flac", MimeType: "audio/flac"}}
	doc := audioAsDocumentIfUnplayable(flac)
	if doc.Audio != nil || doc.Document.FileId != "F" || doc.Document.FileName != "x.flac" || doc.Caption != "c" || flac.Audio == nil {
		t.Fatalf("got %+v", doc)
	}
}
