package connector

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/frrad/mooo/internal/protocol/events"
	"github.com/frrad/mooo/internal/protocol/media"
	"github.com/frrad/mooo/internal/protocol/messagetype"
)

var photoHTTPClient = http.DefaultClient

// transientTransferError marks a media transfer failure that replay may
// recover. It wraps bridgev2.ErrIgnoringRemoteEvent so the framework does not
// post its generic error notice on each attempt; the event has no mapping, so
// handleEvent and history backfill still retain source progress.
func transientTransferError(message string) error {
	return fmt.Errorf("%w: %s", bridgev2.ErrIgnoringRemoteEvent, message)
}

var errPhotoTransfer = transientTransferError("connector: Kakao photo transfer failed")

func placeholderUserName(userID int64) string {
	return fmt.Sprintf("KakaoTalk user %d", userID)
}

// kakaoTime converts a Kakao sendAt value, in Unix seconds. A zero value
// yields the zero time, which the bridge replaces with the receive time.
func kakaoTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

// remoteEventFor maps a Kakao event to a bridge remote event. Every message
// event must produce one, because the client commits message positions
// strictly in delivery order per chat: a skipped message would block all
// later commits in its chat. Kinds that cannot be rendered yet become notices.
func (kc *KakaoClient) remoteEventFor(evt events.Event) bridgev2.RemoteEvent {
	switch evt := evt.(type) {
	case events.MiniTextMessage:
		return kc.miniTextEvent(evt)
	case events.PostMessage:
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, convertPost)
	case events.VoteMessage:
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, convertVote)
	case events.LocationMessage:
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, convertLocation)
	case events.ProfileMessage:
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, convertProfile)
	case events.CallMessage:
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, kc.convertCall)
	case events.LeverageMessage:
		return namedPartsEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, leveragePartIDs(evt), convertLeverage)
	case events.TextMessage:
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, convertText)
	case events.ReplyMessage:
		if evt.Attachment.Sticker != nil && !evt.Attachment.Only && evt.Message != "" {
			return namedPartsEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, []networkid.PartID{"", replyStickerPartID}, kc.convertStickerTextReply)
		}
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, evt, kc.convertReply)
	case events.StickerMessage:
		return kc.stickerEvent(evt)
	case events.ContactMessage:
		return messageEvent(kc, evt.Position(), evt.Message.AuthorID, evt.Message.SentAt, evt, convertContact)
	case events.FileMessage:
		return messageEvent(kc, evt.Position(), evt.Message.AuthorID, evt.Message.SentAt, evt, convertFile)
	case events.AudioMessage:
		return messageEvent(kc, evt.Position(), evt.Message.AuthorID, evt.Message.SentAt, evt, convertAudio)
	case events.VideoMessage:
		return messageEvent(kc, evt.Position(), evt.Message.AuthorID, evt.Message.SentAt, evt, convertVideo)
	case events.MultiPhotoMessage:
		return kc.albumEvent(evt)
	case events.PhotoMessage:
		return messageEvent(kc, evt.Position(), evt.Message.AuthorID, evt.Message.SentAt, evt, convertPhoto)
	case events.MessageEdited:
		return kc.editEvent(evt)
	case events.MessageDeleted:
		return kc.deletionEvent(evt)
	case events.DeletedMessage:
		return kc.deletedMessageEvent(evt)
	case events.MessageGap:
		kc.logMessageGap(evt)
		metadata := newKakaoMessageMetadata(evt.ChatID, evt.LogID, evt.AuthorID, evt.Type, "[message unavailable]", 0)
		metadata.ConversionGap = "malformed_payload"
		metadata.GapReason = evt.Reason
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, noticeData{
			Body: malformedPayloadNotice(evt.Reason), Metadata: metadata,
		}, convertNoticeWithMetadata)
	case events.UnsupportedMessage:
		// The metadata keeps author 0 so the notice is never a reply target:
		// the bridge cannot build the official reply to a type it cannot read.
		return messageEvent(kc, evt.Position(), evt.AuthorID, evt.SentAt, noticeData{
			Body: unsupportedNotice(evt.Type, kc.debugDumpDir != ""), Metadata: newKakaoMessageMetadata(evt.ChatID, evt.LogID, 0, evt.Type, "", 0),
		}, convertNoticeWithMetadata)
	case events.MemberAdded:
		return kc.memberChange(evt.ChatID, evt.LogID, 0, evt.Members, true)
	case events.MemberRemoved:
		return kc.memberChange(evt.ChatID, evt.LogID, 0, []events.MemberIdentity{{UserID: evt.UserID, UserType: evt.UserType}}, false)
	case events.ChatStatusChanged:
		return kc.chatResync(evt.ChatID, 0, evt.PlusUserID)
	case events.ChatMoimMetaChanged:
		return kc.announcementResync(evt)
	case events.ChatMCMetaChanged:
		if evt.Type == "name" || evt.Type == "imagePath" {
			resync := kc.chatResync(evt.ChatID, 0, kc.userID).(*simplevent.ChatResync)
			resync.GetChatInfoFunc = func(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
				if ctx == nil {
					return nil, bridgev2.ErrNotLoggedIn
				}
				if portal == nil || portal.PortalKey != makePortalKey(evt.ChatID, kc.login.ID) {
					return nil, errChatInfoMismatch
				}
				ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				// The official client applies the pushed value and revision
				// without GETMCMETA. A room never read has nothing to apply to.
				applied, err := kc.applyPersonalPush(ctx, evt)
				if err != nil {
					return nil, err
				}
				if applied {
					if kc.enqueueExistingRoomEnrichment(ctx, evt.ChatID, refreshBoards, false) {
						return &bridgev2.ChatInfo{}, nil
					}
					return kc.GetChatInfo(ctx, portal)
				}
				c, err := kc.metadataClient()
				if err != nil {
					return nil, err
				}
				if kc.enqueueExistingRoomEnrichment(ctx, evt.ChatID, refreshPersonal, true) {
					return &bridgev2.ChatInfo{}, nil
				}
				info, _, err := kc.chatInfoFromClient(ctx, portal, c, chatInfoOptions{requirePersonalMeta: true})
				return info, err
			}
			return resync
		}
		return nil
	case events.ChatMetaChanged:
		return kc.chatResync(evt.ChatID, 0, evt.AuthorID)
	case events.ChatLeft:
		members := bridgev2.ChatMemberMap{}.Set(bridgev2.ChatMember{
			EventSender: kc.selfSender(),
			Membership:  event.MembershipLeave,
		})
		return &simplevent.ChatInfoChange{
			EventMeta: simplevent.EventMeta{
				Type:      bridgev2.RemoteEventChatInfoChange,
				PortalKey: makePortalKey(evt.ChatID, kc.login.ID),
				// Use the bot to avoid rejoining the departed ghost when
				// the framework also removes its associated Matrix user.
				Sender: bridgev2.EventSender{},
			},
			ChatInfoChange: &bridgev2.ChatInfoChange{MemberChanges: &bridgev2.ChatMemberList{MemberMap: members}},
		}
	default:
		return nil
	}
}

