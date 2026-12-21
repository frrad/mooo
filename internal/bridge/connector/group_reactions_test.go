package connector

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/frrad/mooo/internal/protocol/chatmeta"
	"github.com/frrad/mooo/internal/protocol/events"
	"github.com/frrad/mooo/internal/protocol/reactions"
)

func TestReactionResyncSkipsBusinessChannel(t *testing.T) {
	kc, portal, _, _ := newFrameworkReactionFixture(t, &recordingIntent{})
	backend := &fakeKakao{chatInfo: chatmeta.ChatInfoResponse{ChatData: chatmeta.ChatData{ChatID: testChatID, Type: "PlusChat"}}}
	kc.client = backend
	_ = openReactionView(kc, portal)
	if len(backend.reactionCursors) != 0 {
		t.Fatalf("business channel requested reaction metadata: %v", backend.reactionCursors)
	}
}

// Android's quick reactions arrive as mini items labelled in Korean. Matrix
// receives the same emoji the outbound legacy table uses, while the stored
// identity stays the mini item.
func TestObservedQuickReactionMiniItemsUseEmoji(t *testing.T) {
	raw, err := os.ReadFile("../../../research/fixtures/reactions/observed-android-quick-reactions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Quick []struct {
			ItemID  string `json:"item_id"`
			LabelKO string `json:"label_ko"`
			Emoji   string `json:"emoji"`
		} `json:"quick_reactions"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Quick) != 6 {
		t.Fatalf("fixture: %v", err)
	}
	change := events.ReactionChanged{MetadataType: 2, ChatID: testChatID, LogID: 300, Revision: 1}
	var details reactions.DetailsResponse
	for i, q := range fixture.Quick {
		change.Items = append(change.Items, events.ReactionItem{Kind: 2, ID: q.ItemID, Count: 1, Alt: map[string]string{"ko": q.LabelKO}})
		details.Details = append(details.Details, reactions.Detail{Kind: 2, ReactionID: q.ItemID, UserIDs: []int64{testOtherID + int64(i)}})
	}
	users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
	if err := addMiniReactionUsers(users, details, change, testSelfID, makeUserLoginID(testSelfID)); err != nil {
		t.Fatal(err)
	}
	for i, q := range fixture.Quick {
		user := users[makeUserID(testOtherID+int64(i))]
		if user == nil || len(user.Reactions) != 1 {
			t.Fatalf("%s: user reactions %+v", q.ItemID, user)
		}
		got := user.Reactions[0]
		if got.Emoji != q.Emoji || got.EmojiID != networkid.EmojiID("kakao:mini:"+q.ItemID) {
			t.Fatalf("%s: emoji=%q id=%q, want %q", q.ItemID, got.Emoji, got.EmojiID, q.Emoji)
		}
	}
}

func TestMiniReactionLaughCryLabelUsesEmoji(t *testing.T) {
	// Synthetic metadata: the screenshots establish the display association,
	// but do not establish an item ID or which metadata field supplied it.
	for _, source := range []string{"ko", "en", "title"} {
		t.Run(source, func(t *testing.T) {
			item := events.ReactionItem{Kind: 2, ID: "synthetic-laugh-cry", Count: 1}
			detail := reactions.Detail{Kind: 2, ReactionID: item.ID, UserIDs: []int64{testOtherID}}
			if source == "title" {
				detail.ItemMeta = &reactions.ItemMeta{Title: "웃픔"}
			} else {
				item.Alt = map[string]string{source: "웃픔"}
			}
			users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
			err := addMiniReactionUsers(users, reactions.DetailsResponse{Details: []reactions.Detail{detail}}, events.ReactionChanged{Items: []events.ReactionItem{item}}, testSelfID, makeUserLoginID(testSelfID))
			if err != nil {
				t.Fatal(err)
			}
			got := users[makeUserID(testOtherID)].Reactions[0]
			if got.Emoji != "😂" || got.EmojiID != "kakao:mini:synthetic-laugh-cry" {
				t.Fatalf("reaction = %+v, want 😂 with original mini identity", got)
			}
		})
	}
	if _, ok := reactionForEmoji("😂"); ok {
		t.Fatal("display approximation must not enable an outbound legacy selection")
	}
}

func TestObservedMiniReactionItemsUseEmoji(t *testing.T) {
	for _, tc := range []struct {
		itemID string
		label  string
		emoji  string
	}{
		{itemID: "1200282_025", label: "웃음", emoji: "😆"},
		{itemID: "1200509_028", label: "손하트", emoji: "🫶"},
	} {
		t.Run(tc.itemID, func(t *testing.T) {
			change := events.ReactionChanged{Items: []events.ReactionItem{
				{Kind: 2, ID: tc.itemID, Count: 1, Alt: map[string]string{"ko": tc.label}},
			}}
			details := reactions.DetailsResponse{Details: []reactions.Detail{
				{Kind: 2, ReactionID: tc.itemID, UserIDs: []int64{testOtherID}},
			}}
			users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
			if err := addMiniReactionUsers(users, details, change, testSelfID, makeUserLoginID(testSelfID)); err != nil {
				t.Fatal(err)
			}
			user := users[makeUserID(testOtherID)]
			if user == nil || len(user.Reactions) != 1 {
				t.Fatalf("user reactions = %+v, want one reaction", user)
			}
			wantID := networkid.EmojiID("kakao:mini:" + tc.itemID)
			if got := user.Reactions[0]; got.Emoji != tc.emoji || got.EmojiID != wantID {
				t.Fatalf("reaction = %+v, want emoji %q and ID %q", got, tc.emoji, wantID)
			}
		})
	}
}

func TestObservedBasicReactionPickerItemsUseEmoji(t *testing.T) {
	raw, err := os.ReadFile("../../../research/fixtures/reactions/observed-basic-reaction-picker.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Basic []struct {
			ItemID  string `json:"item_id"`
			LabelKO string `json:"label_ko"`
			Emoji   string `json:"emoji"`
		} `json:"basic_reactions"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Basic) != 114 {
		t.Fatalf("fixture: err=%v len=%d", err, len(fixture.Basic))
	}
	change := events.ReactionChanged{MetadataType: 2, ChatID: testChatID, LogID: 301, Revision: 1}
	var details reactions.DetailsResponse
	for i, item := range fixture.Basic {
		change.Items = append(change.Items, events.ReactionItem{Kind: 2, ID: item.ItemID, Count: 1, Alt: map[string]string{"ko": item.LabelKO}})
		details.Details = append(details.Details, reactions.Detail{Kind: 2, ReactionID: item.ItemID, UserIDs: []int64{testOtherID + int64(i)}})
	}
	users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
	if err := addMiniReactionUsers(users, details, change, testSelfID, makeUserLoginID(testSelfID)); err != nil {
		t.Fatal(err)
	}
	for i, item := range fixture.Basic {
		user := users[makeUserID(testOtherID+int64(i))]
		if user == nil || len(user.Reactions) != 1 {
			t.Fatalf("%s: user reactions %+v", item.ItemID, user)
		}
		got := user.Reactions[0]
		if got.Emoji != item.Emoji || got.EmojiID != networkid.EmojiID("kakao:mini:"+item.ItemID) {
			t.Fatalf("%s (%s): emoji=%q id=%q, want %q", item.ItemID, item.LabelKO, got.Emoji, got.EmojiID, item.Emoji)
		}
	}
}

