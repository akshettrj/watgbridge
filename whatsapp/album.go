package whatsapp

import (
	"bytes"
	"net/http"
	"strings"
	"sync"
	"time"

	"watgbridge/utils"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/types/events"
	"go.uber.org/zap"
)

// telegramMaxAlbumSize is the most items sendMediaGroup accepts.
const telegramMaxAlbumSize = 10

const (
	albumPhoto    = "photo"
	albumVideo    = "video"
	albumDocument = "document"
)

// MediaItem is one photo or video waiting to be sent as part of an album. Bc is
// the context of the message it came from, so its own ID gets stored.
type MediaItem struct {
	Type    string
	Data    []byte
	Caption string
	Spoiler bool
	Bc      *bridgeContext
}

type AlbumBuffer struct {
	Items    []MediaItem
	Expected int
	Timer    *time.Timer
}

var (
	albumBuffers = make(map[string]*AlbumBuffer)
	bufMu        sync.Mutex // guards albumBuffers and the buffers in it
)

func (bc *bridgeContext) albumKey() string { return bc.chatStr + "|" + bc.senderStr }

func (bc *bridgeContext) albumTimeout() time.Duration {
	return time.Duration(bc.cfg.WhatsApp.AlbumTimeoutSeconds) * time.Second
}

// newAlbumBuffer must be called with bufMu held.
func (bc *bridgeContext) newAlbumBuffer(expected int) *AlbumBuffer {
	key := bc.albumKey()
	buf := &AlbumBuffer{Expected: expected}
	buf.Timer = time.AfterFunc(bc.albumTimeout(), func() { flushAlbum(key, buf) })
	albumBuffers[key] = buf
	return buf
}

func (bc *bridgeContext) handleAlbumMessage(v *events.Message) {
	if !bc.cfg.WhatsApp.AlbumGrouping {
		return
	}
	album := v.Message.GetAlbumMessage()

	bufMu.Lock()
	defer bufMu.Unlock()
	if old, ok := albumBuffers[bc.albumKey()]; ok {
		old.Timer.Stop()
		go sendAlbumToTelegram(old.Items)
	}
	bc.newAlbumBuffer(int(album.GetExpectedImageCount() + album.GetExpectedVideoCount()))
}

func (bc *bridgeContext) addMediaToAlbum(typ string, data []byte, caption string, spoiler bool) bool {
	if !bc.cfg.WhatsApp.AlbumGrouping {
		return false
	}

	bufMu.Lock()
	defer bufMu.Unlock()
	key := bc.albumKey()
	buf, ok := albumBuffers[key]
	if !ok {
		// The AlbumMessage did not arrive, or this is a single photo
		buf = bc.newAlbumBuffer(0)
	}
	buf.Items = append(buf.Items, MediaItem{typ, data, caption, spoiler, bc})

	if buf.Expected > 0 && len(buf.Items) >= buf.Expected {
		buf.Timer.Stop()
		delete(albumBuffers, key)
		go sendAlbumToTelegram(buf.Items)
	} else {
		// Every item restarts the wait, so slow downloads do not split albums
		buf.Timer.Reset(bc.albumTimeout())
	}
	return true
}

func flushAlbum(key string, buf *AlbumBuffer) {
	bufMu.Lock()
	if albumBuffers[key] != buf {
		bufMu.Unlock()
		return
	}
	delete(albumBuffers, key)
	items := buf.Items
	bufMu.Unlock()

	sendAlbumToTelegram(items)
}

// splitAlbum divides items into groups Telegram accepts: at most ten each, and
// documents never mixed with photos and videos.
func splitAlbum(items []MediaItem) [][]MediaItem {
	var visual, documents []MediaItem
	for _, item := range items {
		if item.Type == albumDocument {
			documents = append(documents, item)
		} else {
			visual = append(visual, item)
		}
	}
	var groups [][]MediaItem
	for _, rest := range [][]MediaItem{visual, documents} {
		for len(rest) > 0 {
			n := min(len(rest), telegramMaxAlbumSize)
			groups = append(groups, rest[:n])
			rest = rest[n:]
		}
	}
	return groups
}

