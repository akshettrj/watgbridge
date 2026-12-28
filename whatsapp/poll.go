package whatsapp

import (
	"context"
	"encoding/hex"
	"html"
	"strings"

	"watgbridge/database"
	"watgbridge/utils"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"go.uber.org/zap"
)

// rememberPoll stores the options of a poll, which are needed to show votes.
func (bc *bridgeContext) rememberPoll(pollMsg *waE2E.PollCreationMessage) {
	var names []string
	for _, option := range pollMsg.GetOptions() {
		names = append(names, option.GetOptionName())
	}
	if err := database.PollAddOptions(bc.msgId, names, pollMsg.GetHideParticipantName()); err != nil {
		bc.logger.Error("failed to store poll options", zap.String("event_id", bc.msgId), zap.Error(err))
	}
}

// handlePollVote shows a vote as a reply to the poll. WhatsApp always sends the
// complete current choice, and an empty one if the vote was withdrawn.
func (bc *bridgeContext) handlePollVote(v *events.Message) {
	if !bc.cfg.Telegram.PollVotes {
		return
	}
	pollId := v.Message.GetPollUpdateMessage().GetPollCreationMessageKey().GetID()

	names, anonymous, err := database.PollGetOptions(pollId)
	if err != nil {
		bc.logger.Error("failed to get poll options", zap.String("poll_id", pollId), zap.Error(err))
		return
	}
	if len(names) == 0 {
		bc.logger.Debug("ignoring vote in unknown poll", zap.String("event_id", bc.msgId), zap.String("poll_id", pollId))
		return
	}

	vote, err := bc.waClient.DecryptPollVote(context.Background(), v)
	if err != nil {
		bc.logger.Warn("failed to decrypt poll vote",
			zap.String("event_id", bc.msgId), zap.String("poll_id", pollId), zap.Error(err))
		return
	}
	bc.sendPollUpdate(pollId, pollVoteText(vote, names), anonymous)
}

func pollVoteText(vote *waE2E.PollVoteMessage, names map[string]string) string {
	if len(vote.GetSelectedOptions()) == 0 {
		return "Withdrew their vote"
	}
	var chosen []string
	for _, hash := range vote.GetSelectedOptions() {
		if name, ok := names[hex.EncodeToString(hash)]; ok {
			chosen = append(chosen, html.EscapeString(name))
		} else {
			chosen = append(chosen, "<i>unknown option</i>")
		}
	}
	return "Voted for: " + strings.Join(chosen, ", ")
}

// isPollAddOption reports whether msg adds an option to an existing poll.
func isPollAddOption(msg *waE2E.Message) bool {
	return msg.GetSecretEncryptedMessage().GetSecretEncType() == waE2E.SecretEncryptedMessage_POLL_ADD_OPTION
}

func (bc *bridgeContext) handlePollAddOption(v *events.Message) {
	pollId := v.Message.GetSecretEncryptedMessage().GetTargetMessageKey().GetID()

	decrypted, err := bc.waClient.DecryptSecretEncryptedMessage(context.Background(), v)
	if err != nil {
		bc.logger.Warn("failed to decrypt added poll option",
			zap.String("event_id", bc.msgId), zap.String("poll_id", pollId), zap.Error(err))
		return
	}
	name := decrypted.GetPollAddOptionMessage().GetAddOption().GetOptionName()
	if name == "" {
		return
	}

	known, anonymous, err := database.PollGetOptions(pollId)
	if err != nil || len(known) == 0 {
		return
	}
	if err := database.PollAddOptions(pollId, []string{name}, anonymous); err != nil {
		bc.logger.Error("failed to store added poll option", zap.String("poll_id", pollId), zap.Error(err))
	}
	if bc.cfg.Telegram.PollVotes {
		bc.sendPollUpdate(pollId, "Added the option: "+html.EscapeString(name), anonymous)
	}
}

func (bc *bridgeContext) sendPollUpdate(pollId, text string, anonymous bool) {
	tgChatId, tgThreadId, tgMsgId, err := database.MsgIdGetTgFromWa(pollId, bc.chatStr)
	if err != nil || tgChatId != bc.cfg.Telegram.TargetChatID || tgMsgId == 0 {
		return
	}
	header := bc.bridgedText
	if anonymous {
		// WhatsApp does not show who voted either
		header = "<b>Someone</b>\n"
	}

	sentMsg, err := bc.tgBot.SendMessage(tgChatId, header+text, &gotgbot.SendMessageOpts{
		ReplyParameters: utils.TgMakeReplyParameters(tgMsgId, 0),
		MessageThreadId: tgThreadId,
	})
	if err != nil {
		bc.logger.Error("failed to send poll update to telegram", zap.String("event_id", bc.msgId), zap.Error(err))
		return
	}
	bc.savePair(sentMsg)
	// Votes are not messages, so they must not get a read receipt
	if err := database.MsgIdMarkManyRead(bc.chatStr, []string{bc.msgId}); err != nil {
		bc.logger.Warn("failed to store read state of poll update", zap.String("event_id", bc.msgId), zap.Error(err))
	}
}
