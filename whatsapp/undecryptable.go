package whatsapp

import (
	"sync"
	"time"

	"watgbridge/state"
	"watgbridge/utils"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/types/events"
	"go.uber.org/zap"
)

// missingMessageNoticeDelay is how long a message may stay undecryptable before
// a note about it is sent to Telegram.
var missingMessageNoticeDelay = 5 * time.Minute

const missingMessageMaxAge = 7 * 24 * time.Hour

var (
	missingMessages   = make(map[string]time.Time)
	missingMessagesMu sync.Mutex
)

// trackMissingMessage remembers a message that could not be decrypted, so the
// log shows whether it arrived later, and announces it if it does not.
func trackMissingMessage(v *events.UndecryptableMessage) {
	id := v.Info.ID

	missingMessagesMu.Lock()
	defer missingMessagesMu.Unlock()
	if _, known := missingMessages[id]; known {
		return // a resent copy failed as well
	}
	for oldID, since := range missingMessages {
		if time.Since(since) > missingMessageMaxAge {
			delete(missingMessages, oldID)
		}
	}
	missingMessages[id] = time.Now()

	time.AfterFunc(missingMessageNoticeDelay, func() {
		missingMessagesMu.Lock()
		_, missing := missingMessages[id]
		missingMessagesMu.Unlock()
		if missing {
			reportMissingMessage(v)
		}
	})
}

// resolveMissingMessage is called for every message that did arrive.
func resolveMissingMessage(v *events.Message) {
	missingMessagesMu.Lock()
	since, missing := missingMessages[v.Info.ID]
	delete(missingMessages, v.Info.ID)
	missingMessagesMu.Unlock()

	if missing {
		state.State.Logger.Info("message arrived after failing to decrypt",
			zap.String("event_id", v.Info.ID),
			zap.String("chat_jid", v.Info.Chat.String()),
			zap.Bool("from_phone", v.UnavailableRequestID != ""),
			zap.Duration("after", time.Since(since)))
	}
}

func reportMissingMessage(v *events.UndecryptableMessage) {
	var (
		cfg    = state.State.Config
		logger = state.State.Logger
		tgBot  = state.State.TelegramBot
	)
	logger.Warn("message is still undecryptable",
		zap.String("event_id", v.Info.ID),
		zap.String("chat_jid", v.Info.Chat.String()),
		zap.String("sender_jid", v.Info.Sender.String()))

	if !cfg.WhatsApp.NotifyMissingMessages ||
		v.DecryptFailMode == events.DecryptFailHide ||
		v.UnavailableType == events.UnavailableTypeSenderDrop ||
		(v.Info.IsFromMe && !cfg.WhatsApp.SendMyMessagesFromOtherDevices) ||
		(v.Info.Chat.String() == "status@broadcast" && cfg.WhatsApp.SkipStatus) {
		return
	}

	threadId, err := resolveThreadId(v.Info, cfg, tgBot)
	if err != nil {
		logger.Error("failed to find thread for missing message notice", zap.Error(err))
		return
	}
	// No message ID pair is stored on purpose: it would make the real message
	// look like a duplicate if it still arrives.
	_, err = tgBot.SendMessage(cfg.Telegram.TargetChatID,
		buildBridgedHeader(v.Info, cfg, false)+
			"\n<i>This message could not be decrypted yet. It will appear here if it is sent again.</i>",
		&gotgbot.SendMessageOpts{
			MessageThreadId: threadId,
			ReplyParameters: utils.TgMakeReplyParameters(0, 0),
		})
	if err != nil {
		logger.Error("failed to send missing message notice", zap.Error(err))
	}
}
