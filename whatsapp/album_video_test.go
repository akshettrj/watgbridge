package whatsapp

import (
	"testing"

	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// Albums are sent in a different way when they end up with a single item, which
// is also how videos sent on their own are bridged with album_grouping enabled.
func TestAlbumVideosAreSentWithMetadata(t *testing.T) {
	state.State.Logger = zap.NewNop()

	video := MediaItem{
		Type: "video",
		Data: []byte("\x00\x00\x00\x08moov\x00\x00\x00\x08mdat"), // enough to look streamable
		Video: &waE2E.VideoMessage{
			Seconds: proto.Uint32(12), Width: proto.Uint32(100), Height: proto.Uint32(200), JPEGThumbnail: []byte("thumbnail"),
		},
	}

	t.Run("single item", func(t *testing.T) {
		client := &fakeBotClient{result: `{}`}
		bc := &bridgeContext{cfg: &state.Config{}, logger: zap.NewNop(), tgBot: newTestBot(t, client)}

		bc.sendAlbumToTelegram([]MediaItem{video})

		if len(client.methods) != 1 || client.methods[0] != "sendVideo" {
			t.Fatalf("expected a single sendVideo call, got %v", client.methods)
		}
		for key, want := range map[string]any{
			"duration": int64(12), "width": int64(100), "height": int64(200), "supports_streaming": true,
		} {
			if got := client.params[key]; got != want {
				t.Errorf("expected %s to be %v, got %v", key, want, got)
			}
		}
		if client.params["thumbnail"] == nil {
			t.Error("expected a thumbnail")
		}
	})

	t.Run("multiple items", func(t *testing.T) {
		client := &fakeBotClient{result: `[]`}
		bc := &bridgeContext{cfg: &state.Config{}, logger: zap.NewNop(), tgBot: newTestBot(t, client)}

		bc.sendAlbumToTelegram([]MediaItem{{Type: "photo"}, video})

		if len(client.methods) != 1 || client.methods[0] != "sendMediaGroup" {
			t.Fatalf("expected a single sendMediaGroup call, got %v", client.methods)
		}
		medias := client.params["media"].(gotgbot.InputMedias)
		if len(medias) != 2 {
			t.Fatalf("expected 2 items, got %d", len(medias))
		}
		got, ok := medias[1].(*gotgbot.InputMediaVideo)
		if !ok {
			t.Fatalf("expected a video, got %T", medias[1])
		}
		if got.Duration != 12 || got.Width != 100 || got.Height != 200 || !got.SupportsStreaming || got.Thumbnail == nil {
			t.Errorf("unexpected metadata : %+v", got)
		}
	})
}
