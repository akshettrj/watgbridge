package database

import (
	"context"
	"testing"
	"time"

	"watgbridge/state"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	testTgChatId   int64 = -1001
	testTgThreadId int64 = 7
	testWaChatId         = "123-456@g.us"
)

func setupPairTestDB(t *testing.T) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("Failed to open test database: %v", err)
	}
	if err := db.AutoMigrate(&MsgIdPair{}); err != nil {
		t.Fatalf("Failed to migrate message ID pairs: %v", err)
	}
	// One connection, so every query sees the same in-memory database.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("Failed to get the underlying database: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	previous := state.State.Database
	state.State.Database = db
	t.Cleanup(func() {
		state.State.Database = previous
		sqlDB.Close()
	})
}

func TestMsgIdWaitWaFromTgReturnsStoredPairAtOnce(t *testing.T) {
	setupPairTestDB(t)

	if err := MsgIdAddNewPair("WA1", "1@s.whatsapp.net", testWaChatId, testTgChatId, 10, testTgThreadId); err != nil {
		t.Fatalf("Failed to add pair: %v", err)
	}

	// An already finished context: a stored pair must still be returned.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	msgId, _, chatId, err := MsgIdWaitWaFromTg(ctx, testTgChatId, 10, testTgThreadId)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if msgId != "WA1" || chatId != testWaChatId {
		t.Fatalf("Got pair (%q, %q), want (%q, %q)", msgId, chatId, "WA1", testWaChatId)
	}
}

func TestMsgIdWaitWaFromTgWaitsForPairSavedLater(t *testing.T) {
	setupPairTestDB(t)

	type result struct {
		msgId string
		err   error
	}
	done := make(chan result, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() {
		msgId, _, _, err := MsgIdWaitWaFromTg(ctx, testTgChatId, 20, testTgThreadId)
		done <- result{msgId, err}
	}()

	// Let the waiter find nothing and start waiting, as when a bot's reply is
	// handled while the message it replies to is still being bridged.
	time.Sleep(50 * time.Millisecond)

	// A pair for another message must not satisfy the waiter.
	if err := MsgIdAddNewPair("WA-OTHER", "1@s.whatsapp.net", testWaChatId, testTgChatId, 21, testTgThreadId); err != nil {
		t.Fatalf("Failed to add pair: %v", err)
	}
	if err := MsgIdAddNewPair("WA2", "1@s.whatsapp.net", testWaChatId, testTgChatId, 20, testTgThreadId); err != nil {
		t.Fatalf("Failed to add pair: %v", err)
	}

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Unexpected error: %v", r.err)
		}
		if r.msgId != "WA2" {
			t.Fatalf("Got msgId %q, want %q", r.msgId, "WA2")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Waiter was not woken after the pair was saved")
	}
}

func TestMsgIdWaitWaFromTgGivesUpWhenContextEnds(t *testing.T) {
	setupPairTestDB(t)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	msgId, _, _, err := MsgIdWaitWaFromTg(ctx, testTgChatId, 30, testTgThreadId)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if msgId != "" {
		t.Fatalf("Got msgId %q, want none", msgId)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Waited %v, want it to stop when the context ends", elapsed)
	}

	msgPairWaiters.mu.Lock()
	leftover := len(msgPairWaiters.waiters)
	msgPairWaiters.mu.Unlock()
	if leftover != 0 {
		t.Fatalf("Got %d waiter entries left after giving up, want 0", leftover)
	}
}
