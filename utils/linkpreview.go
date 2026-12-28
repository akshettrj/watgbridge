package utils

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	_ "github.com/watgbridge/webp"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

const (
	linkPreviewTimeout  = 8 * time.Second
	linkPreviewMaxHTML  = 2 << 20
	linkPreviewMaxImage = 8 << 20
	linkPreviewMaxPixel = 40_000_000
)

type linkPreview struct {
	Title, Description, ImageURL string
}

// linkPreviewClient refuses to connect to anything but public addresses, so a
// link or redirect cannot reach services on the bridge's own network.
var linkPreviewClient = &http.Client{
	Transport: &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				addr, err := netip.ParseAddrPort(address)
				if err != nil {
					return err
				}
				if !isPublicAddr(addr.Addr()) {
					return errors.New("refusing to fetch link preview from non-public address")
				}
				return nil
			},
		}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	},
}

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT, also used by Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2002::/16"),
}

func isPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return addr.IsGlobalUnicast() && !addr.IsPrivate()
}

// wantsLinkPreview reports whether links in the message should get a preview.
// Messages a user sent through an inline bot count as sent by the user.
func wantsLinkPreview(cfg *state.Config, msg *gotgbot.Message) bool {
	if !cfg.Telegram.SendLinkPreviews {
		return false
	}
	return msg.From == nil || !msg.From.IsBot || cfg.Telegram.LinkPreviewsForBots
}

// findPreviewLink returns the first link in the message as written there, and
// the URL to fetch for it. The former must occur in text.
func findPreviewLink(msg *gotgbot.Message, text string) (matched, target string) {
	if msg.LinkPreviewOptions != nil && msg.LinkPreviewOptions.IsDisabled {
		return "", ""
	}
	for _, entity := range msg.ParseEntities() {
		switch entity.Type {
		case "url":
			matched = entity.Text
		case "text_link":
			matched = entity.Url
		default:
			continue
		}
		if !strings.Contains(text, matched) {
			continue
		}
		target = matched
		if !strings.Contains(target, "://") {
			target = "https://" + target
		}
		if u, err := url.Parse(target); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			return matched, target
		}
	}
	return "", ""
}

func fetchForPreview(ctx context.Context, target, accept string, limit int64) ([]byte, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, err
	}
	// Many sites only serve preview metadata to known preview fetchers
	req.Header.Set("User-Agent", "WhatsApp/2")
	req.Header.Set("Accept", accept)
	resp, err := linkPreviewClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("unexpected status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return body, resp, err
}