// chatInfoChange asks the bridge to refresh source-backed room metadata. The
// Kakao event decoders intentionally leave status/meta payloads opaque, so
// these events only trigger the bounded CHATINFO/MEMLIST/MEMBER read.
func (kc *KakaoClient) chatResync(chatID, logID, authorID int64) bridgev2.RemoteEvent {
	return &simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventChatResync,
			PortalKey: makePortalKey(chatID, kc.login.ID),
			Sender:    kc.senderFor(authorID),
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Int64("kakao_chat_id", chatID).Int64("kakao_log_id", logID)
			},
		},
		GetChatInfoFunc: func(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
			if ctx == nil {
				return nil, bridgev2.ErrNotLoggedIn
			}
			if portal == nil {
				return nil, errChatInfoMismatch
			}
			boundChatID, err := parseChatID(portal.ID)
			if err != nil || boundChatID != chatID {
				return nil, errChatInfoMismatch
			}
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return kc.getChatInfo(ctx, portal, false, true)
		},
	}
}

func (kc *KakaoClient) memberChange(chatID, logID, authorID int64, identities []events.MemberIdentity, join bool) bridgev2.RemoteEvent {
	portalKey := makePortalKey(chatID, kc.login.ID)
	return &chatInfoChangeEvent{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatInfoChange,
			CreatePortal: false,
			PortalKey:    portalKey,
			Sender:       kc.senderFor(authorID),
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Int64("kakao_chat_id", chatID).Int64("kakao_log_id", logID)
			},
		},
		getCreationInfo: func(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
			if portal == nil || portal.PortalKey != portalKey {
				return nil, errChatInfoMismatch
			}
			return kc.getChatInfo(ctx, portal, true, false)
		},
		getInfo: func(ctx context.Context) (*bridgev2.ChatInfo, error) {
			portal := &bridgev2.Portal{Portal: &database.Portal{PortalKey: portalKey}}
			return kc.GetChatInfo(ctx, portal)
		},
		getChanges: func(ctx context.Context) (*bridgev2.ChatMemberList, error) {
			return kc.memberChanges(ctx, chatID, identities, join)
		},
	}
}

