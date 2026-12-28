package utils

import (
	"context"
	"testing"

	"watgbridge/database"
	"watgbridge/state"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type fakeLIDs struct{ store.LIDStore }

func (fakeLIDs) GetLIDForPN(context.Context, waTypes.JID) (waTypes.JID, error) {
	return waTypes.NewJID("777", waTypes.HiddenUserServer), nil
}

func TestUnreadFoundUnderLID(t *testing.T) {
	state.State.Logger = zap.NewNop()
	db, err := gorm.Open(sqlite.Open("file:receipts?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	state.State.Database = db
	if err := database.AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	own := waTypes.NewJID("49100", waTypes.DefaultUserServer)
	cli := &whatsmeow.Client{Store: &store.Device{ID: &own, LID: waTypes.NewJID("555", waTypes.HiddenUserServer), LIDs: fakeLIDs{}}}
	state.State.WhatsAppClient = cli
	defer func() { state.State.WhatsAppClient = nil }()

	database.MsgIdAddNewPair("A", "777:3@lid", "777@lid", 1, 10, 1)
	database.MsgIdAddNewPair("B", "777@lid", "777@lid", 1, 11, 1)
	database.MsgIdAddNewPair("MINE", "555:40@lid", "777@lid", 1, 12, 1)

	pn := waTypes.NewJID("49200", waTypes.DefaultUserServer)
	if old, _ := database.MsgIdGetUnread(pn.String()); len(old) != 0 {
		t.Fatal("test does not reproduce the mismatch")
	}
	count := 0
	for _, alias := range waChatAliases(context.Background(), cli, pn) {
		unread, err := database.MsgIdGetUnread(alias.String())
		if err != nil {
			t.Fatal(err)
		}
		for _, ids := range unread {
			for _, id := range ids {
				if id == "MINE" {
					t.Error("own message treated as unread")
				}
				count++
			}
		}
	}
	if count != 2 {
		t.Fatalf("found %d unread messages, want 2", count)
	}
	if err := database.MsgIdMarkManyRead("777@lid", []string{"A", "B"}); err != nil {
		t.Fatal(err)
	}
	if left, _ := database.MsgIdGetUnread("777@lid"); len(left) != 0 {
		t.Fatalf("still unread: %v", left)
	}
}
