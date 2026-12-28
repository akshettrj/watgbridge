package whatsapp

import (
	"context"
	"strings"
	"testing"

	"watgbridge/database"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type fakeSecrets struct{ store.MsgSecretStore }

func (fakeSecrets) GetMessageSecret(_ context.Context, _, sender waTypes.JID, _ waTypes.MessageID) ([]byte, waTypes.JID, error) {
	return []byte(strings.Repeat("k", 32)), sender, nil
}

// Uses whatsmeow's real encryption, so hashes and keys are checked as well.
func TestPollVotesAreShownAsReplies(t *testing.T) {
	for _, anonymous := range []bool{false, true} {
		t.Run(map[bool]string{false: "named", true: "anonymous"}[anonymous], func(t *testing.T) {
			rec, newBC := setup(t)
			ctx := context.Background()
			pn, lid := waTypes.NewJID("49", waTypes.DefaultUserServer), waTypes.NewJID("7", waTypes.HiddenUserServer)
			cli := &whatsmeow.Client{Store: &store.Device{ID: &pn, LID: lid, MsgSecrets: fakeSecrets{}}}
			info := waTypes.MessageInfo{ID: "POLL", MessageSource: waTypes.MessageSource{
				Chat: waTypes.NewJID("1", waTypes.GroupServer), Sender: waTypes.NewJID("8", waTypes.HiddenUserServer), IsGroup: true,
			}}

			poll := &waE2E.PollCreationMessage{Name: proto.String("Essen?"), HideParticipantName: proto.Bool(anonymous),
				Options: []*waE2E.PollCreationMessage_Option{{OptionName: proto.String("Pizza")}, {OptionName: proto.String("Döner & Co")}}}
			newBC("POLL").handlePollMessage(&events.Message{Info: info, Message: &waE2E.Message{PollCreationMessageV3: poll}})

			vote := func(id string, options ...string) {
				msg, err := cli.BuildPollVote(ctx, &info, options)
				if err != nil {
					t.Fatal(err)
				}
				voteInfo := info
				voteInfo.ID, voteInfo.Sender = id, lid
				bc := newBC(id)
				bc.waClient, bc.bridgedText = cli, "Fenja\n"
				bc.handlePollVote(&events.Message{Info: voteInfo, Message: msg})
			}
			vote("V1", "Pizza", "Döner & Co")
			vote("V2", "Pizza")
			vote("V3")
			vote("V4", "Sushi")

			who := "Fenja\n"
			if anonymous {
				who = "<b>Someone</b>\n"
			}
			want := []string{who + "Voted for: Pizza, Döner &amp; Co", who + "Voted for: Pizza", who + "Withdrew their vote", who + "Voted for: <i>unknown option</i>"}
			rec.mu.Lock()
			got := rec.texts[1:]
			rec.mu.Unlock()
			if strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("got %q, want %q", got, want)
			}
			unread, _ := database.MsgIdGetUnread("1@g.us")
			if ids := unread["7@lid"]; len(ids) != 1 || ids[0] != "POLL" {
				t.Fatalf("votes would get read receipts: %v", unread)
			}

			info.ID = "OLDPOLL"
			vote("V5", "Pizza")
			if rec.count("sendMessage") != 5 {
				t.Fatal("vote in unknown poll was sent")
			}
		})
	}
}
