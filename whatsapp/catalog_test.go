package whatsapp

import (
	"errors"
	"strings"
	"testing"

	"watgbridge/state"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func testProduct() *waE2E.ProductMessage {
	return &waE2E.ProductMessage{Product: &waE2E.ProductMessage_ProductSnapshot{
		Title:           proto.String("Pens & <paper>"),
		CurrencyCode:    proto.String("EUR"),
		PriceAmount1000: proto.Int64(12500),
		URL:             proto.String("https://example.com/p/1"),
	}}
}

func newTestBridgeContext(t *testing.T, client *fakeBotClient) *bridgeContext {
	t.Helper()
	// An empty result keeps savePair away from the database.
	client.result = `{}`
	return &bridgeContext{cfg: &state.Config{}, tgBot: newTestBot(t, client), bridgedText: "header\n"}
}

func TestProductText(t *testing.T) {
	product := testProduct()
	want := "🏷 <b>Product</b>\nPens &amp; &lt;paper&gt;\nPrice: 12.5 EUR\nhttps://example.com/p/1"
	if got := productText(product); got != want {
		t.Errorf("unexpected text : %q", got)
	}

	product.Product.SalePriceAmount1000 = proto.Int64(10000)
	if got := productText(product); !strings.Contains(got, "Price: 10 EUR (was 12.5 EUR)") {
		t.Errorf("expected the sale price, got : %q", got)
	}

	product.Product.PriceAmount1000 = nil
	if got := productText(product); !strings.Contains(got, "\nPrice: 10 EUR\n") {
		t.Errorf("expected only the sale price, got : %q", got)
	}

	long := strings.Repeat("ن", 2000)
	product.Product.Title, product.Product.Description, product.Body = &long, &long, &long
	product.Product.URL = proto.String("https://example.com/" + strings.Repeat("a", 280))
	if got := len([]rune(productText(product))); got > 900 {
		t.Errorf("expected room for the header in a caption, got %d characters", got)
	}
	product.Product.URL = proto.String("https://example.com/" + strings.Repeat("a", 281))
	if got := productText(product); strings.Contains(got, "example.com") {
		t.Errorf("expected a long link to be left out, got : %q", got)
	}

	catalog := &waE2E.ProductMessage{Catalog: &waE2E.ProductMessage_CatalogSnapshot{Title: proto.String("Shop")}}
	if got := productText(catalog); got != "🏷 <b>Catalog</b>\nShop" {
		t.Errorf("unexpected catalog text : %q", got)
	}
}

func TestOrderText(t *testing.T) {
	order := &waE2E.OrderMessage{ItemCount: proto.Int32(1)}
	if got := orderText(order); got != "🛒 <b>Catalog order</b>\n1 item\n<i>Open the message in WhatsApp to see the items</i>" {
		t.Errorf("unexpected text : %q", got)
	}

	order = &waE2E.OrderMessage{ItemCount: proto.Int32(3), TotalAmount1000: proto.Int64(99990), TotalCurrencyCode: proto.String("USD"), Message: proto.String("gift wrap")}
	for _, part := range []string{"\n3 items", "\nTotal: 99.99 USD", "\ngift wrap"} {
		if got := orderText(order); !strings.Contains(got, part) {
			t.Errorf("expected %q in %q", part, got)
		}
	}
}

func TestQuotedProductText(t *testing.T) {
	quoted := &waE2E.ContextInfo{QuotedMessage: &waE2E.Message{ProductMessage: testProduct()}}
	if got := quotedProductText(quoted); got != "🏷: Pens &amp; &lt;paper&gt;" {
		t.Errorf("unexpected text : %q", got)
	}
	if got := quotedProductText(&waE2E.ContextInfo{QuotedMessage: &waE2E.Message{Conversation: proto.String("hi")}}); got != "" {
		t.Errorf("expected nothing for a normal quote, got : %q", got)
	}
}

func TestCatalogMessagesAreSent(t *testing.T) {
	order := &events.Message{Message: &waE2E.Message{OrderMessage: &waE2E.OrderMessage{ItemCount: proto.Int32(1), Thumbnail: []byte{1}}}}

	client := &fakeBotClient{}
	newTestBridgeContext(t, client).handleOrderMessage(order)
	if len(client.methods) != 1 || client.methods[0] != "sendPhoto" {
		t.Fatalf("expected a photo, got : %v", client.methods)
	}
	if caption, _ := client.params["caption"].(string); !strings.HasPrefix(caption, "header\n🛒") {
		t.Errorf("unexpected caption : %q", caption)
	}

	// Without an image only the text is sent.
	client = &fakeBotClient{}
	product := &events.Message{Message: &waE2E.Message{ProductMessage: testProduct()}}
	newTestBridgeContext(t, client).handleProductMessage(product)
	if len(client.methods) != 1 || client.methods[0] != "sendMessage" {
		t.Errorf("expected a text message, got : %v", client.methods)
	}

	// The thumbnail is used if there is nothing to download.
	client = &fakeBotClient{}
	product.Message.ProductMessage.Product.ProductImage = &waE2E.ImageMessage{JPEGThumbnail: []byte{1}}
	newTestBridgeContext(t, client).handleProductMessage(product)
	if len(client.methods) != 1 || client.methods[0] != "sendPhoto" {
		t.Errorf("expected a photo, got : %v", client.methods)
	}

	// skip_images also applies here.
	client = &fakeBotClient{}
	bc := newTestBridgeContext(t, client)
	bc.cfg.WhatsApp.SkipImages = true
	bc.handleOrderMessage(order)
	bc.handleProductMessage(product)
	if len(client.methods) != 2 || client.methods[0] != "sendMessage" || client.methods[1] != "sendMessage" {
		t.Errorf("expected text messages with skip_images, got : %v", client.methods)
	}

	// A rejected photo falls back to text.
	client = &fakeBotClient{err: errors.New("telegram : 400 bad photo")}
	newTestBridgeContext(t, client).handleOrderMessage(order)
	if len(client.methods) != 2 || client.methods[1] != "sendMessage" {
		t.Errorf("expected a text fallback, got : %v", client.methods)
	}
}

func TestCatalogContextInfo(t *testing.T) {
	ci := &waE2E.ContextInfo{StanzaID: proto.String("id")}
	for _, msg := range []*waE2E.Message{{ProductMessage: &waE2E.ProductMessage{ContextInfo: ci}}, {OrderMessage: &waE2E.OrderMessage{ContextInfo: ci}}} {
		if getContextInfo(msg) != ci {
			t.Errorf("context info not found in %v", msg)
		}
	}
}
