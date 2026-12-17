package database

import (
	"database/sql"
	"time"

	"watgbridge/state"
)

type MsgIdPair struct {
	// WhatsApp
	ID            string `gorm:"primaryKey;"` // Message ID
	ParticipantId string // Sender JID
	WaChatId      string // Chat JID

	// Telegram
	TgChatId   int64 `gorm:"index:idx_msg_id_pairs_tg_chat_msg_thread,priority:1"`
	TgThreadId int64 `gorm:"index:idx_msg_id_pairs_tg_chat_msg_thread,priority:3"`
	TgMsgId    int64 `gorm:"index:idx_msg_id_pairs_tg_chat_msg_thread,priority:2"`

	MarkRead sql.NullBool
	AutoReacted bool
}

type ChatThreadPair struct {
	ID         string `gorm:"primaryKey;"` // WhatsApp Chat ID
	TgChatId   int64  // Telegram Chat ID
	TgThreadId int64  // Telegram Thread ID (Topics)
}

type ContactName struct {
	ID           string `gorm:"primaryKey;"` // WhatsApp Contact JID
	FirstName    string
	FullName     string
	PushName     string
	BusinessName string
	Server       string
}

type ChatEphemeralSettings struct {
	ID             string `gorm:"primaryKey;"` // WhatsApp Chat ID
	IsEphemeral    bool
	EphemeralTimer uint32
}

type Avatar struct {
	ID        string `gorm:"primaryKey;"` // WhatsApp Contact JID
	PictureID string // WhatsApp profile picture ID
	EmojiID   string // Telegram custom emoji ID, empty if there is no picture
	NextCheck time.Time
}

type MessageReceipt struct {
	WaMsgId       string    `gorm:"primaryKey;index:idx_receipt_msg_chat_participant;index:idx_receipt_msg_chat"`
	WaChatId      string    `gorm:"primaryKey;index:idx_receipt_msg_chat_participant;index:idx_receipt_msg_chat"`
	ParticipantId string    `gorm:"primaryKey;index:idx_receipt_msg_chat_participant"`
	ReceiptType   string
	ReceiptTime   time.Time
}

func AutoMigrate() error {
	db := state.State.Database
	err := db.AutoMigrate(
		&MsgIdPair{},
		&ChatThreadPair{},
		&ContactName{},
		&ChatEphemeralSettings{},
		&MessageReceipt{},
		&Avatar{},
	)
	if err != nil {
		return err
	}

	// Ensure indexes exist for message_receipts queries
	// MsgReceiptGetByMsg queries by wa_msg_id + wa_chat_id (no participant_id)
	db.Exec("CREATE INDEX IF NOT EXISTS idx_message_receipts_msg_chat ON message_receipts(wa_msg_id, wa_chat_id)")

	// MsgReceiptUpsert queries by wa_msg_id + wa_chat_id + participant_id
	db.Exec("CREATE INDEX IF NOT EXISTS idx_message_receipts_msg_chat_participant ON message_receipts(wa_msg_id, wa_chat_id, participant_id)")

	return nil
}
