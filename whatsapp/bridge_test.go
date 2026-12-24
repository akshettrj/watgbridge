package whatsapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"watgbridge/database"
	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type recordingBot struct {
	mu         sync.Mutex
	calls      []string
	groups     []int
	nextID     int64
	failGroups bool
	texts      []string
}

func (r *recordingBot) RequestWithContext(_ context.Context, _ string, method string, params map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, method)
	if method == "sendMessage" {
		r.texts = append(r.texts, fmt.Sprint(params["text"]))
	}
	if method != "sendMediaGroup" {
		r.nextID++
		return json.RawMessage(fmt.Sprintf(`{"message_id":%d,"chat":{"id":1,"type":"supergroup"}}`, r.nextID)), nil
	}
	if r.failGroups {
		return nil, errors.New("nope")
	}
	raw, _ := json.Marshal(params["media"])
	n := strings.Count(string(raw), `"type"`)
	if n == 0 {
		n = strings.Count(fmt.Sprint(params["media"]), "attach://")
	}
	r.groups = append(r.groups, n)
	var msgs []string
	for range n {
		r.nextID++
		msgs = append(msgs, fmt.Sprintf(`{"message_id":%d,"chat":{"id":1,"type":"supergroup"}}`, r.nextID))
	}
	return json.RawMessage("[" + strings.Join(msgs, ",") + "]"), nil
}
func (r *recordingBot) GetAPIURL(*gotgbot.RequestOpts) string { return gotgbot.DefaultAPIURL }
func (r *recordingBot) FileURL(string, string, *gotgbot.RequestOpts) string {
	return gotgbot.DefaultAPIURL
}
func (r *recordingBot) count(method string) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c == method {
			n++
		}
	}
	return
}

func setup(t *testing.T) (*recordingBot, func(id string) *bridgeContext) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	state.State.Database = db
	state.State.Logger = zap.NewNop()
	state.State.LocalLocation = time.UTC
	if err := database.AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	cfg := &state.Config{}
	cfg.SetDefaults()
	cfg.Telegram.TargetChatID = 1
	cfg.WhatsApp.AlbumTimeoutSeconds = 1
	state.State.Config = cfg
	rec := &recordingBot{}
	bot := &gotgbot.Bot{Token: "x", BotClient: rec}
	state.State.TelegramBot = bot
	return rec, func(id string) *bridgeContext {
		return &bridgeContext{cfg: cfg, logger: zap.NewNop(), tgBot: bot, msgId: id, senderStr: "7@lid", chatStr: "1@g.us"}
	}
}

var testPNG = []byte("\x89PNG\r\n\x1a\nxxxx")

func sendThirteen(newBC func(string) *bridgeContext, typ string) {
	album := &events.Message{Message: &waE2E.Message{AlbumMessage: &waE2E.AlbumMessage{ExpectedImageCount: proto.Uint32(13)}}}
	newBC("ALBUM").handleAlbumMessage(album)
	for i := range 13 {
		newBC(fmt.Sprintf("IMG%d", i)).addMediaToAlbum(typ, testPNG, "", false)
	}
	time.Sleep(300 * time.Millisecond)
}

func TestAlbumOfThirteenIsSplitAndEveryIDStored(t *testing.T) {
	for _, typ := range []string{albumPhoto, albumDocument} {
		t.Run(typ, func(t *testing.T) {
			rec, newBC := setup(t)
			sendThirteen(newBC, typ)
			rec.mu.Lock()
			defer rec.mu.Unlock()
			if fmt.Sprint(rec.groups) != "[10 3]" {
				t.Fatalf("groups %v, calls %v", rec.groups, rec.calls)
			}
			unread, _ := database.MsgIdGetUnread("1@g.us")
			if len(unread["7@lid"]) != 13 {
				t.Fatalf("stored %v", unread)
			}
		})
	}
}

func TestAlbumFallsBackToSingleItems(t *testing.T) {
	rec, newBC := setup(t)
	rec.failGroups = true
	sendThirteen(newBC, albumDocument)
	if rec.count("sendDocument") != 13 {
		t.Fatalf("calls %v", rec.calls)
	}
}

func TestSingleImageStoresPair(t *testing.T) {
	rec, newBC := setup(t)
	newBC("ONE").addMediaToAlbum(albumDocument, testPNG, "", false)
	time.Sleep(1300 * time.Millisecond)
	if rec.count("sendDocument") != 1 {
		t.Fatalf("calls %v", rec.calls)
	}
	if _, _, id, _ := database.MsgIdGetTgFromWa("ONE", "1@g.us"); id == 0 {
		t.Fatal("pair not stored")
	}
}

func TestPollVersions(t *testing.T) {
	poll := &waE2E.PollCreationMessage{Name: proto.String("Pizza?")}
	for i, msg := range []*waE2E.Message{
		{PollCreationMessage: poll}, {PollCreationMessageV2: poll}, {PollCreationMessageV3: poll},
		{PollCreationMessageV4: &waE2E.FutureProofMessage{Message: &waE2E.Message{PollCreationMessage: poll}}},
		{PollCreationMessageV5: poll}, {PollCreationMessageV6: poll},
	} {
		if getPollCreationMessage(msg).GetName() != "Pizza?" {
			t.Errorf("version %d not recognised", i+1)
		}
	}
	if getPollCreationMessage(&waE2E.Message{Conversation: proto.String("x")}) != nil {
		t.Error("text seen as poll")
	}
}

