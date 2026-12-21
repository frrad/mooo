package media

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/frrad/mooo/internal/protocol/chatlog"
	"github.com/frrad/mooo/internal/protocol/messagetype"
	"github.com/frrad/mooo/internal/protocol/strictjson"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	MaxAlbumPhotos = 30
	MaxAlbumBytes  = 64 << 20

	// Bound the canvas while allowing full-resolution phone photos such as
	// 4284 × 5712. The pixel limit also bounds large square images.
	maxAlbumPhotoSide   = 8192
	maxAlbumPhotoPixels = 32 << 20
)

// MultiPhotoMessage keeps the observed parallel arrays in their original order.
// Resource-only albums without full image URLs remain unsupported by this path.
type MultiPhotoMessage struct {
	ChatID, LogID, AuthorID, SentAt int64
	Photos                          []PhotoAttachment
	Comments                        []string
}

func (MultiPhotoMessage) String() string     { return "MultiPhotoMessage{<redacted>}" }
func (m MultiPhotoMessage) GoString() string { return m.String() }

func DecodeMultiPhotoMessage(env chatlog.Envelope) (MultiPhotoMessage, error) {
	if env.Type != messagetype.MultiPhoto || !env.LogIDInChatLog {
		return MultiPhotoMessage{}, ErrInvalidMessage
	}
	log := env.Log
	value, err := log.LookupErr("attachment")
	if err != nil || value.Type != bson.TypeString {
		return MultiPhotoMessage{}, ErrInvalidMessage
	}
	var a struct {
		Comments   []string `json:"cmtl"`
		Keys       []string `json:"kl"`
		Widths     []int32  `json:"wl"`
		Heights    []int32  `json:"hl"`
		Sizes      []int64  `json:"sl"`
		Checksums  []string `json:"csl"`
		MIMEs      []string `json:"mtl"`
		URLs       []string `json:"imageUrls"`
		Thumbnails []string `json:"thumbnailUrls"`
		ExpiresAt  int64    `json:"expire"`
	}
	if strictjson.Unmarshal([]byte(value.StringValue()), &a, albumJSON) != nil {
		return MultiPhotoMessage{}, ErrInvalidMessage
	}
	n := len(a.URLs)
	if n < 2 || n > MaxAlbumPhotos || len(a.Keys) != n || len(a.Widths) != n || len(a.Heights) != n || len(a.Sizes) != n || a.Checksums != nil && len(a.Checksums) != n || len(a.MIMEs) != n || len(a.Thumbnails) != n || a.Comments != nil && len(a.Comments) != n {
		return MultiPhotoMessage{}, ErrInvalidMessage
	}
	photos := make([]PhotoAttachment, n)
	comments := make([]string, n)
	for i, c := range a.Comments {
		if len(c) > 16<<10 || !utf8.ValidString(c) || strings.ContainsRune(c, 0) {
			return MultiPhotoMessage{}, ErrInvalidMessage
		}
		comments[i] = c
	}
	var total int64
	for i := range n {
		p := PhotoAttachment{Key: a.Keys[i], Width: a.Widths[i], Height: a.Heights[i], Size: a.Sizes[i], MediaType: a.MIMEs[i], URL: a.URLs[i], ThumbnailURL: a.Thumbnails[i], ExpiresAt: a.ExpiresAt}
		// Received albums can omit csl, just as single photos can omit cs.
		// Present lists stay aligned; empty entries use the size/image checks.
		if a.Checksums != nil {
			p.Checksum = a.Checksums[i]
		}
		if !validAlbumPhotoDimensions(int(p.Width), int(p.Height)) {
			return MultiPhotoMessage{}, invalidMessage("dimensions")
		}
		if p.Key == "" || len(p.Key) > 512 || p.Size <= 0 || p.Size > MaxImageBytes || p.Checksum != "" && len(p.Checksum) != 40 || photoFormat(p.MediaType) == "" || validateDownloadURL(p.URL) != nil || validateDownloadURL(p.ThumbnailURL) != nil {
			return MultiPhotoMessage{}, ErrInvalidMessage
		}
		if _, err := hex.DecodeString(p.Checksum); err != nil {
			return MultiPhotoMessage{}, ErrInvalidMessage
		}
		p.Checksum = strings.ToUpper(p.Checksum)
		total += p.Size
		if total > MaxAlbumBytes {
			return MultiPhotoMessage{}, ErrInvalidMessage
		}
		photos[i] = p
	}
	return MultiPhotoMessage{ChatID: env.ChatID, LogID: env.LogID, AuthorID: env.AuthorID, SentAt: env.SentAt, Photos: photos, Comments: comments}, nil
}

func validAlbumPhotoDimensions(width, height int) bool {
	return width > 0 && height > 0 &&
		width <= maxAlbumPhotoSide && height <= maxAlbumPhotoSide &&
		width*height <= maxAlbumPhotoPixels
}

// DownloadAlbumPhoto additionally bounds the actual image canvas, not just metadata.
func DownloadAlbumPhoto(ctx context.Context, client *http.Client, photo PhotoAttachment) ([]byte, error) {
	data, err := DownloadPhoto(ctx, client, photo)
	if err != nil {
		return nil, err
	}
	width, height, err := photoSize(data, photoFormat(photo.MediaType))
	if err != nil || !validAlbumPhotoDimensions(width, height) {
		return nil, ErrInvalidAttachment
	}
	return data, nil
}
