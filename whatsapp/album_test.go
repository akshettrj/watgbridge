package whatsapp

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"watgbridge/database"
	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// albumBotClient answers media requests like Telegram does: an album with less
// than 2 or more than 10 items is rejected as a whole.
type albumBotClient struct {
	fakeBotClient
	failAlbum int // number of the sendMediaGroup call to reject, 0 for none
	albums    int
	delivered []int // items in each accepted request
	texts     []string
}

func (c *albumBotClient) RequestWithContext(_ context.Context, _ string, method string, params map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	switch method {
	case "sendPhoto", "sendVideo":
		c.delivered = append(c.delivered, 1)
		return json.RawMessage(`{"message_id":1}`), nil

	case "sendMediaGroup":
		c.albums++
		count := len(params["media"].(gotgbot.InputMedias))
		if count < 2 || count > 10 || c.albums == c.failAlbum {
			return nil, &gotgbot.TelegramError{Method: method, Code: 400, Description: "Bad Request: album rejected"}
		}
		c.delivered = append(c.delivered, count)
		msgs := make([]gotgbot.Message, count)
		for i := range msgs {
			msgs[i].MessageId = int64(100*c.albums + i)
		}
		return json.Marshal(msgs)

	case "sendMessage":
		c.texts = append(c.texts, params["text"].(string))
		return json.RawMessage(`{"message_id":2}`), nil
	}
	return nil, fmt.Errorf("unexpected method %s", method)
}

// bridgeAlbum buffers count photos of one chat and flushes them.
func bridgeAlbum(t *testing.T, client *albumBotClient, count int) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open test database : %v", err)
	}
	if err := db.AutoMigrate(&database.MsgIdPair{}); err != nil {
		t.Fatalf("failed to migrate message ID pairs : %v", err)
	}
	oldDB := state.State.Database
	state.State.Database = db
	t.Cleanup(func() { state.State.Database = oldDB })

	cfg := &state.Config{}
	cfg.WhatsApp.AlbumGrouping = true
	cfg.WhatsApp.AlbumTimeoutSeconds = 3600 // flushed by hand below
	chat := waTypes.NewJID("1234567890", waTypes.GroupServer)
	v := &events.Message{Info: waTypes.MessageInfo{MessageSource: waTypes.MessageSource{Chat: chat}}}

	for i := range count {
		bc := &bridgeContext{cfg: cfg, tgBot: newTestBot(t, client), msgId: fmt.Sprint(i), chatStr: chat.String()}
		if !bc.addMediaToAlbum(v, "photo", []byte("photo"), "", false) {
			t.Fatal("photo was not added to the album")
		}
	}
	flushAlbum(chat.String())
}

func TestFlushAlbumSplitsLargeAlbums(t *testing.T) {
	tests := []struct {
		count int
		want  []int
	}{
		{1, []int{1}},
		{10, []int{10}},
		{11, []int{10, 1}},
		{25, []int{10, 10, 5}},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.count), func(t *testing.T) {
			client := &albumBotClient{}
			bridgeAlbum(t, client, tt.count)

			if fmt.Sprint(client.delivered) != fmt.Sprint(tt.want) {
				t.Errorf("delivered %v, want %v", client.delivered, tt.want)
			}
			if len(client.texts) != 0 {
				t.Errorf("unexpected error messages: %q", client.texts)
			}
		})
	}
}

func TestFlushAlbumContinuesAfterFailedPart(t *testing.T) {
	client := &albumBotClient{failAlbum: 1}
	bridgeAlbum(t, client, 25)

	if want := []int{10, 5}; fmt.Sprint(client.delivered) != fmt.Sprint(want) {
		t.Errorf("delivered %v, want %v", client.delivered, want)
	}
	if len(client.texts) != 1 {
		t.Errorf("got %d error messages, want 1", len(client.texts))
	}
}
