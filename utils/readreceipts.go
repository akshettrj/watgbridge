package utils

import (
	"context"
	"time"

	"watgbridge/database"
	"watgbridge/state"

	"go.mau.fi/whatsmeow"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.uber.org/zap"
)

// maxReadReceipts caps how many messages of one sender get a read receipt at
// once. Older ones are only marked as read locally, so a backlog that piled up
// is not sent out in one burst.
const maxReadReceipts = 200

// waChatAliases returns every ID a chat may be stored under. Topics of private
// chats are stored with the phone number, but messages with the chat ID they
// arrived with, which nowadays is usually a LID.
func waChatAliases(ctx context.Context, waClient *whatsmeow.Client, chat waTypes.JID) []waTypes.JID {
	chat = chat.ToNonAD()
	aliases := []waTypes.JID{chat}
	var other waTypes.JID
	var err error
	switch chat.Server {
	case waTypes.DefaultUserServer:
		other, err = waClient.Store.LIDs.GetLIDForPN(ctx, chat)
	case waTypes.HiddenUserServer:
		other, err = waClient.Store.LIDs.GetPNForLID(ctx, chat)
	}
	if err != nil {
		state.State.Logger.Warn("failed to resolve LID mapping of chat", zap.String("chat_id", chat.String()), zap.Error(err))
	} else if !other.IsEmpty() {
		aliases = append(aliases, other.ToNonAD())
	}
	return aliases
}

// waMarkChatRead sends read receipts for all unread messages of a chat.
func waMarkChatRead(waClient *whatsmeow.Client, chat waTypes.JID) error {
	ctx := context.Background()
	for _, alias := range waChatAliases(ctx, waClient, chat) {
		unread, err := database.MsgIdGetUnread(alias.String())
		if err != nil {
			return err
		}
		for sender, msgIds := range unread {
			senderJID, _ := WaParseJID(sender)
			if alias.Server != waTypes.GroupServer {
				senderJID = waTypes.EmptyJID
			}
			// The receipt goes to the ID the messages arrived with
			recent := msgIds[max(0, len(msgIds)-maxReadReceipts):]
			if err := waClient.MarkRead(ctx, recent, time.Now(), alias, senderJID); err != nil {
				state.State.Logger.Warn("failed to mark messages as read",
					zap.String("chat_id", alias.String()), zap.Strings("msg_ids", recent),
					zap.String("sender", sender), zap.Error(err))
				continue
			}
			if err := database.MsgIdMarkManyRead(alias.String(), msgIds); err != nil {
				state.State.Logger.Warn("failed to store read state", zap.String("chat_id", alias.String()), zap.Error(err))
			}
		}
	}
	return nil
}