func TestMiniReactionLabelFallbackAndItemPrecedence(t *testing.T) {
	for label, want := range miniReactionLabelEmoji {
		t.Run("fallback/"+label, func(t *testing.T) {
			itemID := "9999999_001"
			change := events.ReactionChanged{Items: []events.ReactionItem{
				{Kind: 2, ID: itemID, Count: 1, Alt: map[string]string{"ko": label}},
			}}
			details := reactions.DetailsResponse{Details: []reactions.Detail{
				{Kind: 2, ReactionID: itemID, UserIDs: []int64{testOtherID}},
			}}
			users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
			if err := addMiniReactionUsers(users, details, change, testSelfID, makeUserLoginID(testSelfID)); err != nil {
				t.Fatal(err)
			}
			got := users[makeUserID(testOtherID)].Reactions[0]
			if got.Emoji != want || got.EmojiID != networkid.EmojiID("kakao:mini:"+itemID) {
				t.Fatalf("label %q: got %+v, want %q", label, got, want)
			}
		})
	}
	// Item-ID mappings must take precedence over generic Korean labels.
	for _, tc := range []struct {
		itemID string
		label  string
		want   string
	}{
		{itemID: "1200509_014", label: "슬픔", want: "😭"},
		{itemID: "1200509_035", label: "사랑", want: "💔"},
	} {
		t.Run("precedence/"+tc.itemID, func(t *testing.T) {
			change := events.ReactionChanged{Items: []events.ReactionItem{
				{Kind: 2, ID: tc.itemID, Count: 1, Alt: map[string]string{"ko": tc.label}},
			}}
			details := reactions.DetailsResponse{Details: []reactions.Detail{
				{Kind: 2, ReactionID: tc.itemID, UserIDs: []int64{testOtherID}},
			}}
			users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
			if err := addMiniReactionUsers(users, details, change, testSelfID, makeUserLoginID(testSelfID)); err != nil {
				t.Fatal(err)
			}
			got := users[makeUserID(testOtherID)].Reactions[0]
			if got.Emoji != tc.want {
				t.Fatalf("%s (%s): got %q, want %q", tc.itemID, tc.label, got.Emoji, tc.want)
			}
		})
	}
}