var (
	metaTagRegex   = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	metaAttrRegex  = regexp.MustCompile(`(?is)([a-z:_-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	titleTagRegex  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	spacesRegex    = regexp.MustCompile(`\s+`)
	previewTagKeys = []string{"property", "name"}
)

func parseLinkPreview(page []byte, base *url.URL) linkPreview {
	text := strings.ToValidUTF8(string(page), "")
	clean := func(s string) string {
		return strings.TrimSpace(spacesRegex.ReplaceAllString(html.UnescapeString(s), " "))
	}

	meta := map[string]string{}
	for _, tag := range metaTagRegex.FindAllString(text, -1) {
		attrs := map[string]string{}
		for _, m := range metaAttrRegex.FindAllStringSubmatch(tag, -1) {
			attrs[strings.ToLower(m[1])] = m[2] + m[3] + m[4]
		}
		for _, key := range previewTagKeys {
			name := strings.ToLower(attrs[key])
			if value := clean(attrs["content"]); name != "" && value != "" && meta[name] == "" {
				meta[name] = value
			}
		}
	}
	first := func(names ...string) string {
		for _, name := range names {
			if meta[name] != "" {
				return meta[name]
			}
		}
		return ""
	}

	preview := linkPreview{
		Title:       first("og:title", "twitter:title"),
		Description: first("og:description", "twitter:description", "description"),
	}
	if preview.Title == "" {
		if m := titleTagRegex.FindStringSubmatch(text); m != nil {
			preview.Title = clean(m[1])
		}
	}
	if img := first("og:image:secure_url", "og:image", "og:image:url", "twitter:image"); img != "" {
		if ref, err := base.Parse(img); err == nil {
			preview.ImageURL = ref.String()
		}
	}
	return preview
}

// scaleToJPEG shrinks an image to fit into size×size, averaging source pixels,
// and flattens transparency onto white.
func scaleToJPEG(src image.Image, size, quality int) ([]byte, int, int, error) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, errors.New("empty image")
	}
	if longest := max(w, h); longest > size {
		w, h = max(1, w*size/longest), max(1, h*size/longest)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := b.Min.Y+y*b.Dy()/h, b.Min.Y+(y+1)*b.Dy()/h
		for x := range w {
			x0, x1 := b.Min.X+x*b.Dx()/w, b.Min.X+(x+1)*b.Dx()/w
			var r, g, bl, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					pr, pg, pb, pa := src.At(sx, sy).RGBA()
					white := uint64(0xffff - pa)
					r, g, bl, n = r+uint64(pr)+white, g+uint64(pg)+white, bl+uint64(pb)+white, n+1
				}
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(r / n >> 8), uint8(g / n >> 8), uint8(bl / n >> 8), 255})
		}
	}
	var out bytes.Buffer
	err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality})
	return out.Bytes(), w, h, err
}

func decodePreviewImage(data []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width*cfg.Height > linkPreviewMaxPixel {
		return nil, errors.New("image too large")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// WaAddLinkPreview adds a preview of the first link in the Telegram message to
// extMsg. It reports whether it did; on failure extMsg is left as it was.
func WaAddLinkPreview(ctx context.Context, waClient *whatsmeow.Client, msg *gotgbot.Message, extMsg *waE2E.ExtendedTextMessage) bool {
	logger := state.State.Logger
	matched, target := findPreviewLink(msg, extMsg.GetText())
	if matched == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, linkPreviewTimeout)
	defer cancel()

	page, resp, err := fetchForPreview(ctx, target, "text/html,application/xhtml+xml", linkPreviewMaxHTML)
	if err != nil {
		logger.Info("could not fetch link preview", zap.String("url", target), zap.Error(err))
		return false
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "html") {
		return false
	}
	preview := parseLinkPreview(page, resp.Request.URL)
	if preview.Title == "" {
		return false
	}

	extMsg.MatchedText = proto.String(matched)
	extMsg.Title = proto.String(SubString(preview.Title, 0, 300))
	if preview.Description != "" {
		extMsg.Description = proto.String(SubString(preview.Description, 0, 600))
	}
	extMsg.PreviewType = waE2E.ExtendedTextMessage_NONE.Enum()

	if preview.ImageURL != "" {
		if err := addPreviewImage(ctx, waClient, preview.ImageURL, extMsg); err != nil {
			logger.Info("link preview has no image", zap.String("url", preview.ImageURL), zap.Error(err))
		}
	}
	return true
}

func addPreviewImage(ctx context.Context, waClient *whatsmeow.Client, imageURL string, extMsg *waE2E.ExtendedTextMessage) error {
	data, _, err := fetchForPreview(ctx, imageURL, "image/jpeg,image/png,image/webp,image/gif", linkPreviewMaxImage)
	if err != nil {
		return err
	}
	img, err := decodePreviewImage(data)
	if err != nil {
		return err
	}
	small, _, _, err := scaleToJPEG(img, 160, 70)
	if err != nil {
		return err
	}
	extMsg.JPEGThumbnail = small

	large, w, h, err := scaleToJPEG(img, 1200, 80)
	if err != nil {
		return err
	}
	uploaded, err := waClient.Upload(ctx, large, whatsmeow.MediaLinkThumbnail)
	if err != nil {
		return err // the small embedded thumbnail still works
	}
	extMsg.ThumbnailDirectPath = proto.String(uploaded.DirectPath)
	extMsg.ThumbnailSHA256 = uploaded.FileSHA256
	extMsg.ThumbnailEncSHA256 = uploaded.FileEncSHA256
	extMsg.MediaKey = uploaded.MediaKey
	extMsg.MediaKeyTimestamp = proto.Int64(time.Now().Unix())
	extMsg.ThumbnailWidth = proto.Uint32(uint32(w))
	extMsg.ThumbnailHeight = proto.Uint32(uint32(h))
	return nil
}
