package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"html"
	"runtime/debug"
	"sync"
	"time"

	"watgbridge/state"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types/events"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// mediaRetryDelays are the waits before each new attempt at downloading media
// that could not be fetched from WhatsApp's servers.
var mediaRetryDelays = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}

// mediaRetryMaxAge bounds how long a download is remembered while waiting for
// the phone, which may only answer once WhatsApp is opened on it.
const mediaRetryMaxAge = 7 * 24 * time.Hour

type mediaRetry struct {
	messageID string
	runMu     sync.Mutex // serialises attempts, so a message is never bridged twice
	done      bool
	attempt   int
	asked     bool
	created   time.Time
	media     whatsmeow.DownloadableMessage
	again     func()
}

var (
	// Keyed by message ID and kind, as audio stickers consist of two files
	mediaRetries   = make(map[string]*mediaRetry)
	mediaRetriesMu sync.Mutex
)

func (r *mediaRetry) run() {
	defer func() {
		if err := recover(); err != nil {
			state.State.Logger.Error("panic while retrying media download",
				zap.Any("panic", err), zap.ByteString("stack", debug.Stack()))
		}
	}()
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if !r.done {
		r.again()
	}
}

func mediaIsGone(err error) bool {
	return errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410)
}

// download fetches media. If that fails, the reason is logged and again (which
// must re-run the calling handler) is scheduled; the caller should just return.
// Only when every attempt failed is a note sent to Telegram.
func (bc *bridgeContext) download(v *events.Message, media whatsmeow.DownloadableMessage, kind string, again func()) ([]byte, bool) {
	id := v.Info.ID
	data, err := bc.waClient.Download(context.Background(), media)

	mediaRetriesMu.Lock()
	defer mediaRetriesMu.Unlock()
	key := id + "|" + kind
	r := mediaRetries[key]

	if err == nil {
		if r != nil {
			r.done = true
			delete(mediaRetries, key)
			bc.logger.Info("media download succeeded after retrying",
				zap.String("event_id", id), zap.String("kind", kind),
				zap.Int("retries", r.attempt), zap.Bool("asked_phone", r.asked),
				zap.Duration("after", time.Since(r.created)))
		}
		return data, true
	}

	if r == nil {
		for oldKey, old := range mediaRetries {
			if time.Since(old.created) > mediaRetryMaxAge {
				delete(mediaRetries, oldKey)
			}
		}
		r = &mediaRetry{messageID: id, created: time.Now(), media: media, again: again}
		mediaRetries[key] = r
	}

	bc.logger.Warn("failed to download media",
		zap.String("event_id", id), zap.String("chat_jid", bc.chatStr),
		zap.String("kind", kind), zap.Int("retries", r.attempt), zap.Error(err))

	if bc.cfg.WhatsApp.AskPhoneForMissing && !r.asked && mediaIsGone(err) {
		if askErr := bc.waClient.SendMediaRetryReceipt(context.Background(), &v.Info, media.GetMediaKey()); askErr != nil {
			bc.logger.Warn("failed to ask phone to re-upload media", zap.String("event_id", id), zap.Error(askErr))
		} else {
			r.asked = true
		}
	}

	if r.attempt < len(mediaRetryDelays) {
		time.AfterFunc(mediaRetryDelays[r.attempt], r.run)
		r.attempt++
	} else if r.attempt == len(mediaRetryDelays) {
		r.attempt++ // the note is sent once, even if a late phone answer fails too
		bc.sendFallbackText(fmt.Sprintf("\n<i>Couldn't download the %s: %s</i>", kind, html.EscapeString(err.Error())))
		if !r.asked {
			delete(mediaRetries, key)
		}
	}
	return nil, false
}

// MediaRetryEventHandler handles the phone's answer to a re-upload request.
func MediaRetryEventHandler(v *events.MediaRetry) {
	logger := state.State.Logger

	var r *mediaRetry
	var notif *waMmsRetry.MediaRetryNotification
	var err error
	mediaRetriesMu.Lock()
	for _, candidate := range mediaRetries {
		if candidate.messageID != v.MessageID {
			continue
		}
		r = candidate
		// Only the key of the file this answer is about can decrypt it
		if notif, err = whatsmeow.DecryptMediaRetryNotification(v, r.media.GetMediaKey()); err == nil {
			break
		}
	}
	mediaRetriesMu.Unlock()
	if r == nil {
		return
	}
	if err != nil || notif.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS {
		logger.Warn("phone could not re-upload media",
			zap.String("event_id", v.MessageID), zap.String("result", notif.GetResult().String()), zap.Error(err))
		return
	}

	go func() {
		r.runMu.Lock()
		setDirectPath(r.media, notif.GetDirectPath())
		r.runMu.Unlock()
		r.run()
	}()
}

func setDirectPath(media whatsmeow.DownloadableMessage, path string) {
	switch m := media.(type) {
	case *waE2E.ImageMessage:
		m.DirectPath = proto.String(path)
	case *waE2E.VideoMessage:
		m.DirectPath = proto.String(path)
	case *waE2E.AudioMessage:
		m.DirectPath = proto.String(path)
	case *waE2E.DocumentMessage:
		m.DirectPath = proto.String(path)
	case *waE2E.StickerMessage:
		m.DirectPath = proto.String(path)
	}
}
