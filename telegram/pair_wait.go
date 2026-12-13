package telegram

import (
	"context"
	"time"
)

const (
	// tgPairWaitTimeout is how long a reply or an edit waits for the message it
	// refers to to finish bridging to WhatsApp.
	tgPairWaitTimeout = 30 * time.Second
	// tgPairWaitMaxAge is how old a referred-to message can be and still be in
	// the middle of bridging. Older messages are looked up without waiting.
	tgPairWaitMaxAge = 2 * time.Minute
)

// pairWaitContext returns the context to wait in for the WhatsApp pair of a
// Telegram message sent at msgDate (Unix seconds). It is already done for old
// messages, so a lookup for them returns at once.
func pairWaitContext(msgDate int64) (context.Context, context.CancelFunc) {
	timeout := tgPairWaitTimeout
	if time.Since(time.Unix(msgDate, 0)) > tgPairWaitMaxAge {
		timeout = 0
	}
	return context.WithTimeout(context.Background(), timeout)
}