func sendAlbumToTelegram(items []MediaItem) {
	for _, group := range splitAlbum(items) {
		if len(group) == 1 {
			group[0].send()
			continue
		}
		sendMediaGroup(group)
	}
}

func (item MediaItem) file() *gotgbot.FileReader {
	file := &gotgbot.FileReader{Data: bytes.NewReader(item.Data)}
	if item.Type == albumDocument {
		file.Name = "image." + strings.Split(http.DetectContentType(item.Data), "/")[1]
	}
	return file
}

func (item MediaItem) fullCaption() string {
	caption := item.Bc.bridgedText
	addCaption(&caption, item.Caption)
	return caption
}

func (item MediaItem) send() {
	var (
		bc      = item.Bc
		chatId  = bc.cfg.Telegram.TargetChatID
		caption = item.fullCaption()
		reply   = utils.TgMakeReplyParameters(bc.replyToMsgId, 0)
		sentMsg *gotgbot.Message
		err     error
	)
	switch item.Type {
	case albumDocument:
		sentMsg, err = bc.tgBot.SendDocument(chatId, item.file(),
			&gotgbot.SendDocumentOpts{Caption: caption, ReplyParameters: reply, MessageThreadId: bc.threadId})
	case albumVideo:
		sentMsg, err = bc.tgBot.SendVideo(chatId, item.file(),
			&gotgbot.SendVideoOpts{Caption: caption, HasSpoiler: item.Spoiler, ReplyParameters: reply, MessageThreadId: bc.threadId})
	default:
		sentMsg, err = bc.tgBot.SendPhoto(chatId, item.file(),
			&gotgbot.SendPhotoOpts{Caption: caption, HasSpoiler: item.Spoiler, ReplyParameters: reply, MessageThreadId: bc.threadId})
	}
	if err != nil {
		bc.logger.Error("failed to send media to telegram",
			zap.String("event_id", bc.msgId), zap.String("type", item.Type), zap.Error(err))
		bc.sendFallbackText("\n<i>Couldn't send the " + item.Type + " to Telegram</i>")
		return
	}
	bc.savePair(sentMsg)
}

func sendMediaGroup(group []MediaItem) {
	bc := group[0].Bc
	medias := make([]gotgbot.InputMedia, len(group))
	for i, item := range group {
		var caption string
		if i == 0 {
			caption = item.fullCaption()
		} else {
			addCaption(&caption, item.Caption)
		}
		switch item.Type {
		case albumDocument:
			medias[i] = &gotgbot.InputMediaDocument{Media: item.file(), Caption: caption, ParseMode: gotgbot.ParseModeHTML}
		case albumVideo:
			medias[i] = &gotgbot.InputMediaVideo{Media: item.file(), HasSpoiler: item.Spoiler, Caption: caption, ParseMode: gotgbot.ParseModeHTML}
		default:
			medias[i] = &gotgbot.InputMediaPhoto{Media: item.file(), HasSpoiler: item.Spoiler, Caption: caption, ParseMode: gotgbot.ParseModeHTML}
		}
	}

	msgs, err := bc.tgBot.SendMediaGroup(bc.cfg.Telegram.TargetChatID, medias,
		&gotgbot.SendMediaGroupOpts{ReplyParameters: utils.TgMakeReplyParameters(bc.replyToMsgId, 0), MessageThreadId: bc.threadId})
	if err != nil {
		bc.logger.Error("failed to send album to telegram, sending items one by one",
			zap.String("event_id", bc.msgId), zap.Int("items", len(group)), zap.Error(err))
		for _, item := range group {
			item.send()
		}
		return
	}
	for i := range msgs {
		if i < len(group) {
			group[i].Bc.savePair(&msgs[i])
		}
	}
}
