package utils

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.uber.org/zap"
)

// videoToolTimeout keeps a stuck ffmpeg from holding up the messages that follow.
const videoToolTimeout = time.Minute

// TgVideoMeta is what Telegram clients need to lay out a video and to play it
// while it downloads. Zero values mean unknown.
type TgVideoMeta struct {
	Duration          int64 // in seconds
	Width             int64 // as displayed, after any rotation
	Height            int64
	Thumbnail         []byte // JPEG
	SupportsStreaming bool
}

// ThumbnailFile returns the thumbnail as an upload, or nil if there is none.
func (m TgVideoMeta) ThumbnailFile() gotgbot.InputFile {
	if len(m.Thumbnail) == 0 {
		return nil
	}
	return &gotgbot.FileReader{Name: "thumbnail.jpg", Data: bytes.NewReader(m.Thumbnail)}
}

// TgPrepareVideo returns a WhatsApp video ready to be sent to Telegram, and the
// metadata to send with it. Telegram only works the metadata out by itself for
// small files (up to about 10 MB). Without it, larger videos have no duration or
// preview and can't be played before they are fully downloaded.
//
// The video is returned as is, unless its index is at the end of the file. Then
// the index is moved to the front without re-encoding, as players need it first.
//
// Errors are only logged, because the video can still be sent.
func TgPrepareVideo(data []byte, videoMsg *waE2E.VideoMessage) ([]byte, TgVideoMeta) {
	logger := state.State.Logger

	// What the sender reported is used for anything that can't be read from the file
	meta := TgVideoMeta{
		Duration:          int64(videoMsg.GetSeconds()),
		Width:             int64(videoMsg.GetWidth()),
		Height:            int64(videoMsg.GetHeight()),
		Thumbnail:         videoMsg.GetJPEGThumbnail(),
		SupportsStreaming: mp4IndexComesFirst(data),
	}

	dir, err := os.MkdirTemp("", "wtgvideo_*")
	if err != nil {
		logger.Warn("failed to create temp directory for video", zap.Error(err))
		return data, meta
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, "video")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		logger.Warn("failed to write temp file for video", zap.Error(err))
		return data, meta
	}

	if err := probeVideo(path, &meta); err != nil {
		logger.Warn("failed to read video metadata", zap.Error(err))
	}

	if thumbnail, err := videoThumbnail(path); err != nil {
		logger.Warn("failed to generate video thumbnail", zap.Error(err))
	} else {
		meta.Thumbnail = thumbnail
	}

	if !meta.SupportsStreaming {
		if remuxed, err := moveMp4IndexToFront(path); err != nil {
			logger.Warn("failed to make video streamable", zap.Error(err))
		} else {
			data, meta.SupportsStreaming = remuxed, true
		}
	}

	return data, meta
}

// probeVideo reads the duration and dimensions of a video with ffprobe.
func probeVideo(path string, meta *TgVideoMeta) error {
	ctx, cancel := context.WithTimeout(context.Background(), videoToolTimeout)
	defer cancel()

	// "V" leaves out cover art, which also counts as a video stream
	output, err := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-select_streams", "V:0",
		"-show_entries", "stream=width,height:stream_side_data=rotation:format=duration",
		"-of", "json",
		path,
	).Output()
	if err != nil {
		return fmt.Errorf("ffprobe failed: %w", err)
	}

	var probed struct {
		Streams []struct {
			Width    int64 `json:"width"`
			Height   int64 `json:"height"`
			SideData []struct {
				Rotation float64 `json:"rotation"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(output, &probed); err != nil {
		return fmt.Errorf("failed to parse ffprobe output: %w", err)
	}
	if len(probed.Streams) == 0 {
		return errors.New("no video stream found")
	}

	stream := probed.Streams[0]
	meta.Width, meta.Height = stream.Width, stream.Height
	for _, sideData := range stream.SideData {
		if int(math.Abs(sideData.Rotation))%180 == 90 {
			meta.Width, meta.Height = stream.Height, stream.Width
		}
	}
	if duration, err := strconv.ParseFloat(probed.Format.Duration, 64); err == nil && duration > 0 {
		meta.Duration = max(1, int64(math.Round(duration)))
	}
	return nil
}

// videoThumbnail makes a JPEG within the limits of the Bot API (320px, 200 kB)
// out of the first frames of a video, skipping the black ones it may start with.
func videoThumbnail(path string) ([]byte, error) {
	// Scaling first, as the thumbnail filter keeps all the frames it compares in memory
	thumbnail, err := runFfmpeg(
		"-i", path,
		"-map", "0:V:0",
		"-vf", "scale=320:320:force_original_aspect_ratio=decrease,thumbnail=30",
		"-frames:v", "1",
		"-q:v", "4",
		"-f", "mjpeg",
		"-",
	)
	if err != nil {
		return nil, err
	}
	if len(thumbnail) == 0 || len(thumbnail) > 200*1000 {
		return nil, fmt.Errorf("unusable thumbnail of %d bytes", len(thumbnail))
	}
	return thumbnail, nil
}

func moveMp4IndexToFront(path string) ([]byte, error) {
	output := path + ".mp4"
	if _, err := runFfmpeg(
		"-i", path,
		"-map", "0:V:0",
		"-map", "0:a:0?",
		"-c", "copy",
		"-movflags", "+faststart",
		output,
	); err != nil {
		return nil, err
	}
	return os.ReadFile(output)
}

func runFfmpeg(args ...string) ([]byte, error) {
	ffmpegExec := state.State.Config.FfmpegExecutable
	if ffmpegExec == "" {
		ffmpegExec = "ffmpeg"
	}

	ctx, cancel := context.WithTimeout(context.Background(), videoToolTimeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, ffmpegExec, append([]string{"-v", "error", "-y"}, args...)...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg failed: %w: %s", err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// mp4IndexComesFirst reports whether the index of an MP4 (moov) comes before the
// media itself (mdat), so that it can be played while it downloads.
func mp4IndexComesFirst(data []byte) bool {
	for len(data) >= 8 {
		switch string(data[4:8]) {
		case "moov":
			return true
		case "mdat":
			return false
		}

		size := uint64(binary.BigEndian.Uint32(data))
		if size == 1 && len(data) >= 16 { // the actual size follows the type
			size = binary.BigEndian.Uint64(data[8:])
		}
		if size < 8 || size > uint64(len(data)) {
			return false
		}
		data = data[size:]
	}
	return false
}