func TestMiniReactionThumbsUpLabelUsesEmoji(t *testing.T) {
	// Item 1200281_009 was observed with Matrix label "엄지척"; the logs do
	// not record which metadata field supplied the label.
	for _, source := range []string{"ko", "en", "title"} {
		t.Run(source, func(t *testing.T) {
			item := events.ReactionItem{Kind: 2, ID: "1200281_009", Count: 1}
			detail := reactions.Detail{Kind: 2, ReactionID: item.ID, UserIDs: []int64{testOtherID}}
			if source == "title" {
				detail.ItemMeta = &reactions.ItemMeta{Title: "엄지척"}
			} else {
				item.Alt = map[string]string{source: "엄지척"}
			}
			users := map[networkid.UserID]*bridgev2.ReactionSyncUser{}
			err := addMiniReactionUsers(users, reactions.DetailsResponse{Details: []reactions.Detail{detail}}, events.ReactionChanged{Items: []events.ReactionItem{item}}, testSelfID, makeUserLoginID(testSelfID))
			if err != nil {
				t.Fatal(err)
			}
			got := users[makeUserID(testOtherID)].Reactions[0]
			if got.Emoji != "👍" || got.EmojiID != "kakao:mini:1200281_009" {
				t.Fatalf("reaction = %+v, want 👍 with original mini identity", got)
			}
		})
	}
}

