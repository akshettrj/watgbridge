package database

import (
	"testing"
	"watgbridge/state"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMsgIdPairTelegramLookupIndex(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("Failed to open test database: %v", err)
	}

	if err := db.AutoMigrate(&MsgIdPair{}); err != nil {
		t.Fatalf("Failed to migrate message ID pairs: %v", err)
	}

	if !db.Migrator().HasIndex(&MsgIdPair{}, "idx_msg_id_pairs_tg_chat_msg_thread") {
		t.Fatal("Expected Telegram chat/message/thread lookup index to exist")
	}
}

func TestEphemeralSettingsStorageAndRetrieval(t *testing.T) {
	// This test verifies that ephemeral settings can be stored and retrieved
	// for a WhatsApp chat, which is the foundation for issue #46.

	// Note: This test requires database initialization which is done in main.
	// For now, this is a placeholder to document expected behavior.

	if state.State.Database == nil {
		t.Skip("Database not initialized in test context")
	}

	testChatId := "1234567890@g.us"

	// Store ephemeral settings
	err := UpdateEphemeralSettings(testChatId, true, 86400)
	if err != nil {
		t.Fatalf("Failed to update ephemeral settings: %v", err)
	}

	// Retrieve ephemeral settings
	isEphemeral, timer, found, err := GetEphemeralSettings(testChatId)
	if err != nil {
		t.Fatalf("Failed to get ephemeral settings: %v", err)
	}

	if !found {
		t.Fatal("Ephemeral settings not found after being stored")
	}

	if !isEphemeral {
		t.Error("Expected isEphemeral to be true")
	}

	if timer != 86400 {
		t.Errorf("Expected timer to be 86400, got %d", timer)
	}
}