type chatInfoChangeEvent struct {
	simplevent.EventMeta
	getCreationInfo func(context.Context, *bridgev2.Portal) (*bridgev2.ChatInfo, error)
	getInfo         func(context.Context) (*bridgev2.ChatInfo, error)
	getChanges      func(context.Context) (*bridgev2.ChatMemberList, error)
}

var _ bridgev2.RemoteChatInfoChange = (*chatInfoChangeEvent)(nil)
var _ bridgev2.RemoteChatResyncWithInfo = (*chatInfoChangeEvent)(nil)

func (evt *chatInfoChangeEvent) GetChatInfoChange(ctx context.Context, _ *bridgev2.Portal) (*bridgev2.ChatInfoChange, error) {
	if ctx == nil {
		return nil, bridgev2.ErrNotLoggedIn
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	info, err := evt.getInfo(ctx)
	if err != nil {
		return nil, err
	}
	changes, err := evt.getChanges(ctx)
	if err != nil {
		return nil, err
	}
	return &bridgev2.ChatInfoChange{ChatInfo: info, MemberChanges: changes}, nil
}

func (kc *KakaoClient) memberChanges(ctx context.Context, chatID int64, identities []events.MemberIdentity, join bool) (*bridgev2.ChatMemberList, error) {
	ids := make([]int64, 0, len(identities))
	seen := make(map[int64]struct{}, len(identities))
	for _, identity := range identities {
		if identity.UserID <= 0 || join && identity.UserID == kc.userID {
			continue
		}
		if _, ok := seen[identity.UserID]; ok {
			continue
		}
		seen[identity.UserID] = struct{}{}
		ids = append(ids, identity.UserID)
	}
	if !join {
		members := bridgev2.ChatMemberMap{}
		for _, userID := range ids {
			sender := bridgev2.EventSender{Sender: makeUserID(userID)}
			if userID == kc.userID {
				sender = kc.selfSender()
			}
			members.Set(bridgev2.ChatMember{EventSender: sender, Membership: event.MembershipLeave})
		}
		return &bridgev2.ChatMemberList{MemberMap: members}, nil
	}
	if len(ids) == 0 {
		return nil, nil
	}
	members := bridgev2.ChatMemberMap{}
	for _, userID := range ids {
		members.Set(bridgev2.ChatMember{EventSender: bridgev2.EventSender{Sender: makeUserID(userID)}, Membership: event.MembershipJoin})
	}
	_, err := kc.metadataClient()
	if err != nil {
		return &bridgev2.ChatMemberList{MemberMap: members}, nil
	}
	profiles, err := kc.cachedMemberProfiles(ctx, ids)
	if err != nil {
		// Membership identities remain supported by the notice. Apply only
		// completed or cached profiles; a later batch failure is not a clear.
		kc.log().Warn().Str("error_class", sourceErrorClass(err)).
			Msg("Some membership profiles are unavailable; preserving completed enrichment")
	}
	kc.enqueueMemberEnrichment(chatID, ids)
	for _, profile := range kc.cacheProfiles(profiles, ids) {
		member := members[makeUserID(profile.UserID)]
		member.UserInfo = kc.snapshotUserInfo(profile, true)
		members[makeUserID(profile.UserID)] = member
	}
	return &bridgev2.ChatMemberList{MemberMap: members}, nil
}

// gapNotice tells the room that messages up to targetMax could not be
// recovered. Its ID is derived from the gap so repeated reconnects that hit
// the same gap post it once.
func (kc *KakaoClient) gapNotice(chatID, targetMax int64) bridgev2.RemoteEvent {
	id := networkid.MessageID(fmt.Sprintf("gap:%d:%d", chatID, targetMax))
	return newMessage(kc.messageMeta(chatID, 0, 0, 0), id,
		"Some KakaoTalk messages sent while the bridge was disconnected could not be recovered.", convertNotice)
}

// messageEvent builds the remote message event for the Kakao message at pos.
func messageEvent[T any](
	kc *KakaoClient,
	pos events.Position,
	authorID, sentAt int64,
	data T,
	convert func(context.Context, *bridgev2.Portal, bridgev2.MatrixAPI, T) (*bridgev2.ConvertedMessage, error),
) *simplevent.Message[T] {
	return newMessage(kc.messageMeta(pos.ChatID, pos.LogID, authorID, sentAt), makeMessageID(pos.ChatID, pos.LogID), data, convert)
}

func newMessage[T any](
	meta simplevent.EventMeta,
	id networkid.MessageID,
	data T,
	convert func(context.Context, *bridgev2.Portal, bridgev2.MatrixAPI, T) (*bridgev2.ConvertedMessage, error),
) *simplevent.Message[T] {
	originalMutation := meta.MutateContextFunc
	meta.MutateContextFunc = func(ctx context.Context) context.Context {
		if originalMutation != nil {
			ctx = originalMutation(ctx)
		}
		return context.WithValue(ctx, historyDeliveryKey, &historySendState{})
	}
	return &simplevent.Message[T]{
		EventMeta: meta,
		ID:        id,
		Data:      data,
		ConvertMessageFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, value T) (*bridgev2.ConvertedMessage, error) {
			ctx, release := withConnectionLifecycle(ctx)
			defer release()
			converted, err := convert(ctx, portal, intent, value)
			if err != nil || converted == nil {
				return converted, err
			}
			if _, ok := ctx.Value(historyDeliveryKey).(*historySendState); ok {
				if err := markMatrixTransactions(portal, intent, id, converted, false); err != nil {
					return nil, err
				}
			}
			return converted, nil
		},
	}
}

