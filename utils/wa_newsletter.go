package utils

import (
	"context"

	"watgbridge/state"

	"go.mau.fi/whatsmeow"
	waTypes "go.mau.fi/whatsmeow/types"
)

// WaUploadMedia uploads media for the given chat. WhatsApp channels (newsletters)
// are not end-to-end encrypted, so their media has to be uploaded unencrypted:
// the response then has no MediaKey or FileEncSHA256, and carries a Handle that
// must be passed when sending the message (see WaMediaSendExtra).
func WaUploadMedia(ctx context.Context, chat waTypes.JID, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	waClient := state.State.WhatsAppClient
	if chat.Server == waTypes.NewsletterServer {
		return waClient.UploadNewsletter(ctx, data, mediaType)
	}
	return waClient.Upload(ctx, data, mediaType)
}

// WaMediaSendExtra returns the extra send parameters needed for media uploaded
// with WaUploadMedia. It is a no-op for chats other than channels.
func WaMediaSendExtra(chat waTypes.JID, uploaded whatsmeow.UploadResponse) whatsmeow.SendRequestExtra {
	if chat.Server != waTypes.NewsletterServer {
		return whatsmeow.SendRequestExtra{}
	}
	return whatsmeow.SendRequestExtra{MediaHandle: uploaded.Handle}
}
