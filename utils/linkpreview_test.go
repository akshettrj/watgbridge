package utils

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

func TestParseLinkPreview(t *testing.T) {
	base, _ := url.Parse("https://example.com/a/b")
	p := parseLinkPreview([]byte(`<head><title>Fallback</title>
<META content="Tom &amp; Jerry's" property='og:title'><meta name=description content="a > b
 c"><meta property="og:image" content="/i.png"></head>`), base)
	if p.Title != "Tom & Jerry's" || p.ImageURL != "https://example.com/i.png" {
		t.Fatalf("got %+v", p)
	}
	if p = parseLinkPreview([]byte("<title>\n Only  title</title>"), base); p.Title != "Only title" {
		t.Fatalf("got %+v", p)
	}
}

func TestIsPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1": false, "10.0.0.1": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.100.1.1": false, "::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "0.0.0.0": false, "1.1.1.1": true, "2606:4700::1": true} {
		if got := isPublicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: got %v", addr, got)
		}
	}
}

func linkMsg(text, link string) *gotgbot.Message {
	return &gotgbot.Message{Text: text, Entities: []gotgbot.MessageEntity{{Type: "url", Offset: int64(strings.Index(text, link)), Length: int64(len(link))}}}
}

func TestAddLinkPreview(t *testing.T) {
	state.State.Logger = zap.NewNop()
	var pic bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(0, 0, color.White)
	png.Encode(&pic, img)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/i.png" {
			w.Write(pic.Bytes())
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<meta property="og:title" content="Titel"><meta property="og:description" content="Text"><meta property="og:image" content="/i.png">`))
	}))
	defer srv.Close()
	msg := linkMsg("schau "+srv.URL, srv.URL)

	ext := &waE2E.ExtendedTextMessage{Text: proto.String(msg.Text)}
	if WaAddLinkPreview(context.Background(), nil, msg, ext) {
		t.Fatal("must not fetch from loopback")
	}

	old := linkPreviewClient
	linkPreviewClient = srv.Client()
	defer func() { linkPreviewClient = old }()
	if !WaAddLinkPreview(context.Background(), nil, msg, ext) {
		t.Fatal("no preview")
	}
	if ext.GetTitle() != "Titel" || ext.GetDescription() != "Text" || ext.GetMatchedText() != srv.URL || ext.GetText() != msg.Text {
		t.Fatalf("got %v", ext)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(ext.GetJPEGThumbnail()))
	if err != nil || format != "jpeg" || cfg.Width != 160 || cfg.Height != 80 {
		t.Fatalf("thumbnail: %v %s %v", cfg, format, err)
	}

	msg.LinkPreviewOptions = &gotgbot.LinkPreviewOptions{IsDisabled: true}
	if m, _ := findPreviewLink(msg, msg.Text); m != "" {
		t.Fatal("disabled preview used")
	}
	if m, target := findPreviewLink(linkMsg("siehe example.com ok", "example.com"), "siehe example.com ok"); m != "example.com" || target != "https://example.com" {
		t.Fatal(m, target)
	}
}

func TestWantsLinkPreview(t *testing.T) {
	user := &gotgbot.Message{From: &gotgbot.User{}}
	bot := &gotgbot.Message{From: &gotgbot.User{IsBot: true}}
	inline := &gotgbot.Message{From: &gotgbot.User{}, ViaBot: &gotgbot.User{IsBot: true}}

	cfg := &state.Config{}
	cfg.SetDefaults()
	if !wantsLinkPreview(cfg, user) || !wantsLinkPreview(cfg, inline) || wantsLinkPreview(cfg, bot) {
		t.Fatal("wrong defaults")
	}
	cfg.Telegram.LinkPreviewsForBots = true
	if !wantsLinkPreview(cfg, bot) {
		t.Fatal("bot option ignored")
	}
	cfg.Telegram.SendLinkPreviews = false
	if wantsLinkPreview(cfg, user) || wantsLinkPreview(cfg, bot) {
		t.Fatal("previews not disabled")
	}
}