// connectionLifecycleKey carries the connection lifecycle context from event
// creation into conversion. The SDK converts on the portal's own background
// context, which Disconnect cannot cancel.
type connectionLifecycleKey struct{}

// withConnectionLifecycle bounds a conversion by the connection that admitted
// its event, so Disconnect interrupts media transfers instead of waiting for
// them. The returned release must be called when conversion returns.
func withConnectionLifecycle(ctx context.Context) (context.Context, func()) {
	lifecycle, ok := ctx.Value(connectionLifecycleKey{}).(context.Context)
	if !ok || lifecycle == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(lifecycle, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func (kc *KakaoClient) messageMeta(chatID, logID, authorID, sentAt int64) simplevent.EventMeta {
	kc.noteMessageAuthor(chatID, authorID)
	lifecycle := kc.connectionLifecycle()
	return simplevent.EventMeta{
		MutateContextFunc: func(ctx context.Context) context.Context {
			ctx = context.WithValue(ctx, historyResourceOwnerKey{}, kc)
			if lifecycle == nil {
				return ctx
			}
			return context.WithValue(ctx, connectionLifecycleKey{}, lifecycle)
		},
		Type:      bridgev2.RemoteEventMessage,
		PortalKey: makePortalKey(chatID, kc.login.ID),
		LogContext: func(c zerolog.Context) zerolog.Context {
			return c.Int64("kakao_chat_id", chatID).Int64("kakao_log_id", logID)
		},
		Sender:       kc.senderFor(authorID),
		CreatePortal: true,
		Timestamp:    kakaoTime(sentAt),
	}
}

// senderFor maps a Kakao author. Messages this account wrote on another
// device are marked as from this login so double puppeting applies. An
// unknown author (zero) leaves the sender empty, which the bridge renders as
// its bot.
func (kc *KakaoClient) senderFor(authorID int64) bridgev2.EventSender {
	switch {
	case authorID <= 0:
		return bridgev2.EventSender{}
	case authorID == kc.userID:
		return kc.selfSender()
	default:
		return bridgev2.EventSender{Sender: makeUserID(authorID)}
	}
}

func convertText(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg events.TextMessage) (*bridgev2.ConvertedMessage, error) {
	metadata := newKakaoMessageMetadata(msg.ChatID, msg.LogID, msg.AuthorID, messagetype.Text, msg.Message, 0)
	metadata.Revision = msg.Revision
	return messageWithMetadata(event.MsgText, msg.Message, metadata), nil
}

func (kc *KakaoClient) convertReply(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg events.ReplyMessage) (*bridgev2.ConvertedMessage, error) {
	converted, err := replyContent(ctx, portal, intent, msg)
	if err != nil {
		return nil, err
	}
	return kc.relateReply(ctx, portal, msg, converted), nil
}

// replyStickerPartID is the sticker part of a reply that carries a sticker
// and text. The text keeps the empty part ID of a plain reply.
const replyStickerPartID networkid.PartID = "sticker"

// convertStickerTextReply converts a reply carrying a sticker and text into
// the text followed by the sticker, as the official client renders it
// (observed), skipping parts already bridged.
func (kc *KakaoClient) convertStickerTextReply(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg events.ReplyMessage, existing map[networkid.PartID]bool) (*bridgev2.ConvertedMessage, error) {
	converted := &bridgev2.ConvertedMessage{}
	if !existing[""] {
		converted.Parts = append(converted.Parts, messageWithMetadata(event.MsgText, msg.Message, newKakaoMessageMetadata(msg.ChatID, msg.LogID, msg.AuthorID, messagetype.Reply, msg.Message, 0)).Parts[0])
	}
	if !existing[replyStickerPartID] {
		part, err := stickerPart(ctx, portal, intent, events.StickerMessage{ChatID: msg.ChatID, LogID: msg.LogID, AuthorID: msg.AuthorID, SentAt: msg.SentAt, Type: msg.Attachment.Type, Attachment: *msg.Attachment.Sticker})
		if err != nil {
			return nil, err
		}
		metadata := part.DBMetadata.(*KakaoMessageMetadata)
		metadata.Type = messagetype.Reply
		metadata.Preview = truncateReplyPreview(msg.Message)
		part.ID = replyStickerPartID
		converted.Parts = append(converted.Parts, part)
	}
	return kc.relateReply(ctx, portal, msg, converted), nil
}

// relateReply relates converted reply parts to their source, or quotes the
// source Kakao embedded in the reply when the source was never bridged.
func (kc *KakaoClient) relateReply(ctx context.Context, portal *bridgev2.Portal, msg events.ReplyMessage, converted *bridgev2.ConvertedMessage) *bridgev2.ConvertedMessage {
	if msg.Source.LogID <= 0 || len(converted.Parts) == 0 {
		return converted
	}
	target := networkid.MessageOptionalPartID{MessageID: makeMessageID(msg.ChatID, msg.Source.LogID)}
	if kc.replySourceMissing(ctx, portal, target) && msg.Source.Message != "" {
		// The framework drops a relation to an unbridged message. Keep the
		// context Kakao embedded in the reply as a quote instead.
		quote := msg.Source.Message
		if msg.Source.Type == messagetype.Mvoip {
			quote = callQuote
		}
		content := converted.Parts[0].Content
		body := content.Body
		content.Body = quotedReplyBody(quote) + "\n\n" + body
		if converted.Parts[0].Type != event.EventSticker {
			content.Format = event.FormatHTML
			content.FormattedBody = "<blockquote>" + htmlLines(quote) + "</blockquote>" + htmlLines(body)
		}
		return converted
	}
	converted.ReplyTo = &target
	return converted
}

// replyContent converts what a reply carries: its text, a supported sticker,
// or an explicit notice for an attachment the bridge cannot render. A reply
// with both a sticker and text goes through convertStickerTextReply.
func replyContent(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg events.ReplyMessage) (*bridgev2.ConvertedMessage, error) {
	metadata := newKakaoMessageMetadata(msg.ChatID, msg.LogID, msg.AuthorID, messagetype.Reply, msg.Message, 0)
	switch {
	case msg.Attachment.Type == 0:
		return messageWithMetadata(event.MsgText, msg.Message, metadata), nil
	case msg.Attachment.Sticker != nil:
		part, err := stickerPart(ctx, portal, intent, events.StickerMessage{ChatID: msg.ChatID, LogID: msg.LogID, AuthorID: msg.AuthorID, SentAt: msg.SentAt, Type: msg.Attachment.Type, Attachment: *msg.Attachment.Sticker})
		if err != nil {
			return nil, err
		}
		// Keep the reply's own type so a later Matrix reply quotes it correctly.
		if partMetadata, ok := part.DBMetadata.(*KakaoMessageMetadata); ok {
			partMetadata.Type = messagetype.Reply
		}
		return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{part}}, nil
	default:
		notice := fmt.Sprintf("A KakaoTalk reply contained an attachment that cannot be displayed (type %d).", msg.Attachment.Type)
		if msg.Attachment.Only || msg.Message == "" {
			metadata.ConversionGap = "unsupported_reply_attachment"
			return messageWithMetadata(event.MsgNotice, notice, metadata), nil
		}
		return messageWithMetadata(event.MsgText, msg.Message+"\n\n("+notice+")", metadata), nil
	}
}

// replySourceMissing reports a reply source confirmed absent from this
// portal's messages. Lookup failures leave the relation to the framework.
func (kc *KakaoClient) replySourceMissing(ctx context.Context, portal *bridgev2.Portal, target networkid.MessageOptionalPartID) bool {
	if portal == nil || portal.Portal == nil {
		return false
	}
	row, err := kc.store.firstOrSpecificMessagePart(ctx, portal.Receiver, target)
	return err == nil && row == nil
}

func quotedReplyBody(source string) string {
	return "> " + strings.ReplaceAll(source, "\n", "\n> ")
}

func htmlLines(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>")
}

func convertNotice(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, notice string) (*bridgev2.ConvertedMessage, error) {
	return textMessage(event.MsgNotice, notice), nil
}

type noticeData struct {
	Body     string
	Metadata *KakaoMessageMetadata
}

func convertNoticeWithMetadata(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, notice noticeData) (*bridgev2.ConvertedMessage, error) {
	return messageWithMetadata(event.MsgNotice, notice.Body, notice.Metadata), nil
}

func textMessage(msgType event.MessageType, body string) *bridgev2.ConvertedMessage {
	return &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: msgType,
				Body:    body,
			},
		}},
	}
}

