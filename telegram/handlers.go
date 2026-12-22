package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"
	"time"

	"watgbridge/database"
	"watgbridge/state"
	"watgbridge/utils"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
	"github.com/PaulSonOfLars/gotgbot/v2/ext/handlers"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type waTgBridgeCommand struct {
	command     handlers.Command
	description string
}

var commands = []waTgBridgeCommand{}

func AddTelegramHandlers() {
	var (
		cfg        = state.State.Config
		dispatcher = state.State.TelegramDispatcher
	)

	// gotgbot drops messages from bots unless AllowBot is set. Bot messages
	// (Telegram bot-to-bot mode) still have to pass TgUpdateIsAuthorized, and
	// command handlers keep ignoring bots, so bots can never run commands.
	dispatcher.AddHandlerToGroup(handlers.NewMessage(
		func(msg *gotgbot.Message) bool {
			return msg.Chat.Id == cfg.Telegram.TargetChatID
		}, BridgeTelegramToWhatsAppHandler,
	).SetAllowBot(true), DispatcherForwardHandlerGroup)

	// Handle edited messages from Telegram and mirror edits to WhatsApp
	// Some versions of gotgbot may not expose a NewEditedMessage helper,
	// so use NewMessage with an EditDate check to catch edited messages.
	dispatcher.AddHandlerToGroup(handlers.NewMessage(
		func(msg *gotgbot.Message) bool {
			return msg.Chat.Id == cfg.Telegram.TargetChatID && msg.EditDate != 0
		}, BridgeTelegramEditedToWhatsAppHandler,
	).SetAllowEdited(true).SetAllowBot(true), DispatcherForwardHandlerGroup)

	commands = append(commands,
		waTgBridgeCommand{
			handlers.NewCommand("start", StartCommandHandler),
			"",
		},
		waTgBridgeCommand{
			handlers.NewCommand("getwagroups", GetWhatsAppGroupsHandler),
			"Get all the WhatsApp groups along with their JIDs",
		},
		waTgBridgeCommand{
			handlers.NewCommand("findcontact", FindContactHandler),
			"Fuzzy find contact JIDs from names in WhatsApp",
		},
		waTgBridgeCommand{
			handlers.NewCommand("findgroupmembers", FindGroupMembersHandler),
			"List WhatsApp group members with their phone numbers",
		},
		waTgBridgeCommand{
			handlers.NewCommand("revoke", RevokeCommandHandler),
			"Revoke a message from WhatsApp",
		},
		waTgBridgeCommand{
			handlers.NewCommand("synccontacts", SyncContactsHandler),
			"Try to sync the contacts list from WhatsApp",
		},
		waTgBridgeCommand{
			handlers.NewCommand("clearpairhistory", ClearMessageIdPairsHistoryHandler),
			"Delete all the past stored message id pairs",
		},
		waTgBridgeCommand{
			handlers.NewCommand("restartwa", RestartWhatsAppConnectionHandler),
			"Restart the WhatsApp client",
		},
		waTgBridgeCommand{
			handlers.NewCommand("restartbot", RestartBotHandler),
			"Restart the whole bridge process (keeps the WhatsApp session)",
		},
		waTgBridgeCommand{
			handlers.NewCommand("newqr", NewQRHandler),
			"Log out of WhatsApp and send a new QR code to pair again",
		},
		waTgBridgeCommand{
			handlers.NewCommand("joininvitelink", JoinInviteLinkHandler),
			"Join a WhatsApp chat using invite link",
		},
		waTgBridgeCommand{
			handlers.NewCommand("settargetgroupchat", SetTargetGroupChatHandler),
			"Set the target WhatsApp group chat for current thread",
		},
		waTgBridgeCommand{
			handlers.NewCommand("settargetprivatechat", SetTargetPrivateChatHandler),
			"Set the target WhatsApp private chat for current thread",
		},
		waTgBridgeCommand{
			handlers.NewCommand("unlinkthread", UnlinkThreadHandler),
			"Unlink the current thread from its WhatsApp chat",
		},
		waTgBridgeCommand{
			handlers.NewCommand("getprofilepicture", GetProfilePictureHandler),
			"Get the profile picture of user or group using its ID",
		},
		waTgBridgeCommand{
			handlers.NewCommand("updateandrestart", UpdateAndRestartHandler),
			"Try to fetch updates from GitHub and build and restart the bot",
		},
		waTgBridgeCommand{
			handlers.NewCommand("synctopicnames", SyncTopicNamesHandler),
			"Update the names of the topics created",
		},
		waTgBridgeCommand{
			handlers.NewCommand("send", SendToWhatsAppHandler),
			"Send a message to WhatsApp",
		},
		waTgBridgeCommand{
			handlers.NewCommand("info", MessageInfoCommandHandler),
			"Show delivery/read info for a replied bridged message",
		},
		waTgBridgeCommand{
			handlers.NewCommand("help", HelpCommandHandler),
			"Get all the available commands",
		},
		waTgBridgeCommand{
			handlers.NewCommand("backup", BackupCommandHandler),
			"Generate and send a database backup now",
		},
		waTgBridgeCommand{
			handlers.NewCommand("block", BlockCommandHandler),
			"Block a user in WhatsApp",
		},
		waTgBridgeCommand{
			handlers.NewCommand("unblock", UnblockCommandHandler),
			"Unblock a user in WhatsApp",
		},
		waTgBridgeCommand{
			handlers.NewCommand("setstatusmessage", SetStatusMessageHandler),
			"Set/update your WhatsApp status message",
		},
		waTgBridgeCommand{
			handlers.NewCommand("setstatus", SetStatusMessageHandler),
			"Set/update your WhatsApp status message",
		},
	)

	for _, command := range commands {
		dispatcher.AddHandler(command.command)
		if command.description != "" {
			state.State.TelegramCommands = append(state.State.TelegramCommands,
				gotgbot.BotCommand{
					Command:     command.command.Command,
					Description: command.description,
				},
			)
		}
	}

	dispatcher.AddHandlerToGroup(handlers.NewCallback(
		func(cq *gotgbot.CallbackQuery) bool {
			return strings.HasPrefix(cq.Data, "revoke")
		}, RevokeCallbackHandler), DispatcherCallbackHandlerGroup)
}

func BridgeTelegramToWhatsAppHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	for _, command := range commands {
		if command.command.CheckUpdate(b, c) {
			return nil
		}
	}

	var (
		waClient     = state.State.WhatsAppClient
		msgToForward = c.EffectiveMessage
		msgToReplyTo = c.EffectiveMessage.ReplyToMessage
	)

	if msgToForward.PinnedMessage != nil {
		if !state.State.Config.WhatsApp.SkipPinnedMessages {
			tgPinnedMsgId := msgToForward.PinnedMessage.GetMessageId()
			waMsgId, participantID, targetWaChatID, err := database.MsgIdGetWaFromTg(c.EffectiveChat.Id, tgPinnedMsgId, msgToForward.MessageThreadId)
			if err == nil && waMsgId != "" {
				if targetWaChatID == "" {
					targetWaChatID, _ = database.ChatThreadGetWaFromTg(c.EffectiveChat.Id, msgToForward.MessageThreadId)
				}
				if targetWaChatID != "" {
					waChatJID, ok := utils.WaParseJID(targetWaChatID)
					if ok {
						isFromMe := participantID == waClient.Store.ID.ToNonAD().String()
						_, sendErr := waClient.SendMessage(context.Background(), waChatJID, &waE2E.Message{
							PinInChatMessage: &waE2E.PinInChatMessage{
								Key: &waCommon.MessageKey{
									RemoteJID:   proto.String(targetWaChatID),
									FromMe:      proto.Bool(isFromMe),
									ID:          proto.String(waMsgId),
									Participant: proto.String(participantID),
								},
								Type: waE2E.PinInChatMessage_PIN_FOR_ALL.Enum(),
							},
						})
						if sendErr != nil {
							state.State.Logger.Error("failed to sync pinned message from Telegram to WhatsApp", zap.Error(sendErr))
						} else {
							state.State.Logger.Info("successfully synced pinned message to WhatsApp",
								zap.String("wa_msg_id", waMsgId),
								zap.Int64("tg_msg_id", tgPinnedMsgId),
							)
						}
					}
				}
			}
		}
		return nil
	}

	var stanzaID, participantID, waChatID string
	var quotedWaChatID string
	var err error

	if msgToReplyTo != nil && msgToReplyTo.ForumTopicCreated == nil {
		// The replied-to message may still be bridging, e.g. when a bot answers a command.
		waitCtx, cancelWait := pairWaitContext(msgToReplyTo.Date)
		stanzaID, participantID, waChatID, err = database.MsgIdWaitWaFromTg(waitCtx, c.EffectiveChat.Id, msgToReplyTo.MessageId, msgToForward.MessageThreadId)
		cancelWait()
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to retreive a pair from database", err)
		} else if stanzaID == "" {
			return utils.TgReplyWithErrorByContext(b, c, "Cannot send to WhatsApp", fmt.Errorf("corresponding stanza Id to replied to message not found"))
		}

		if waChatID == waClient.Store.ID.String() {
			waChatID = participantID
		}
		quotedWaChatID = waChatID
	} else {
		waChatID, err = database.ChatThreadGetWaFromTg(c.EffectiveChat.Id, c.EffectiveMessage.MessageThreadId)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to find the chat pairing between this topic and a WhatsApp chat", err)
		} else if waChatID == "" {
			if c.EffectiveMessage.MessageThreadId != 0 {
				_, err = utils.TgReplyTextByContext(b, c, "No mapping found between current topic and a WhatsApp chat", nil, false)
				return err
			}
			return nil
		}
	}

	if msgToForward.ExternalReply != nil && msgToForward.ExternalReply.Chat != nil && msgToForward.ExternalReply.MessageId != 0 {
		stanzaID, participantID, quotedWaChatID, err = database.MsgIdGetWaFromTgMessage(
			msgToForward.ExternalReply.Chat.Id,
			msgToForward.ExternalReply.MessageId,
		)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to retreive a pair from database", err)
		} else if stanzaID == "" {
			return utils.TgReplyWithErrorByContext(b, c, "Cannot send to WhatsApp", fmt.Errorf("corresponding stanza Id to replied to message not found"))
		}
	} else if quotedWaChatID == "" {
		quotedWaChatID = waChatID
	}

	if stanzaID != "" && !utils.WaReplyContextAllowed(waChatID, quotedWaChatID, participantID) {
		return utils.TgReplyWithErrorByContext(b, c, "Cannot send to WhatsApp",
			fmt.Errorf("cross-chat reply is only allowed for WhatsApp status replies or private replies to a group message sender"))
	}

	// Status Update
	if strings.HasSuffix(waChatID, "@broadcast") {
		waChatID = participantID

		waChatJID, _ := utils.WaParseJID(participantID)
		contactName := utils.WaGetContactName(waChatJID)

		contactThreadID, err := utils.TgGetOrMakeThreadFromWa(waChatJID, c.EffectiveChat.Id, contactName)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to get or create a thread for the contact", err)
		}

		forwardedMsg, err := b.ForwardMessage(c.EffectiveChat.Id, c.EffectiveChat.Id, c.EffectiveMessage.MessageId, &gotgbot.ForwardMessageOpts{
			MessageThreadId: contactThreadID,
		})
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to forward the message to the contact's thread", err)
		}

		msgCopy := *msgToForward
		msgCopy.MessageId = forwardedMsg.MessageId
		msgCopy.MessageThreadId = forwardedMsg.MessageThreadId

		finalWaChatJID, _ := utils.WaParseJID(waChatID)
		return utils.TgSendToWhatsApp(b, c, &msgCopy, msgToReplyTo, finalWaChatJID, participantID, stanzaID, quotedWaChatID, true)

	} else if participantID != "" {
		participant, _ := utils.WaParseJID(participantID)
		participantID = participant.ToNonAD().String()
	}

	waChatJID, _ := utils.WaParseJID(waChatID)

	return utils.TgSendToWhatsApp(b, c, msgToForward, msgToReplyTo, waChatJID, participantID, stanzaID, quotedWaChatID, stanzaID != "")
}

