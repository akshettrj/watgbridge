package utils

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"math"
	"net/http"
	"sync"
	"time"

	"watgbridge/database"
	"watgbridge/state"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.uber.org/zap"
)

const (
	avatarFallback     = "🧑"
	avatarSize         = 100
	avatarTimeout      = 15 * time.Second
	avatarRecheckAfter = 24 * time.Hour
	avatarRetryAfter   = 10 * time.Minute
)

var (
	avatarMu sync.Mutex

	premiumMu        sync.Mutex
	ownerHasPremium  bool
	premiumNextCheck time.Time
)

// TgAvatarsEnabled reports whether senders are shown with their profile picture.
// Custom emoji in a bot's messages require its owner to have Telegram Premium.
// A username bought on Fragment also allows them, but that is not checked.
func TgAvatarsEnabled() bool {
	cfg := state.State.Config
	if !cfg.Telegram.SenderAvatars {
		return false
	}

	premiumMu.Lock()
	defer premiumMu.Unlock()

	if time.Now().After(premiumNextCheck) {
		premiumNextCheck = time.Now().Add(avatarRetryAfter)
		owner, err := state.State.TelegramBot.GetChatMember(cfg.Telegram.TargetChatID, cfg.Telegram.OwnerID, nil)
		if err != nil {
			state.State.Logger.Warn("failed to check if the owner has Telegram Premium", zap.Error(err))
		} else {
			ownerHasPremium = owner.GetUser().IsPremium
		}
	}
	return ownerHasPremium
}

// TgAvatar returns HTML showing the WhatsApp profile picture of jid as a custom
// emoji, or a generic emoji if the picture is unset, hidden or unavailable.
func TgAvatar(jid waTypes.JID) string {
	if !TgAvatarsEnabled() {
		return avatarFallback + ":"
	}

	avatarMu.Lock()
	defer avatarMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), avatarTimeout)
	defer cancel()

	jid = jid.ToNonAD()
	id := jid
	if jid.Server == waTypes.HiddenUserServer {
		if pn, err := state.State.WhatsAppClient.Store.LIDs.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
			id = pn
		}
	}

	avatar, err := database.AvatarGet(id.String())
	if err == nil && time.Now().After(avatar.NextCheck) {
		avatar.NextCheck = time.Now().Add(avatarRecheckAfter)
		if err = refreshAvatar(ctx, &avatar, jid); err != nil {
			avatar.NextCheck = time.Now().Add(avatarRetryAfter)
		}
		err = errors.Join(err, database.AvatarSave(avatar))
	}
	if err != nil {
		state.State.Logger.Warn("failed to update avatar", zap.String("jid", jid.String()), zap.Error(err))
	}

	if avatar.EmojiID == "" {
		return avatarFallback
	}
	return fmt.Sprintf(`<tg-emoji emoji-id="%s">%s</tg-emoji>`, avatar.EmojiID, avatarFallback)
}

func refreshAvatar(ctx context.Context, avatar *database.Avatar, jid waTypes.JID) error {
	info, err := state.State.WhatsAppClient.GetProfilePictureInfo(ctx, jid,
		&whatsmeow.GetProfilePictureParams{ExistingID: avatar.PictureID})
	if errors.Is(err, whatsmeow.ErrProfilePictureNotSet) || errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized) {
		avatar.PictureID, avatar.EmojiID = "", ""
		return nil
	}
	if err != nil || info == nil {
		return err
	}

	picture, err := downloadAvatar(ctx, info.URL)
	if err != nil {
		return err
	}
	emojiID, err := uploadAvatar(state.State.TelegramBot, state.State.Config.Telegram.OwnerID, picture)
	if err != nil {
		return err
	}
	avatar.PictureID, avatar.EmojiID = info.ID, emojiID
	return nil
}

// downloadAvatar fetches a picture and returns it as a round PNG in the size
// Telegram requires for custom emoji.
func downloadAvatar(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("profile picture download returned %s", resp.Status)
	}
	src, _, err := image.Decode(resp.Body)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	err = png.Encode(&buf, roundAvatar(src))
	return buf.Bytes(), err
}

// roundAvatar scales a picture to avatarSize and crops it to a circle.
func roundAvatar(src image.Image) image.Image {
	const radius = avatarSize / 2.0
	bounds := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, avatarSize, avatarSize))

	for y := range avatarSize {
		for x := range avatarSize {
			left, right := x*bounds.Dx()/avatarSize, (x+1)*bounds.Dx()/avatarSize
			top, bottom := y*bounds.Dy()/avatarSize, (y+1)*bounds.Dy()/avatarSize

			var red, green, blue, count uint32
			for sy := top; sy < max(bottom, top+1); sy++ {
				for sx := left; sx < max(right, left+1); sx++ {
					r, g, b, _ := src.At(bounds.Min.X+sx, bounds.Min.Y+sy).RGBA()
					red, green, blue, count = red+r>>8, green+g>>8, blue+b>>8, count+1
				}
			}

			edgeDistance := radius - math.Hypot(float64(x)+0.5-radius, float64(y)+0.5-radius)
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(red / count), G: uint8(green / count), B: uint8(blue / count),
				A: uint8(255 * min(max(edgeDistance, 0), 1)),
			})
		}
	}
	return dst
}

// uploadAvatar adds the picture to the bot's emoji pack, creating the pack if
// needed, and returns the ID of the new custom emoji.
func uploadAvatar(bot *gotgbot.Bot, ownerID int64, picture []byte) (string, error) {
	// Anyone who knows the name of a pack can open it, so the name is derived
	// from the bot token to be unguessable.
	secret := sha256.Sum256([]byte("avatars:" + bot.Token))
	name := fmt.Sprintf("w%x_by_%s", secret[:12], bot.Username)

	sticker := gotgbot.InputSticker{
		Sticker:   gotgbot.InputFileByReader("avatar.png", bytes.NewReader(picture)),
		Format:    "static",
		EmojiList: []string{avatarFallback},
	}

	_, err := bot.GetStickerSet(name, nil)
	if err != nil {
		_, err = bot.CreateNewStickerSet(ownerID, name, "WhatsApp avatars", gotgbot.InputStickers{sticker},
			&gotgbot.CreateNewStickerSetOpts{StickerType: "custom_emoji"})
	} else {
		_, err = bot.AddStickerToSet(ownerID, name, sticker, nil)
	}
	if err != nil {
		return "", err
	}

	set, err := bot.GetStickerSet(name, nil)
	if err != nil {
		return "", err
	}
	return set.Stickers[len(set.Stickers)-1].CustomEmojiId, nil
}
