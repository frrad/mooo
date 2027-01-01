package events

import (
	"errors"
	"fmt"
	"testing"

	"github.com/frrad/mooo/internal/protocol/loco"
	"github.com/frrad/mooo/internal/protocol/messagetype"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func gapPacket(t *testing.T, outer bson.D, log bson.D) loco.Packet {
	t.Helper()
	outer = append(outer, bson.E{Key: "chatLog", Value: log})
	body, e := bson.Marshal(outer)
	if e != nil {
		t.Fatal(e)
	}
	return loco.Packet{Header: loco.Header{Method: "MSG"}, Body: body}
}
func TestDecodeForDeliveryRetainsMalformedContentIdentity(t *testing.T) {
	reasons := map[int32]string{1: GapReasonUndiagnosed, 2: "attachment_json", messagetype.Reply: GapReasonUndiagnosed, messagetype.MultiPhoto: "attachment_json"}
	for _, typ := range []int32{1, 2, messagetype.Reply, messagetype.MultiPhoto} {
		p := gapPacket(t, bson.D{{Key: "chatId", Value: int64(42)}}, bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: typ}, {Key: "authorId", Value: int64(200)}, {Key: "sendAt", Value: int64(300)}, {Key: "attachment", Value: "{private malformed"}})
		if _, e := Decode(p); !errors.Is(e, ErrMalformedEvent) {
			t.Fatalf("strict parse=%v", e)
		}
		got, e := DecodeForDelivery(p)
		if e != nil {
			t.Fatal(e)
		}
		want := MessageGap{ChatID: 42, LogID: 100, AuthorID: 200, SentAt: 300, Type: typ, Reason: reasons[typ]}
		if got != want {
			t.Fatalf("event=%#v", got)
		}
		chatID, logID, ok := MessagePosition(got)
		if !ok || chatID != 42 || logID != 100 {
			t.Fatal("gap lost cursor")
		}
	}
}
func TestDecodeForDeliveryRejectsAmbiguousIdentity(t *testing.T) {
	base := bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: int32(2)}, {Key: "attachment", Value: "{}"}}
	cases := []struct{ outer, log bson.D }{
		{bson.D{{Key: "chatId", Value: int64(42)}, {Key: "chatId", Value: int64(43)}}, base},
		{bson.D{{Key: "chatId", Value: int64(42)}}, append(append(bson.D{}, base...), bson.E{Key: "logId", Value: int64(101)})},
		{bson.D{{Key: "chatId", Value: int64(42)}, {Key: "logId", Value: int64(101)}}, base},
		{bson.D{{Key: "chatId", Value: int64(42)}, {Key: "logId", Value: int64(100)}}, bson.D{{Key: "logId", Value: "bad"}, {Key: "type", Value: int32(2)}}},
		{bson.D{{Key: "chatId", Value: int64(0)}}, base},
	}
	for i, c := range cases {
		got, e := DecodeForDelivery(gapPacket(t, c.outer, c.log))
		if got != nil || !errors.Is(e, ErrMalformedEvent) {
			t.Fatalf("case%d=%#v/%v", i, got, e)
		}
	}
}

func TestDecodeForDeliveryInvalidTypeKeepsValidatedPosition(t *testing.T) {
	for _, typ := range []any{int32(0), int32(-1), "wrong"} {
		t.Run(fmt.Sprint(typ), func(t *testing.T) {
			p := gapPacket(t, bson.D{{Key: "chatId", Value: int64(42)}}, bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: typ}, {Key: "message", Value: "ambiguous subtype"}})
			got, err := DecodeForDelivery(p)
			if err != nil {
				t.Fatalf("error = %v, want identity-bearing gap", err)
			}
			if gap, ok := got.(MessageGap); !ok || gap.ChatID != 42 || gap.LogID != 100 || gap.Type != 0 {
				t.Fatalf("event = %#v, want Type=0 gap", got)
			}
		})
	}
}

func TestDecodeForDeliveryDuplicateTypeKeepsValidatedPosition(t *testing.T) {
	p := gapPacket(t, bson.D{{Key: "chatId", Value: int64(42)}}, bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: int32(1)}, {Key: "type", Value: int32(2)}, {Key: "message", Value: "ambiguous subtype"}})
	got, err := DecodeForDelivery(p)
	if err != nil {
		t.Fatalf("error = %v, want identity-bearing gap", err)
	}
	if gap, ok := got.(MessageGap); !ok || gap.ChatID != 42 || gap.LogID != 100 || gap.Type != 0 {
		t.Fatalf("event = %#v, want Type=0 gap", got)
	}
}

func TestDecodeForDeliveryValidContentStillValidatesEnvelope(t *testing.T) {
	baseLog := bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: int32(1)}, {Key: "message", Value: "valid"}}
	cases := []struct {
		name  string
		outer bson.D
		log   bson.D
	}{
		{name: "duplicate chat", outer: bson.D{{Key: "chatId", Value: int64(42)}, {Key: "chatId", Value: int64(42)}}, log: baseLog},
		{name: "conflicting outer log", outer: bson.D{{Key: "chatId", Value: int64(42)}, {Key: "logId", Value: int64(101)}}, log: baseLog},
		{name: "conflicting inner log", outer: bson.D{{Key: "chatId", Value: int64(42)}}, log: append(append(bson.D{}, baseLog...), bson.E{Key: "logId", Value: int64(101)})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeForDelivery(gapPacket(t, tc.outer, tc.log))
			if got != nil || !errors.Is(err, ErrMalformedEvent) {
				t.Fatalf("decoded=%#v err=%v, want fail-closed identity", got, err)
			}
		})
	}
}

// A photo gap names the failed check without retaining any attachment value.
func TestDecodeForDeliveryPhotoGapReportsReason(t *testing.T) {
	attachment := func(thumbnail string) string {
		return `{"k":"synthetic-key","w":640,"h":480,"s":1024,"cs":"0123456789abcdef0123456789abcdef01234567","mt":"image/jpeg",` +
			`"url":"https://talk.kakaocdn.net/synthetic/image.jpg","thumbnailUrl":` + thumbnail + `}`
	}
	cases := []struct {
		thumbnail, reason string
	}{
		{`"https://elsewhere.example/synthetic/thumb.jpg"`, "thumbnail_url_host"},
		{`"http://talk.kakaocdn.net/synthetic/thumb.jpg"`, "thumbnail_url_scheme"},
		{`null`, "thumbnail_url_missing"},
	}
	for _, c := range cases {
		p := gapPacket(t, bson.D{{Key: "chatId", Value: int64(42)}}, bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: int32(2)}, {Key: "attachment", Value: attachment(c.thumbnail)}})
		got, e := DecodeForDelivery(p)
		if e != nil {
			t.Fatal(e)
		}
		gap, ok := got.(MessageGap)
		if !ok || gap.Reason != c.reason {
			t.Fatalf("thumbnail %s: event=%#v, want reason %q", c.thumbnail, got, c.reason)
		}
	}
}

func TestDecodeForDeliveryDuplicateKeyGapReportsReason(t *testing.T) {
	p := gapPacket(t, bson.D{{Key: "chatId", Value: int64(42)}}, bson.D{{Key: "logId", Value: int64(100)}, {Key: "type", Value: int32(1)}, {Key: "message", Value: "a"}, {Key: "message", Value: "b"}})
	got, e := DecodeForDelivery(p)
	if e != nil {
		t.Fatal(e)
	}
	if gap, ok := got.(MessageGap); !ok || gap.Reason != GapReasonDuplicateKey {
		t.Fatalf("event=%#v", got)
	}
}
