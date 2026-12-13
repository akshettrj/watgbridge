package database

import (
	"context"
	"sync"
)

// Telegram updates are handled concurrently, so a message can be processed
// before the message it refers to (a reply, an edit) has finished bridging and
// had its pair saved. A bot answering a command within milliseconds is the
// usual case. The helpers here let such a handler wait for the pair instead of
// failing right away.

type tgMsgKey struct {
	chatId int64
	msgId  int64
}

type pairWaiters struct {
	mu      sync.Mutex
	waiters map[tgMsgKey]map[chan struct{}]struct{}
}

var msgPairWaiters = &pairWaiters{
	waiters: make(map[tgMsgKey]map[chan struct{}]struct{}),
}

// subscribe returns a channel that is closed once a pair for key is saved, and
// a function that unsubscribes it. The unsubscribe function is safe to call
// after the channel was closed.
func (p *pairWaiters) subscribe(key tgMsgKey) (<-chan struct{}, func()) {
	ch := make(chan struct{})

	p.mu.Lock()
	if p.waiters[key] == nil {
		p.waiters[key] = make(map[chan struct{}]struct{})
	}
	p.waiters[key][ch] = struct{}{}
	p.mu.Unlock()

	return ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if set, ok := p.waiters[key]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(p.waiters, key)
			}
		}
	}
}

// notify wakes every waiter subscribed to key.
func (p *pairWaiters) notify(key tgMsgKey) {
	p.mu.Lock()
	set := p.waiters[key]
	delete(p.waiters, key)
	p.mu.Unlock()

	for ch := range set {
		close(ch)
	}
}

type msgPairLookup func() (msgId, participantId, chatId string, err error)

// waitForPair runs lookup and, while it finds nothing, waits for a pair of the
// given Telegram message to be saved, until ctx is done. It subscribes before
// the first lookup so a pair saved in between is not missed.
func waitForPair(ctx context.Context, tgChatId, tgMsgId int64, lookup msgPairLookup) (string, string, string, error) {
	key := tgMsgKey{chatId: tgChatId, msgId: tgMsgId}

	for {
		saved, unsubscribe := msgPairWaiters.subscribe(key)

		msgId, participantId, chatId, err := lookup()
		if err != nil || msgId != "" {
			unsubscribe()
			return msgId, participantId, chatId, err
		}

		select {
		case <-saved:
			// A pair was saved for this message: look it up again.
		case <-ctx.Done():
			unsubscribe()
			return "", "", "", nil
		}
	}
}

// MsgIdWaitWaFromTg is MsgIdGetWaFromTg, but if no pair is stored yet it waits
// for one to be saved until ctx is done. It returns an empty msgId if none was.
func MsgIdWaitWaFromTg(ctx context.Context, tgChatId, tgMsgId, tgThreadId int64) (msgId, participantId, chatId string, err error) {
	return waitForPair(ctx, tgChatId, tgMsgId, func() (string, string, string, error) {
		return MsgIdGetWaFromTg(tgChatId, tgMsgId, tgThreadId)
	})
}