// BridgeTelegramEditedToWhatsAppHandler handles edited Telegram messages and mirrors the edit to WhatsApp
func BridgeTelegramEditedToWhatsAppHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	var (
		waClient  = state.State.WhatsAppClient
		msgEdited = c.EffectiveMessage
	)

	// Find corresponding WhatsApp message id and chat. The original may still be
	// bridging, e.g. when a bot posts a placeholder and edits it right away.
	waitCtx, cancelWait := pairWaitContext(msgEdited.Date)
	stanzaID, participantID, waChatID, err := database.MsgIdWaitWaFromTg(waitCtx, c.EffectiveChat.Id, msgEdited.MessageId, msgEdited.MessageThreadId)
	cancelWait()
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to retrieve mapping from database", err)
	} else if stanzaID == "" {
		// No mapping found - nothing to edit on WhatsApp
		return nil
	}

	// Determine edited text (caption preferred)
	var editedText string
	if msgEdited.Caption != "" {
		editedText = msgEdited.Caption
	} else {
		editedText = msgEdited.Text
	}

	if editedText == "" {
		// Nothing meaningful to edit
		return nil
	}

	// Build edited message payload
	editedMsg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(editedText),
		},
	}

	protocolMsg := &waE2E.Message{
		ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
			Key: &waCommon.MessageKey{
				ID:        proto.String(stanzaID),
				RemoteJID: proto.String(waChatID),
				FromMe:    proto.Bool(participantID == waClient.Store.ID.String()),
			},
			EditedMessage: editedMsg,
		},
	}

	waChatJid, _ := utils.WaParseJID(waChatID)

	_, err = waClient.SendMessage(context.Background(), waChatJid, protocolMsg)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to send edit to WhatsApp", err)
	}

	return nil
}

func StartCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	var (
		startTime     = state.State.StartTime
		localLocation = state.State.LocalLocation
		timeFormat    = state.State.Config.TimeFormat
		upTime        = time.Now().UTC().Sub(startTime).Round(time.Second)
	)

	startMessage := "Hi! The bot is up and running\n\n"
	startMessage += fmt.Sprintf("• <b>Up Since</b>: %s [ %s ]\n",
		startTime.In(localLocation).Format(timeFormat),
		upTime.String(),
	)
	startMessage += fmt.Sprintf("• <b>Version</b>: <code>%s</code>\n", state.WATGBRIDGE_VERSION)
	if len(state.State.Modules) > 0 {
		startMessage += "• <b>Loaded Modules</b>:\n"
		for _, module := range state.State.Modules {
			startMessage += fmt.Sprintf("  - <i>%s</i>\n", html.EscapeString(module))
		}
	} else {
		startMessage += "• No Modules Loaded\n"
	}

	_, err := utils.TgReplyTextByContext(b, c, startMessage, nil, false)
	return err
}

func GetWhatsAppGroupsHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	waClient := state.State.WhatsAppClient

	waGroups, err := waClient.GetJoinedGroups(context.Background())
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to retrieve the groups", err)
	}

	outputString := ""
	for groupNum, group := range waGroups {
		outputString += fmt.Sprintf("%v. %s [ <code>%s</code> ]\n",
			groupNum+1, html.EscapeString(group.Name),
			html.EscapeString(group.JID.String()))

		if len(outputString) >= 1800 {
			utils.TgReplyTextByContext(b, c, outputString, nil, false)
			time.Sleep(500 * time.Millisecond)
			outputString = ""
		}
	}

	if len(outputString) > 0 {
		_, err = utils.TgReplyTextByContext(b, c, outputString, nil, false)
		return err
	}
	return nil
}

func FindContactHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage : <code>" + html.EscapeString("/findcontact <search_string>") + "</code>\n"
	usageString += "Example : <code>/findcontact propheci</code>"

	args := c.Args()
	if len(args) <= 1 {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}
	query := args[1]

	results, resultsCount, err := utils.WaFuzzyFindContacts(query)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Encountered error while finding contacts", err)
	} else if resultsCount == 0 {
		_, err = utils.TgReplyTextByContext(b, c, "No matching results found :(", nil, false)
		return err
	}

	outputString := fmt.Sprintf("Here are the %v matching contacts:\n\n", resultsCount)
	for jid, name := range results {
		outputString += fmt.Sprintf("- <i>%s</i> [ <code>%s</code> ]\n",
			html.EscapeString(name), html.EscapeString(jid))

		if len(outputString) >= 1800 {
			utils.TgReplyTextByContext(b, c, outputString, nil, false)
			time.Sleep(500 * time.Millisecond)
			outputString = ""
		}
	}

	if len(outputString) > 0 {
		_, err = utils.TgReplyTextByContext(b, c, outputString, nil, false)
		return err
	}
	return nil
}

func FindGroupMembersHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	var groupJID waTypes.JID
	args := c.Args()
	if len(args) > 1 {
		parsedGroupJID, ok := utils.WaParseJID(args[1])
		if !ok {
			_, err := utils.TgReplyTextByContext(b, c, "Usage : <code>"+html.EscapeString("/findgroupmembers <group_id>")+"</code>", nil, false)
			return err
		}
		groupJID = parsedGroupJID
	} else {
		waChatID, err := database.ChatThreadGetWaFromTg(c.EffectiveChat.Id, c.EffectiveMessage.MessageThreadId)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to resolve the current group mapping", err)
		}
		if waChatID == "" {
			_, err := utils.TgReplyTextByContext(b, c, "Usage : <code>"+html.EscapeString("/findgroupmembers <group_id>")+"</code>", nil, false)
			return err
		}

		groupJID, _ = utils.WaParseJID(waChatID)
	}

	groupInfo, err := state.State.WhatsAppClient.GetGroupInfo(context.Background(), groupJID)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to get group info", err)
	}

	outputString := fmt.Sprintf("Group members for <i>%s</i>:\n\n", html.EscapeString(groupInfo.Name))
	for _, participant := range groupInfo.Participants {
		participantJID := participant.JID.ToNonAD()
		memberName := utils.WaGetContactName(participantJID)
		if memberName == "" {
			memberName = participantJID.User
		}

		outputString += fmt.Sprintf("- <i>%s</i> [ <code>%s</code> ]\n",
			html.EscapeString(memberName),
			html.EscapeString(participantJID.String()),
		)

		if len(outputString) >= 1800 {
			_, err = utils.TgReplyTextByContext(b, c, outputString, nil, false)
			if err != nil {
				return err
			}
			time.Sleep(500 * time.Millisecond)
			outputString = ""
		}
	}

	if len(outputString) > 0 {
		_, err = utils.TgReplyTextByContext(b, c, outputString, nil, false)
		return err
	}
	return nil
}

func MessageInfoCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	repliedMsg := c.EffectiveMessage.ReplyToMessage
	if repliedMsg == nil {
		_, err := utils.TgReplyTextByContext(b, c, "Reply to a bridged message and run /info", nil, false)
		return err
	}

	stanzaID, _, waChatID, err := database.MsgIdGetWaFromTg(c.EffectiveChat.Id, repliedMsg.MessageId, repliedMsg.MessageThreadId)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to fetch message mapping", err)
	}
	if stanzaID == "" || waChatID == "" {
		_, err := utils.TgReplyTextByContext(b, c, "No WhatsApp mapping found for the replied message", nil, false)
		return err
	}

	receipts, err := database.MsgReceiptGetByMsg(stanzaID, waChatID)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to fetch message receipts", err)
	}

	if len(receipts) == 0 {
		_, err = utils.TgReplyTextByContext(b, c, "No delivery/read updates yet for this message", nil, false)
		return err
	}

	waSelfJID := ""
	if state.State.WhatsAppClient != nil && state.State.WhatsAppClient.Store != nil {
		waSelfJID = state.State.WhatsAppClient.Store.ID.String()
	}

	delivered := []string{}
	read := []string{}
	other := []string{}

	for _, receipt := range receipts {
		displayName := receipt.ParticipantId
		if receipt.ParticipantId == waSelfJID {
			displayName = "Você"
		}
		participantJID, ok := utils.WaParseJID(receipt.ParticipantId)
		if ok {
			contactName := utils.WaGetContactName(participantJID)
			if contactName != "" {
				displayName = fmt.Sprintf("%s", contactName)
				if receipt.ParticipantId != waSelfJID {
					displayName = fmt.Sprintf("%s", contactName)
				}
			}
		}

		timeText := html.EscapeString(receipt.ReceiptTime.In(state.State.LocalLocation).Format(state.State.Config.TimeFormat))
		jidText := ""
		if receipt.ParticipantId != waSelfJID {
			jidText = fmt.Sprintf(" <code>%s</code>", html.EscapeString(receipt.ParticipantId))
		}
		entry := fmt.Sprintf("• <b>%s</b>%s — %s", html.EscapeString(displayName), jidText, timeText)

		switch waTypes.ReceiptType(receipt.ReceiptType) {
		case waTypes.ReceiptTypeRead, waTypes.ReceiptTypeReadSelf:
			read = append(read, entry)
		case waTypes.ReceiptTypeDelivered:
			delivered = append(delivered, entry)
		default:
			other = append(other, fmt.Sprintf("%s [type=%s]", entry, html.EscapeString(receipt.ReceiptType)))
		}
	}

	infoText := "<b>Message info</b>\n"
	infoText += fmt.Sprintf("<i>%d updates registrados</i>\n", len(receipts))
	if len(read) > 0 {
		infoText += fmt.Sprintf("\n<b>Seen</b> (%d)\n%s\n", len(read), strings.Join(read, "\n"))
	}
	if len(delivered) > 0 {
		infoText += fmt.Sprintf("\n<b>Delivered</b> (%d)\n%s\n", len(delivered), strings.Join(delivered, "\n"))
	}
	if len(other) > 0 {
		infoText += fmt.Sprintf("\n<b>Other updates</b> (%d)\n%s\n", len(other), strings.Join(other, "\n"))
	}

	_, err = utils.TgReplyTextByContext(b, c, infoText, nil, false)
	return err
}

func UpdateAndRestartHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	cfg := state.State.Config

	if cfg.UseGithHubBinaries {
		if cfg.Architecture == "" {
			return utils.TgReplyWithErrorByContext(b, c,
				"Please set an architecture field in config file\nCan be 'amd64' or 'aarch64'",
				nil)
		}

		RELEASE_URL_FORMAT := "https://github.com/akshettrj/watgbridge/releases/latest/download/watgbridge_linux_%s"

		url := fmt.Sprintf(RELEASE_URL_FORMAT, cfg.Architecture)
		err := utils.DownloadFileToLocalByURL("watgbridge_temp", url)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to download the release", err)
		}

		err = os.Rename("watgbridge_temp", "watgbridge")
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to rename the downloaded file", err)
		}

		err = os.Chmod("watgbridge", 0755)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to make the file executable", err)
		}

		utils.TgReplyTextByContext(b, c, "Successfully downloaded and prepared the release, now restarting...", nil, false)

	} else {
		gitPullCmd := exec.Command(cfg.GitExecutable, "pull", "--rebase")
		err := gitPullCmd.Run()
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to execute 'git pull --rebase' command", err)
		}

		utils.TgReplyTextByContext(b, c, "Successfully pulled from GitHub", nil, false)

		goBuildCmd := exec.Command(cfg.GoExecutable, "build")
		err = goBuildCmd.Run()
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to execute 'go build' command", err)
		}

		utils.TgReplyTextByContext(b, c, "Successfully built the binary, now restarting...", nil, false)

	}

	// The new binary was written to ./watgbridge, so run that one instead of
	// the executable of the current process.
	err := execBridge(c, path.Join(".", "watgbridge"))
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to run exec syscall to restart the bot", err)
	}

	return nil
}

func SyncContactsHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	utils.TgReplyTextByContext(b, c, "Starting syncing contacts... may take some time", nil, false)

	// An incremental sync only applies mutations newer than the cached version,
	// so renamed contacts that were already stored never get refreshed. A full
	// sync drops the cached version and re-downloads the whole contact snapshot.
	synced, err := utils.WaSyncContacts(true)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to sync contacts", err)
	}

	_, err = utils.TgReplyTextByContext(b, c,
		fmt.Sprintf("Successfully synced %d contacts", synced), nil, false)
	return err
}

func ClearMessageIdPairsHistoryHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	err := database.MsgIdDropAllPairs()
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to delete stored pairs", err)
	}

	_, err = utils.TgReplyTextByContext(b, c, "Successfully deleted all the stored pairs", nil, false)
	return err
}

func RestartWhatsAppConnectionHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	waClient := state.State.WhatsAppClient

	waClient.Disconnect()
	err := waClient.Connect()
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to reconnect to WA servers", err)
	}

	_, err = utils.TgReplyTextByContext(b, c, "Successfully restarted the WhatsApp connection", nil, false)
	return err
}

// execBridge replaces the current process with binary. It keeps the original
// command-line arguments (os.Args[1] can be a custom config path) and sets the
// variables that make the new process reply "Successfully restarted" to the
// command message. It returns only if the exec fails.
func execBridge(c *ext.Context, binary string) error {
	os.Setenv("WATG_IS_RESTARTED", "1")
	os.Setenv("WATG_CHAT_ID", fmt.Sprint(c.EffectiveChat.Id))
	os.Setenv("WATG_MESSAGE_ID", fmt.Sprint(c.EffectiveMessage.MessageId))

	return syscall.Exec(binary, os.Args, os.Environ())
}

// currentExecutable returns the path of the running binary, so a restart works
// when the bridge was not started from its own directory.
func currentExecutable() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return path.Join(".", "watgbridge")
}

// restartBridgeSoon re-executes the running binary in the background. The
// short delay lets the updater acknowledge the current update first, so
// Telegram does not deliver the same command to the new process again.
// onFailure runs if the exec fails, so the caller can restore what it stopped.
func restartBridgeSoon(b *gotgbot.Bot, c *ext.Context, onFailure func()) {
	go func() {
		time.Sleep(2 * time.Second)
		err := execBridge(c, currentExecutable())
		if onFailure != nil {
			onFailure()
		}
		utils.TgReplyWithErrorByContext(b, c, "Failed to run exec syscall to restart the bot", err)
	}()
}

func RestartBotHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	utils.TgReplyTextByContext(b, c, "Restarting the bridge, the WhatsApp session is kept...", nil, false)

	waClient := state.State.WhatsAppClient
	if waClient != nil {
		waClient.Disconnect()
	}

	restartBridgeSoon(b, c, func() {
		// The process keeps running, so bring the WhatsApp connection back.
		if waClient == nil {
			return
		}
		if err := waClient.Connect(); err != nil {
			utils.TgReplyWithErrorByContext(b, c, "Failed to reconnect to WA servers, use /restartwa", err)
		}
	})
	return nil
}

// NewQRHandler removes the current WhatsApp session and restarts the bridge,
// which then sends a fresh pairing QR code to the owner. Only the device row
// is removed; the chat/thread mappings in the bot database are not touched.
func NewQRHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	waClient := state.State.WhatsAppClient
	if waClient == nil || waClient.Store == nil {
		_, err := utils.TgReplyTextByContext(b, c, "WhatsApp client is not initialised", nil, false)
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	if waClient.Store.ID != nil {
		// Logout also deletes the device from the store on success. It fails
		// when WhatsApp has already dropped the session, so delete it locally.
		if err := waClient.Logout(ctx); err != nil {
			utils.TgReplyTextByContext(b, c,
				"Could not log out on WhatsApp's side (the session is probably already invalid), removing it locally", nil, false)
			if err := waClient.Store.Delete(ctx); err != nil {
				return utils.TgReplyWithErrorByContext(b, c, "Failed to delete the local WhatsApp session", err)
			}
		}
	}
	waClient.Disconnect()

	// The pairing flow always sends the QR code to the owner's private chat.
	qrDestination := "here"
	if c.EffectiveChat.Id != state.State.Config.Telegram.OwnerID {
		qrDestination = "to the bot owner's private chat"
	}

	utils.TgReplyTextByContext(b, c,
		"Session removed. Restarting now, a new QR code will be sent "+qrDestination+" in a few seconds.\n"+
			"On your phone: WhatsApp &gt; Linked devices &gt; Link a device.", nil, false)

	restartBridgeSoon(b, c, func() {
		// The session is already gone, so only a manual restart can pair again.
		utils.TgReplyTextByContext(b, c,
			"The WhatsApp session was removed but the bridge could not restart. Restart it manually to get a new QR code.", nil, false)
	})
	return nil
}

func JoinInviteLinkHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage: <code>" + html.EscapeString("/joininvitelink <invite_link>") + "</code>"

	args := c.Args()
	if len(args) <= 1 {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}
	rawInviteLink := args[1]
	cleanCode := utils.CleanInviteLink(rawInviteLink)

	waClient := state.State.WhatsAppClient

	// Query group info first to retrieve metadata and check if admin approval is required
	groupInfo, _ := waClient.GetGroupInfoFromLink(context.Background(), cleanCode)

	groupID, err := waClient.JoinGroupWithLink(context.Background(), cleanCode)
	if err != nil {
		if errors.Is(err, whatsmeow.ErrInviteLinkRevoked) {
			return utils.TgReplyWithErrorByContext(b, c, "The invite link has been revoked", err)
		} else if errors.Is(err, whatsmeow.ErrInviteLinkInvalid) {
			return utils.TgReplyWithErrorByContext(b, c, "The invite link is invalid or malformed", err)
		}
		return utils.TgReplyWithErrorByContext(b, c, "Failed to join", err)
	}

	var groupName string
	if groupInfo != nil && groupInfo.Name != "" {
		groupName = fmt.Sprintf(" (%s)", html.EscapeString(groupInfo.Name))
	}

	msgText := fmt.Sprintf("Joined a new group%s with ID: <code>%s</code>", groupName, groupID.String())
	if groupInfo != nil && groupInfo.IsJoinApprovalRequired {
		msgText = fmt.Sprintf("Request submitted to join group%s with ID: <code>%s</code> (Admin approval is required)", groupName, groupID.String())
	}

	_, err = utils.TgReplyTextByContext(b, c, msgText, nil, false)
	return err
}

func SetTargetGroupChatHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage: (Send in a topic) <code>" + html.EscapeString("/settargetgroupchat <group_id>") + "</code>"

	args := c.Args()
	if len(args) <= 1 {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}

	if !c.EffectiveMessage.IsTopicMessage || c.EffectiveMessage.MessageThreadId == 0 {
		_, err := utils.TgReplyTextByContext(b, c, "The command should be sent in a topic", nil, false)
		return err
	}

	var (
		cfg      = state.State.Config
		groupID  = args[1]
		waClient = state.State.WhatsAppClient
	)

	groupJID, _ := utils.WaParseJID(groupID)
	groupInfo, err := waClient.GetGroupInfo(context.Background(), groupJID)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to get group info", err)
	}
	groupJID = groupInfo.JID

	_, threadFound, err := database.ChatThreadGetTgFromWa(groupJID.String(), cfg.Telegram.TargetChatID)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to check database for existing mapping", err)
	} else if threadFound {
		_, err = utils.TgReplyTextByContext(b, c, "A topic already exists in database for the given WhatsApp chat. Aborting...", nil, false)
		return err
	}

	err = database.ChatThreadAddNewPair(groupJID.String(), cfg.Telegram.TargetChatID, c.EffectiveMessage.MessageThreadId)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to add the mapping in database. Unsuccessful", err)
	}

	_, err = utils.TgReplyTextByContext(b, c, "Successfully mapped", nil, false)
	return err
}

func UnlinkThreadHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	if !c.EffectiveMessage.IsTopicMessage || c.EffectiveMessage.MessageThreadId == 0 {
		_, err := utils.TgReplyTextByContext(b, c, "The command should be sent in a topic", nil, false)
		return err
	}

	var (
		tgChatId   = c.EffectiveChat.Id
		tgThreadId = c.EffectiveMessage.MessageThreadId
	)

	waChatId, err := database.ChatThreadGetWaFromTg(tgChatId, tgThreadId)
	if err != nil {
		err = utils.TgReplyWithErrorByContext(b, c, "Failed to get existing chat ID pairing", err)
		return err
	} else if waChatId == "" {
		_, err := utils.TgReplyTextByContext(b, c, "No existing chat pairing found!!", nil, false)
		return err
	}

	err = database.ChatThreadDropPairByTg(tgChatId, tgThreadId)
	if err != nil {
		err = utils.TgReplyWithErrorByContext(b, c, "Failed to delete the thread chat pairing", err)
		return err
	}

	_, err = utils.TgReplyTextByContext(b, c, "Successfully unlinked", nil, false)
	return err
}

func handleBlockUnblockUser(b *gotgbot.Bot, c *ext.Context, action events.BlocklistChangeAction) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}
	if !c.EffectiveMessage.IsTopicMessage || c.EffectiveMessage.MessageThreadId == 0 {
		_, err := utils.TgReplyTextByContext(b, c, "The command should be sent in a topic", nil, false)
		return err
	}

	var (
		tgChatId   = c.EffectiveChat.Id
		tgThreadId = c.EffectiveMessage.MessageThreadId
	)

	waChatId, err := database.ChatThreadGetWaFromTg(tgChatId, tgThreadId)
	if err != nil {
		err = utils.TgReplyWithErrorByContext(b, c, "Failed to get existing chat ID pairing", err)
		return err
	} else if waChatId == "" {
		_, err := utils.TgReplyTextByContext(b, c, "No existing chat pairing found!!", nil, false)
		return err
	}
	jid, _ := utils.WaParseJID(waChatId)
	_, err = state.State.WhatsAppClient.UpdateBlocklist(context.Background(), jid, action, "")
	if err != nil {
		err = utils.TgReplyWithErrorByContext(b, c, "Failed to change the blocklist status", err)
		return err
	}
	actionText := "blocked"
	if action == events.BlocklistChangeActionUnblock {
		actionText = "unblocked"
	}

	_, err = utils.TgReplyTextByContext(b, c, fmt.Sprintf("Successfully %s the user", actionText), nil, false)
	return err
}

func BlockCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	return handleBlockUnblockUser(b, c, events.BlocklistChangeActionBlock)
}

func UnblockCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	return handleBlockUnblockUser(b, c, events.BlocklistChangeActionUnblock)
}

func SetTargetPrivateChatHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage (Send in a topic): <code>" + html.EscapeString("/settargetprivatechat <user_id>") + "</code>"

	args := c.Args()
	if len(args) <= 1 {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}

	if !c.EffectiveMessage.IsTopicMessage || c.EffectiveMessage.MessageThreadId == 0 {
		_, err := utils.TgReplyTextByContext(b, c, "The command should be sent in a topic", nil, false)
		return err
	}

	var (
		cfg     = state.State.Config
		groupID = args[1]
	)

	userJID, _ := utils.WaParseJID(groupID)

	_, threadFound, err := database.ChatThreadGetTgFromWa(userJID.String(), cfg.Telegram.TargetChatID)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to check database for existing mapping", err)
	} else if threadFound {
		_, err = utils.TgReplyTextByContext(b, c, "A topic already exists in database for the given WhatsApp chat. Aborting...", nil, false)
		return err
	}

	err = database.ChatThreadAddNewPair(userJID.String(), cfg.Telegram.TargetChatID, c.EffectiveMessage.MessageThreadId)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to add the mapping in database. Unsuccessful", err)
	}

	_, err = utils.TgReplyTextByContext(b, c, "Successfully mapped", nil, false)
	return err
}

func GetProfilePictureHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	args := c.Args()
	var (
		waClient = state.State.WhatsAppClient
		userID   string
	)
	if len(args) <= 1 {
		tgChatId := c.EffectiveChat.Id
		tgThreadId := c.EffectiveMessage.MessageThreadId

		waChatId, err := database.ChatThreadGetWaFromTg(tgChatId, tgThreadId)
		if err != nil {
			return utils.TgReplyWithErrorByContext(b, c, "Failed to get existing chat ID pairing", err)
		} else if waChatId == "" {
			_, err := utils.TgReplyTextByContext(b, c, "No existing chat pairing found!!", nil, false)
			return err
		}

		userID = waChatId
	} else {
		userID = args[1]
	}

	userJID, _ := utils.WaParseJID(userID)

	ppInfo, err := waClient.GetProfilePictureInfo(context.Background(), userJID, &whatsmeow.GetProfilePictureParams{})
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to fetch profile picture info from WhatsApp", err)
	}

	res, err := http.DefaultClient.Get(ppInfo.URL)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to make HTTP GET request to profile picture URL", err)
	}
	defer res.Body.Close()

	imgBytes, err := io.ReadAll(res.Body)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to read HTTP response body", err)
	}

	opts := &gotgbot.SendPhotoOpts{
		ReplyParameters: &gotgbot.ReplyParameters{
			MessageId: c.EffectiveMessage.MessageId,
		},
	}
	if c.EffectiveMessage.IsTopicMessage {
		opts.MessageThreadId = c.EffectiveMessage.MessageThreadId
	}
	_, err = b.SendPhoto(c.EffectiveChat.Id, &gotgbot.FileReader{Data: bytes.NewReader(imgBytes)}, opts)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to send photo", err)
	}

	return nil
}

func SyncTopicNamesHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	chatThreadPairs, err := database.ChatThreadGetAllPairs(c.EffectiveChat.Id)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "failed to retreive chat thread pairs from database", err)
	}

	// Topic names come from the local contact database, so refresh it from
	// WhatsApp first. A failed refresh is not fatal: the names already stored
	// are still applied.
	if _, syncErr := utils.WaSyncContacts(false); syncErr != nil {
		utils.TgReplyTextByContext(b, c,
			"Could not refresh the WhatsApp contact list ("+html.EscapeString(syncErr.Error())+"), renaming topics with the names already stored", nil, false)
	}

	groupsByJID := map[string]string{}
	if waClient := state.State.WhatsAppClient; waClient != nil {
		if groups, groupsErr := waClient.GetJoinedGroups(context.Background()); groupsErr == nil {
			for _, group := range groups {
				groupsByJID[group.JID.ToNonAD().String()] = group.Name
			}
		}
	}

	var (
		renamed  int
		failures []string
	)
	for _, pair := range chatThreadPairs {
		waChatId := pair.ID
		tgThreadId := pair.TgThreadId

		if waChatId == "status@broadcast" || waChatId == "calls" || waChatId == "mentions" || tgThreadId == 0 {
			continue
		}
		waChatJid, ok := utils.WaParseJID(waChatId)
		if !ok {
			failures = append(failures, waChatId+": invalid WhatsApp id")
			continue
		}

		newName := ""
		if waChatJid.Server == waTypes.GroupServer {
			newName = groupsByJID[waChatJid.ToNonAD().String()]
			if newName == "" {
				newName = utils.WaGetGroupName(waChatJid)
			}
		} else {
			newName = utils.WaGetContactName(waChatJid)
		}
		// Telegram rejects empty names and anything past 128 characters.
		newName = strings.TrimSpace(newName)
		if len([]rune(newName)) > 128 {
			newName = string([]rune(newName)[:128])
		}
		if newName == "" {
			failures = append(failures, waChatId+": WhatsApp returned no name")
			continue
		}

		_, editErr := b.EditForumTopic(c.EffectiveChat.Id, tgThreadId, &gotgbot.EditForumTopicOpts{
			Name: newName,
		})
		if editErr != nil && !tgTopicEditIsNoop(editErr) {
			failures = append(failures, fmt.Sprintf("%s: %s", newName, editErr.Error()))
			continue
		}
		renamed++
		// editForumTopic is limited to 30 requests per second per chat.
		time.Sleep(100 * time.Millisecond)
	}

	report := fmt.Sprintf("Synced %d of %d topic names", renamed, len(chatThreadPairs))
	if len(failures) > 0 {
		shown := failures
		if len(shown) > 15 {
			shown = shown[:15]
		}
		report += fmt.Sprintf("\n\n%d could not be renamed:", len(failures))
		for _, failure := range shown {
			report += "\n• " + html.EscapeString(failure)
		}
		if len(failures) > len(shown) {
			report += fmt.Sprintf("\n• … and %d more", len(failures)-len(shown))
		}
	}

	_, err = utils.TgReplyTextByContext(b, c, report, nil, false)
	return err
}

// tgTopicEditIsNoop reports whether Telegram rejected the edit only because
// the topic already has that name, which is a successful sync.
func tgTopicEditIsNoop(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not modified") || strings.Contains(msg, "topic_not_modified")
}

func HelpCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	helpString := "Here are the available commands:\n\n"

	for _, command := range state.State.TelegramCommands {
		helpString += fmt.Sprintf("- <code>/%s</code> : %s\n",
			command.Command, html.EscapeString(command.Description))
	}

	_, err := utils.TgReplyTextByContext(b, c, helpString, nil, false)
	return err
}

func BackupCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	mode := strings.ToLower(strings.TrimSpace(state.State.Config.Backup.Mode))
	if mode == "tread" {
		mode = "thread"
	}

	if mode == "" || mode == "none" {
		_, err := utils.TgReplyTextByContext(b, c,
			"Backup está desativado no config (`backup.mode: none`).", nil, false)
		return err
	}

	if err := utils.RunDatabaseBackupOnce(); err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Falha ao gerar/enviar backup", err)
	}

	_, err := utils.TgReplyTextByContext(b, c, "Backup enviado com sucesso.", nil, false)
	return err
}

func SendToWhatsAppHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage : Reply to a message, <code>" + html.EscapeString("/send <target_id>") + "</code>\n"
	usageString += "Example : <code>/send 911234567890</code>"

	args := c.Args()
	if len(args) <= 1 || c.EffectiveMessage.ReplyToMessage == nil || c.EffectiveMessage.ReplyToMessage.ForumTopicCreated != nil {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}
	waChatID := args[1]

	var (
		msgToForward                   = c.EffectiveMessage.ReplyToMessage
		msgToReplyTo  *gotgbot.Message = nil
		stanzaID                       = ""
		participantID                  = ""
	)

	waChatJID, ok := utils.WaParseJID(waChatID)
	if !ok {
		_, err := utils.TgReplyTextByContext(b, c, "Provided JID is not valid", nil, false)
		return err
	}

	return utils.TgSendToWhatsApp(b, c, msgToForward, msgToReplyTo, waChatJID, participantID, stanzaID, "", false)
}

func RevokeCommandHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage : Reply to a message, <code>/revoke</code>"

	if c.EffectiveMessage.ReplyToMessage == nil || c.EffectiveMessage.ReplyToMessage.ForumTopicClosed != nil {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}

	var (
		waClient    = state.State.WhatsAppClient
		msgToRevoke = c.EffectiveMessage.ReplyToMessage
		chatId      = c.EffectiveChat.Id
	)

	waMsgId, _, waChatId, err := database.MsgIdGetWaFromTg(chatId, msgToRevoke.MessageId, msgToRevoke.MessageThreadId)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "failed to retrieve WhatsApp side IDs", err)
	}

	chatJid, _ := utils.WaParseJID(waChatId)
	revokeMessage := waClient.BuildRevoke(chatJid, waTypes.EmptyJID, waMsgId)
	_, err = waClient.SendMessage(context.Background(), chatJid, revokeMessage)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "failed to revoke message", err)
	}

	_, err = utils.TgReplyTextByContext(b, c, "<i>Successfully revoked</i>", nil, false)
	return err
}

func RevokeCallbackHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	var (
		waClient = state.State.WhatsAppClient
		cq       = c.CallbackQuery
		data     = strings.Split(cq.Data, "_")
	)

	if len(data) == 3 {

		confirmKeyboard := utils.TgMakeRevokeKeyboard(data[1], data[2], true)
		_, _, err := b.EditMessageText(&gotgbot.EditMessageTextOpts{
			Text:        "Revoke the message ?",
			ChatId:      c.EffectiveChat.Id,
			MessageId:   c.EffectiveMessage.MessageId,
			ReplyMarkup: *confirmKeyboard,
		})
		cq.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      "Are you sure ?",
			ShowAlert: false,
		})
		return err

	} else if len(data) == 4 {

		confirmation := data[3]
		if confirmation == "n" {

			revokeKeyboard := utils.TgMakeRevokeKeyboard(data[1], data[2], false)
			_, _, err := b.EditMessageText(&gotgbot.EditMessageTextOpts{
				Text:        "Successfully sent",
				ChatId:      c.EffectiveChat.Id,
				MessageId:   c.EffectiveMessage.MessageId,
				ReplyMarkup: *revokeKeyboard,
			})
			cq.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
				Text:      "Aborted",
				ShowAlert: true,
			})
			return err

		} else if confirmation == "y" {

			chatJid, _ := utils.WaParseJID(data[2])
			revokeMesssage := waClient.BuildRevoke(chatJid, waTypes.EmptyJID, data[1])
			_, err := waClient.SendMessage(context.Background(), chatJid, revokeMesssage)
			if err != nil {
				_, err = cq.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
					Text:      "Failed to send revoke message : " + err.Error(),
					ShowAlert: true,
					CacheTime: 60,
				})
				return err
			} else {
				_, err = cq.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
					Text:      "Successfully revoked",
					ShowAlert: true,
					CacheTime: 60,
				})
				b.EditMessageText(&gotgbot.EditMessageTextOpts{
					Text:      "<i>Revoked</i>",
					ChatId:    c.EffectiveChat.Id,
					MessageId: c.EffectiveMessage.MessageId,
					ReplyMarkup: gotgbot.InlineKeyboardMarkup{
						InlineKeyboard: [][]gotgbot.InlineKeyboardButton{},
					},
				})
				database.MsgIdDeletePair(c.EffectiveChat.Id, c.EffectiveMessage.MessageId)
				return err
			}

		} else {

			_, err := cq.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
				Text:      "Invalid callback query",
				ShowAlert: true,
				CacheTime: 60,
			})
			return err
		}

	} else {

		_, err := cq.Answer(b, &gotgbot.AnswerCallbackQueryOpts{
			Text:      "Invalid callback query",
			ShowAlert: true,
			CacheTime: 60,
		})
		return err
	}
}

func SetStatusMessageHandler(b *gotgbot.Bot, c *ext.Context) error {
	if !utils.TgUpdateIsAuthorized(b, c) {
		return nil
	}

	usageString := "Usage: <code>" + html.EscapeString("/setstatusmessage <new status message>") + "</code>"

	args := c.Args()
	if len(args) <= 1 {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}

	statusText := strings.Join(args[1:], " ")
	if strings.TrimSpace(statusText) == "" {
		_, err := utils.TgReplyTextByContext(b, c, usageString, nil, false)
		return err
	}

	waClient := state.State.WhatsAppClient
	err := utils.WaSetStatusMessage(context.Background(), waClient, statusText)
	if err != nil {
		return utils.TgReplyWithErrorByContext(b, c, "Failed to update WhatsApp status message", err)
	}

	_, err = utils.TgReplyTextByContext(b, c,
		fmt.Sprintf("Successfully updated WhatsApp status message to:\n\n<code>%s</code>", html.EscapeString(statusText)), nil, false)
	return err
}