func messageWithMetadata(msgType event.MessageType, body string, metadata *KakaoMessageMetadata) *bridgev2.ConvertedMessage {
	converted := textMessage(msgType, body)
	converted.Parts[0].DBMetadata = metadata
	return converted
}

func convertPhoto(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg events.PhotoMessage) (*bridgev2.ConvertedMessage, error) {
	p := msg.Message
	a := p.Attachment
	ext, mimeType := matrixPhotoType(a.MediaType)
	return convertAttachment(ctx, portal, intent, attachmentSpec{
		kind: "photo", failedTo: "displayed", msgType: event.MsgImage, body: a.Comment,
		metadata:    newKakaoMessageMetadata(p.ChatID, p.LogID, p.AuthorID, messagetype.Photo, "[image]", 0),
		gapMetadata: newKakaoMessageMetadata(p.ChatID, p.LogID, p.AuthorID, messagetype.Photo, "[photo unavailable]", 0),
		transferErr: errPhotoTransfer,
		download: func(ctx context.Context) (attachmentMedia, error) {
			data, err := historyResourceBytes(ctx, []any{"photo", a}, func(ctx context.Context) ([]byte, error) {
				return media.DownloadPhoto(ctx, historyHTTPClient(photoHTTPClient), a)
			})
			info := event.FileInfo{Width: int(a.Width), Height: int(a.Height)}
			return attachmentMedia{data: data, name: "photo." + ext, mime: mimeType, info: info}, err
		},
	})
}

