package whatsapp

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"

	"watgbridge/utils"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
)

// ============================================================
// WhatsApp Business catalog messages
// ============================================================

// handleProductMessage bridges a product card (or a link to a whole
// catalog) shared from a WhatsApp Business catalog.
func (bc *bridgeContext) handleProductMessage(v *events.Message) {
	productMsg := v.Message.GetProductMessage()
	image := productMsg.GetProduct().GetProductImage()
	if image == nil {
		image = productMsg.GetCatalog().GetCatalogImage()
	}

	var imageBytes []byte
	if image != nil && !bc.cfg.WhatsApp.SkipImages {
		imageBytes = image.GetJPEGThumbnail()
		tooBig := !bc.cfg.Telegram.SelfHostedAPI && image.GetFileLength() > utils.UploadSizeLimit
		if image.GetURL() != "" && !tooBig {
			if data, err := bc.waClient.Download(context.Background(), image); err == nil {
				imageBytes = data
			}
		}
	}

	bc.sendCatalogMessage(productText(productMsg), imageBytes)
}

// handleOrderMessage bridges a cart sent from a WhatsApp Business catalog.
// The message has the number of items and a thumbnail of the first one, but
// not the list of items. whatsmeow can ask for it with GetOrderDetails, but
// WhatsApp currently answers that with 501 feature-not-implemented.
func (bc *bridgeContext) handleOrderMessage(v *events.Message) {
	orderMsg := v.Message.GetOrderMessage()

	var imageBytes []byte
	if !bc.cfg.WhatsApp.SkipImages {
		imageBytes = orderMsg.GetThumbnail()
	}

	bc.sendCatalogMessage(orderText(orderMsg), imageBytes)
}

// sendCatalogMessage sends the text as a photo caption, or as a plain
// message if there is no image or Telegram rejects it. The image is only a
// preview, so it is always a photo, even with send_images_as_file.
func (bc *bridgeContext) sendCatalogMessage(text string, imageBytes []byte) {
	if len(imageBytes) > 0 {
		sentMsg, err := bc.tgBot.SendPhoto(bc.cfg.Telegram.TargetChatID,
			&gotgbot.FileReader{Data: bytes.NewReader(imageBytes)},
			&gotgbot.SendPhotoOpts{
				Caption:         bc.bridgedText + text,
				ReplyParameters: utils.TgMakeReplyParameters(bc.replyToMsgId, 0),
				MessageThreadId: bc.threadId,
			})
		if err == nil {
			bc.savePair(sentMsg)
			return
		}
	}
	bc.sendFallbackText(text)
}

// productText describes a product card in HTML. The parts are cut short to
// leave room for the header in a photo caption.
func productText(productMsg *waE2E.ProductMessage) string {
	product := productMsg.GetProduct()
	if product == nil {
		catalog := productMsg.GetCatalog()
		return "🏷 <b>Catalog</b>" +
			catalogLine("", catalog.GetTitle(), 200) +
			catalogLine("", catalog.GetDescription(), 300) +
			catalogLine("", productMsg.GetBody(), 200)
	}

	price := formatAmount1000(product.GetPriceAmount1000(), product.GetCurrencyCode())
	if sale := formatAmount1000(product.GetSalePriceAmount1000(), product.GetCurrencyCode()); sale != "" {
		if price != "" {
			sale += " (was " + price + ")"
		}
		price = sale
	}

	// A shortened link would be broken, so leave out long ones.
	url := product.GetURL()
	if len(url) > 300 {
		url = ""
	}

	return "🏷 <b>Product</b>" +
		catalogLine("", product.GetTitle(), 150) +
		catalogLine("Price: ", price, 60) +
		catalogLine("", product.GetDescription(), 200) +
		catalogLine("", url, 300) +
		catalogLine("", productMsg.GetBody(), 100)
}

// orderText describes a cart in HTML.
func orderText(orderMsg *waE2E.OrderMessage) string {
	text := "🛒 <b>Catalog order</b>"
	if count := orderMsg.GetItemCount(); count == 1 {
		text += "\n1 item"
	} else if count > 1 {
		text += fmt.Sprintf("\n%d items", count)
	}
	return text +
		catalogLine("Total: ", formatAmount1000(orderMsg.GetTotalAmount1000(), orderMsg.GetTotalCurrencyCode()), 100) +
		catalogLine("", orderMsg.GetMessage(), 500) +
		"\n<i>Open the message in WhatsApp to see the items</i>"
}

// quotedProductText names the product a message is about. Messages started
// from a product page quote a product card that was never sent to the chat,
// so there is no Telegram message to reply to.
func quotedProductText(contextInfo *waE2E.ContextInfo) string {
	title := contextInfo.GetQuotedMessage().GetProductMessage().GetProduct().GetTitle()
	return strings.TrimPrefix(catalogLine("🏷: ", title, 60), "\n")
}

// catalogLine returns the value on a line of its own, or nothing if it is
// empty.
func catalogLine(label, value string, maxLength int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if len([]rune(value)) > maxLength {
		value = utils.SubString(value, 0, maxLength) + "..."
	}
	return "\n" + label + html.EscapeString(value)
}

// formatAmount1000 formats a WhatsApp price, which is stored multiplied by
// 1000. A missing price gives an empty string.
func formatAmount1000(amount int64, currency string) string {
	if amount <= 0 {
		return ""
	}
	return strings.TrimSpace(strconv.FormatFloat(float64(amount)/1000, 'f', -1, 64) + " " + currency)
}