// Kakao keeps one legacy selection per user, but mini items are separate. A
// Matrix reaction replaces only the sender's previous legacy reaction; the
// same account's mini reaction (for example added on the phone) stays.
func TestOutboundLegacyReactionKeepsSendersMiniReaction(t *testing.T) {
	ctx := context.Background()
	intent := &recordingIntent{}
	kc, portal, login, old := newFrameworkReactionFixture(t, intent)
	if err := kc.login.Bridge.DB.Reaction.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	old.SenderID = makeUserID(testSelfID)
	old.SenderMXID = intent.GetMXID()
	if err := kc.login.Bridge.DB.Reaction.Upsert(ctx, old); err != nil {
		t.Fatal(err)
	}
	mini := *old
	mini.EmojiID = "kakao:mini:1200509_002"
	mini.Emoji = "😮"
	mini.MXID = "$mini"
	if err := kc.login.Bridge.DB.Reaction.Upsert(ctx, &mini); err != nil {
		t.Fatal(err)
	}
	backend := &reactionTestBackend{fakeKakao: &fakeKakao{}, members: reactions.MembersResponse{
		Revision: 2,
		Members:  map[reactions.Type][]int64{reactions.Heart: {testSelfID}},
		Fields:   map[string]json.RawMessage{"1": []byte(`[1000]`)},
	}}
	kc.client = backend
	login.Client = kc
	login.UserMXID = intent.GetMXID()
	evt := &event.Event{Sender: login.UserMXID, Content: event.Content{Parsed: &event.ReactionEventContent{RelatesTo: event.RelatesTo{Type: event.RelAnnotation, EventID: "$event", Key: "👍"}}}}
	result := (*bridgev2.PortalInternals)(portal).HandleMatrixReaction(ctx, login, evt)
	if !result.Success {
		t.Fatalf("framework outbound reaction failed: %+v", result)
	}
	if len(backend.requests) != 1 || backend.requests[0].Type != reactions.Like {
		t.Fatalf("Kakao mutations = %#v, want one Like", backend.requests)
	}
	if got := intent.sentCount(event.EventRedaction); got != 1 {
		t.Fatalf("Matrix redactions = %d, want only the replaced legacy reaction", got)
	}
	miniRow, err := kc.login.Bridge.DB.Reaction.GetByIDWithoutMessagePart(ctx, kc.login.ID, old.MessageID, mini.SenderID, mini.EmojiID)
	if err != nil || miniRow == nil {
		t.Fatalf("mini reaction was removed by a legacy reaction: row=%#v err=%v", miniRow, err)
	}
	oldRow, err := kc.login.Bridge.DB.Reaction.GetByIDWithoutMessagePart(ctx, kc.login.ID, old.MessageID, old.SenderID, old.EmojiID)
	if err != nil || oldRow != nil {
		t.Fatalf("replaced legacy reaction row kept: row=%#v err=%v", oldRow, err)
	}
	newRow, err := kc.login.Bridge.DB.Reaction.GetByIDWithoutMessagePart(ctx, kc.login.ID, old.MessageID, makeUserID(testSelfID), "kakao:legacy:2")
	if err != nil || newRow == nil {
		t.Fatalf("new legacy reaction missing: row=%#v err=%v", newRow, err)
	}
}