// matrixPhotoType maps a validated Kakao photo media type to a file extension
// and the registered MIME type. Kakao labels JPEG photos "image/jpg".
func matrixPhotoType(kakaoType string) (ext, mimeType string) {
	switch kakaoType {
	case "image/png":
		return "png", "image/png"
	case "image/webp":
		return "webp", "image/webp"
	case "image/gif":
		return "gif", "image/gif"
	}
	return "jpg", "image/jpeg"
}

func deterministicPhotoFailure(err error) (string, bool) {
	switch {
	case errors.Is(err, media.ErrExpired):
		return "expired", true
	case errors.Is(err, media.ErrUnavailable):
		return "unavailable", true
	case errors.Is(err, media.ErrChecksumMismatch):
		return "checksum", true
	case errors.Is(err, media.ErrInvalidAttachment):
		return "invalid_attachment", true
	case errors.Is(err, media.ErrUnsupportedImage):
		return "unsupported_image", true
	case errors.Is(err, media.ErrUnsafeURL):
		return "unsafe_url", true
	default:
		return "", false
	}
}

// GetChatInfo supplies the creation snapshot before bridgev2 creates a room.
// Ordinary membership changes continue using GetChatInfoChange.
func (evt *chatInfoChangeEvent) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	if ctx == nil {
		return nil, bridgev2.ErrNotLoggedIn
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return evt.getCreationInfo(ctx, portal)
}