func TestReactionRevokeWithoutText(t *testing.T) {
	rec, newBC := setup(t)
	database.MsgIdAddNewPair("X", "7@lid", "1@g.us", 1, 5, 0)
	v := &events.Message{Info: waTypes.MessageInfo{MessageSource: waTypes.MessageSource{Chat: waTypes.NewJID("1", waTypes.GroupServer)}}}
	newBC("R").handleReaction(v, &waE2E.ReactionMessage{Key: nil})
	r := &waE2E.ReactionMessage{}
	r.Key = &waCommon.MessageKey{ID: proto.String("X")}
	newBC("R2").handleReaction(v, r)
	if rec.count("sendMessage") != 1 {
		t.Fatalf("calls %v", rec.calls)
	}
}

// With no WhatsApp client every download fails, which exercises the retries.
func TestDownloadRetriesThenReportsOnce(t *testing.T) {
	rec, newBC := setup(t)
	old := mediaRetryDelays
	mediaRetryDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	defer func() { mediaRetryDelays = old }()
	v := &events.Message{Info: waTypes.MessageInfo{ID: "DL"}, Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: proto.String("x")}}}
	newBC("DL").handleImageMessage(v)
	if rec.count("sendMessage") != 0 {
		t.Fatal("reported before retrying")
	}
	time.Sleep(300 * time.Millisecond)
	if rec.count("sendMessage") != 1 {
		t.Fatalf("calls %v", rec.calls)
	}
	mediaRetriesMu.Lock()
	defer mediaRetriesMu.Unlock()
	if len(mediaRetries) != 0 {
		t.Fatal("retry state leaked")
	}
}

func TestMissingMessageNotice(t *testing.T) {
	rec, _ := setup(t)
	old := missingMessageNoticeDelay
	missingMessageNoticeDelay = 50 * time.Millisecond
	defer func() { missingMessageNoticeDelay = old }()
	missingMessagesMu.Lock()
	clear(missingMessages)
	missingMessagesMu.Unlock()
	database.ChatThreadAddNewPair("status@broadcast", 1, 9)
	info := func(id string) waTypes.MessageInfo {
		return waTypes.MessageInfo{ID: id, MessageSource: waTypes.MessageSource{IsFromMe: true, Chat: waTypes.StatusBroadcastJID}}
	}
	state.State.Config.WhatsApp.SendMyMessagesFromOtherDevices = true
	trackMissingMessage(&events.UndecryptableMessage{Info: info("LOST")})
	trackMissingMessage(&events.UndecryptableMessage{Info: info("LOST")})
	trackMissingMessage(&events.UndecryptableMessage{Info: info("LATE")})
	resolveMissingMessage(&events.Message{Info: info("LATE")})
	time.Sleep(200 * time.Millisecond)
	if rec.count("sendMessage") != 1 {
		t.Fatalf("calls %v", rec.calls)
	}
	if _, _, id, _ := database.MsgIdGetTgFromWa("LOST", "status@broadcast"); id != 0 {
		t.Fatal("notice would make the real message a duplicate")
	}
}

func TestStickerFile(t *testing.T) {
	dir := t.TempDir()
	make := func(name string, args ...string) []byte {
		out := filepath.Join(dir, name)
		cmd := exec.Command("ffmpeg", append(append([]string{"-loglevel", "error", "-f", "lavfi"}, args...), out)...)
		if msg, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("ffmpeg cannot create test sticker: %v %s", err, msg)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	static := make("s.webp", "-i", "color=red@0.5:s=64x64,format=rgba", "-frames:v", "1", "-c:v", "libwebp", "-lossless", "1")
	name, data := stickerFile("image/webp", static)
	img, err := png.Decode(bytes.NewReader(data))
	if name != "sticker.png" || err != nil {
		t.Fatal(name, err)
	}
	if c := color.NRGBAModel.Convert(img.At(5, 5)).(color.NRGBA); c.R < 250 || c.G > 5 || c.A < 120 || c.A > 135 {
		t.Fatalf("colour not preserved: %v", c)
	}

	animated := make("a.webp", "-i", "testsrc=s=64x64:r=5:d=1", "-c:v", "libwebp_anim", "-loop", "0")
	if name, data = stickerFile("image/webp", animated); name != "sticker.webp" || !bytes.Equal(data, animated) {
		t.Fatal("animated sticker changed:", name)
	}
	if name, _ = stickerFile("application/was", []byte("x")); name != "sticker.was" {
		t.Fatal(name)
	}
}

func TestStickerDescriptionAndSoundName(t *testing.T) {
	msg := &waE2E.StickerMessage{AccessibilityLabel: proto.String("Katze winkt "), Emojis: proto.String("👋")}
	if got := stickerDescription(msg); got != "Katze winkt 👋" {
		t.Fatalf("%q", got)
	}
	if got := stickerDescription(&waE2E.StickerMessage{}); got != "" {
		t.Fatalf("%q", got)
	}
	if audioExtension("audio/ogg; codecs=opus") != ".ogg" || audioExtension("audio/mp4") != ".m4a" {
		t.Fatal("wrong extension")
	}
}

// Both files of an audio sticker must be retried and reported on their own.
func TestAudioStickerOriginalHandlesBothFiles(t *testing.T) {
	rec, newBC := setup(t)
	old := mediaRetryDelays
	mediaRetryDelays = []time.Duration{10 * time.Millisecond}
	defer func() { mediaRetryDelays = old }()
	state.State.Config.WhatsApp.AudioStickerMode = "original"
	v := &events.Message{Info: waTypes.MessageInfo{ID: "AS"}, Message: &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
		URL: proto.String("x"), Audio: &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{}},
	}}}
	newBC("AS").handleStickerMessage(v)
	time.Sleep(200 * time.Millisecond)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	all := strings.Join(rec.texts, "|")
	if len(rec.texts) != 2 || !strings.Contains(all, "the sticker:") || !strings.Contains(all, "the sticker sound:") {
		t.Fatalf("%q", rec.texts)
	}
}
