package utils

import (
	"bytes"
	"strings"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

const oggOpusMimeType = "audio/ogg; codecs=opus"

// isOggOpus reports whether data is an OGG file whose first stream is Opus.
func isOggOpus(data []byte) bool {
	return bytes.HasPrefix(data, []byte("OggS")) && bytes.Contains(data[:min(len(data), 128)], []byte("OpusHead"))
}

// waPlayableAudio maps audio types to what WhatsApp calls them. It plays these
// as they are.
var waPlayableAudio = map[string]string{
	"audio/mpeg":  "audio/mpeg",
	"audio/mp3":   "audio/mpeg",
	"audio/mp4":   "audio/mp4",
	"audio/m4a":   "audio/mp4",
	"audio/x-m4a": "audio/mp4",
	"audio/aac":   "audio/aac",
	"audio/amr":   "audio/amr",
	"audio/ogg":   "audio/ogg",
	"audio/opus":  "audio/ogg",
}

// waAudioMimeType returns the type to announce for unmodified audio.
func waAudioMimeType(mimeType string, data []byte) string {
	if isOggOpus(data) {
		return oggOpusMimeType
	}
	mimeType = strings.ToLower(mimeType)
	if known, ok := waPlayableAudio[mimeType]; ok {
		return known
	}
	return mimeType
}

// audioAsDocumentIfUnplayable turns audio files WhatsApp cannot play, such as
// FLAC, into documents. That way they arrive unmodified instead of re-encoded.
func audioAsDocumentIfUnplayable(msg *gotgbot.Message) *gotgbot.Message {
	audio := msg.Audio
	if audio == nil {
		return msg
	}
	if _, ok := waPlayableAudio[strings.ToLower(audio.MimeType)]; ok || audio.MimeType == "" {
		return msg
	}
	name := audio.FileName
	if name == "" {
		name = "audio"
	}
	changed := *msg
	changed.Audio = nil
	changed.Document = &gotgbot.Document{
		FileId: audio.FileId, FileUniqueId: audio.FileUniqueId,
		FileName: name, MimeType: audio.MimeType, FileSize: audio.FileSize,
	}
	return &changed
}

// imageThumbnail returns a small JPEG of an image, or nil if it is unreadable.
func imageThumbnail(data []byte) []byte {
	img, err := decodePreviewImage(data)
	if err != nil {
		return nil
	}
	thumbnail, _, _, err := scaleToJPEG(img, 160, 70)
	if err != nil {
		return nil
	}
	return thumbnail
}