func syncedMeta(t *testing.T, logID, revision int64, content string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"chatId": testChatID, "logId": logID, "type": 1, "revision": revision, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Reaction changes made while the bridge was offline are recovered on the
// next explicit viewing episode from the server's metadata resync, starting at the oldest
// bridged message, and the per-chat cursor advances only after the page is
// applied. Metas for unbridged messages are skipped.
func TestDemandResyncsReactionsChangedWhileOffline(t *testing.T) {
	ctx := context.Background()
	intent := &recordingIntent{}
	kc, portal, login, old := newFrameworkReactionFixture(t, intent)
	if err := kc.login.Bridge.DB.Reaction.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	backend := &reactionTestBackend{fakeKakao: reactionViewingBackend(), members: reactions.MembersResponse{
		Revision: 500,
		Members:  map[reactions.Type][]int64{reactions.Like: {testOtherID}},
		Fields:   map[string]json.RawMessage{"2": []byte(`[2000]`)},
	}}
	backend.reactionPages = []reactions.SyncMetaPage{{Items: []json.RawMessage{
		syncedMeta(t, 99, 500, `{"2":1}`),
		syncedMeta(t, 1234, 501, `{"1":1}`), // not bridged: skipped
	}, Last: true}}
	kc.client = backend
	login.Client = kc
	kc.queue = func(evt bridgev2.RemoteEvent) bridgev2.EventHandlingResult {
		return (*bridgev2.PortalInternals)(portal).HandleRemoteEvent(ctx, login, evt.GetType(), evt)
	}
	if requested, err := kc.syncRoomReactions(ctx, portal); err != nil || !requested {
		t.Fatalf("explicit room demand: requested=%v err=%v", requested, err)
	}
	if len(backend.reactionCursors) != 1 || backend.reactionCursors[0] != 99 {
		t.Fatalf("first resync cursors = %v, want the oldest bridged log 99", backend.reactionCursors)
	}
	row, err := kc.login.Bridge.DB.Reaction.GetByIDWithoutMessagePart(ctx, kc.login.ID, makeMessageID(testChatID, 99), makeUserID(testOtherID), "kakao:legacy:2")
	if err != nil || row == nil {
		t.Fatalf("offline reaction not recovered: row=%#v err=%v", row, err)
	}
	// The next viewing episode resumes after the applied page.
	_ = openReactionView(kc, portal)
	if len(backend.reactionCursors) != 2 || backend.reactionCursors[1] != 501 {
		t.Fatalf("second resync cursors = %v, want 501", backend.reactionCursors)
	}
	// A failed resync leaves the cursor for the next viewing episode.
	backend.reactionSyncErr = errors.New("synthetic resync failure")
	_ = openReactionView(kc, portal)
	backend.reactionSyncErr = nil
	_ = openReactionView(kc, portal)
	if got := backend.reactionCursors[len(backend.reactionCursors)-1]; got != 501 {
		t.Fatalf("cursor after failure = %d, want 501", got)
	}
}

func TestResyncFailureInReactionApplyKeepsCursor(t *testing.T) {
	ctx := context.Background()
	intent := &recordingIntent{}
	kc, portal, login, _ := newFrameworkReactionFixture(t, intent)
	backend := &reactionTestBackend{fakeKakao: reactionViewingBackend(), err: errors.New("synthetic members failure")}
	backend.reactionPages = []reactions.SyncMetaPage{{Items: []json.RawMessage{syncedMeta(t, 99, 600, `{"2":1}`)}, Last: true}}
	kc.client = backend
	login.Client = kc
	kc.queue = func(evt bridgev2.RemoteEvent) bridgev2.EventHandlingResult {
		if evt.GetType() == bridgev2.RemoteEventMessage {
			// The bounded failure notice; its delivery is not under test.
			return bridgev2.EventHandlingResultSuccess
		}
		return (*bridgev2.PortalInternals)(portal).HandleRemoteEvent(ctx, login, evt.GetType(), evt)
	}
	_ = openReactionView(kc, portal)
	_ = openReactionView(kc, portal)
	if len(backend.reactionCursors) != 2 || backend.reactionCursors[1] != 99 {
		t.Fatalf("cursors = %v, want unchanged 99 after a failed apply", backend.reactionCursors)
	}
}

// Drive the real viewing callback with synthetic heartbeats, without sleeping.
func openReactionView(kc *KakaoClient, portal *bridgev2.Portal) error {
	base := kc.now().Add(time.Minute)
	kc.now = func() time.Time { return base }
	if err := kc.HandleMatrixViewingChat(context.Background(), nil); err != nil {
		return err
	}
	msg := &bridgev2.MatrixViewingChat{Portal: portal}
	for range 3 {
		if err := kc.HandleMatrixViewingChat(context.Background(), msg); err != nil {
			return err
		}
		base = base.Add(5 * time.Second)
	}
	return nil
}

func reactionViewingBackend() *fakeKakao {
	return &fakeKakao{chatInfo: chatmeta.ChatInfoResponse{ChatData: chatmeta.ChatData{ChatID: testChatID, Type: "MultiChat"}}, chatOnRoom: map[int64]chatmeta.ChatOnRoomResponse{testChatID: {ChatID: testChatID}}}
}