func malformedPayloadNotice(reason string) string {
	if reason == "" {
		return "A KakaoTalk message could not be displayed (malformed_payload)."
	}
	return "A KakaoTalk message could not be displayed (malformed_payload: " + reason + ")."
}

// logMessageGap records why a message became a gap. It uses the bridge logger
// rather than the login logger, and logs only the message type and the
// decoder's fixed reason code, so the line identifies no account, chat or
// message and can be quoted in evidence as is.
func (kc *KakaoClient) logMessageGap(evt events.MessageGap) {
	if kc.login == nil || kc.login.Bridge == nil {
		return
	}
	kc.login.Bridge.Log.Warn().Int32("kakao_type", evt.Type).Str("gap_reason", evt.Reason).
		Msg("Kakao message content failed decoding; bridged as a malformed_payload notice")
}

// unsupportedNotice names the type and says where its raw content can be
// found: the gap observer dumps every unsupported message when
// network.debug_dump_dir is set.
func unsupportedNotice(messageType int32, dumping bool) string {
	notice := fmt.Sprintf("A KakaoTalk message of unsupported type %d was sent.", messageType)
	if dumping {
		return notice + " Its raw content was written to the bridge's private debug dump directory."
	}
	return notice + " Set network.debug_dump_dir in the bridge config to keep a private copy of messages like this."
}
