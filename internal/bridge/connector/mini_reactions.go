package connector

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/frrad/mooo/internal/protocol/events"
	"github.com/frrad/mooo/internal/protocol/reactions"
)

// miniReactionItemEmoji maps known Kakao mini item IDs to Unicode for Matrix.
// Android's six quick reactions (observed on KakaoTalk Android 26.8.2) use
// the same emoji as the outbound legacy table. Pack 1200509 is Kakao's basic
// reaction picker set (observed via /emoticon/chat/rx/views/reaction-picker).
var miniReactionItemEmoji = map[string]string{
	"1200282_025": "😆",
	"1200509_001": "😆",
	"1200509_002": "😮",
	"1200509_003": "😢",
	"1200509_004": "😍",
	"1200509_005": "😆",
	"1200509_006": "🥺",
	"1200509_007": "😂",
	"1200509_008": "🥳",
	"1200509_009": "🤔",
	"1200509_010": "😨",
	"1200509_011": "😘",
	"1200509_012": "👀",
	"1200509_013": "🤤",
	"1200509_014": "😭",
	"1200509_015": "😓",
	"1200509_016": "😎",
	"1200509_017": "🤮",
	"1200509_018": "😡",
	"1200509_019": "😇",
	"1200509_020": "😈",
	"1200509_021": "👍",
	"1200509_022": "👎",
	"1200509_023": "👌",
	"1200509_024": "👏",
	"1200509_025": "🙏",
	"1200509_026": "✋",
	"1200509_027": "💪",
	"1200509_028": "🫶",
	"1200509_029": "❤️",
	"1200509_030": "🧡",
	"1200509_031": "💛",
	"1200509_032": "💚",
	"1200509_033": "💙",
	"1200509_034": "💜",
	"1200509_035": "💔",
	"1200509_036": "💕",
	"1200509_037": "✅",
	"1200509_038": "⭕",
	"1200509_039": "❌",
	"1200509_040": "0️⃣",
	"1200509_041": "1️⃣",
	"1200509_042": "2️⃣",
	"1200509_043": "3️⃣",
	"1200509_044": "4️⃣",
	"1200509_045": "5️⃣",
	"1200509_046": "6️⃣",
	"1200509_047": "7️⃣",
	"1200509_048": "8️⃣",
	"1200509_049": "9️⃣",
	"1200509_050": "🔟",
	"1200509_051": "📢",
	"1200509_052": "💡",
	"1200509_053": "🏠",
	"1200509_054": "🍀",
	"1200509_055": "🎉",
	"1200509_056": "🎁",
	"1200509_057": "💩",
	"1200509_058": "💩",
	"1200509_059": "🌈",
	"1200509_060": "🏆",
	"1200509_061": "☀️",
	"1200509_062": "⭐",
	"1200509_063": "🌙",
	"1200509_064": "☂️",
	"1200509_065": "🔥",
	"1200509_066": "🎵",
	"1200509_067": "💊",
	"1200509_068": "💀",
	"1200509_069": "💦",
	"1200509_070": "💤",
	"1200509_071": "💢",
	"1200509_072": "⏳",
	"1200509_073": "❓",
	"1200509_074": "❗",
	"1200509_075": "⁉️",
	"1200509_076": "📈",
	"1200509_077": "📉",
	"1200509_078": "💯",
	"1200509_079": "🍚",
	"1200509_080": "🍞",
	"1200509_081": "☕",
	"1200509_082": "🥤",
	"1200509_083": "🍎",
	"1200509_084": "🍠",
	"1200509_085": "🍿",
	"1200509_086": "🍕",
	"1200509_087": "🍗",
	"1200509_088": "🍺",
	"1200509_089": "🍶",
	"1200509_090": "🍷",
	"1200509_091": "🍣",
	"1200509_092": "🥘",
	"1200509_093": "💵",
	"1200509_094": "💵",
	"1200509_095": "💵",
	"1200509_096": "💳",
	"1200509_097": "🛒",
	"1200509_098": "✈️",
	"1200509_099": "🪄",
	"1200509_100": "🚨",
	"1200509_101": "🧧",
	"1200509_102": "🇰🇷",
	"1200509_103": "🌸",
	"1200509_104": "🍂",
	"1200509_105": "🍁",
	"1200509_106": "⛄",
	"1200509_107": "❄️",
	"1200509_108": "🌺",
	"1200509_109": "🐷",
	"1200509_110": "🐶",
	"1200509_111": "🐱",
	"1200509_112": "🐹",
	"1200509_113": "🐰",
	"1200509_114": "🐣",
}

// miniReactionLabelEmoji maps exact Korean display labels for incoming mini
// reactions to approximate Unicode emoji when an item ID is not in
// miniReactionItemEmoji (such as non-basic/Plus character packs). Original
// mini item identities are preserved and outbound support is not inferred
// from this table.
var miniReactionLabelEmoji = map[string]string{
	"ㅋ":    "😆",
	"ㅋㅋ":   "😆",
	"ㅋㅋㅋ":  "😆",
	"ㅎ":    "😆",
	"ㅎㅎ":   "😆",
	"ㅎㅎㅎ":  "😆",
	"글썽":   "🥺",
	"기도":   "🙏",
	"꽃다발":  "💐",
	"놀라움":  "😮",
	"박수":   "👏",
	"반했어":  "😍",
	"분노":   "😡",
	"사랑":   "❤️",
	"손하트":  "🫶",
	"슬픔":   "😢",
	"알겠어요": "👌",
	"엄지내림": "👎",
	"엄지척":  "👍",
	"웃음":   "😆",
	"웃픔":   "😂",
	"좋아요":  "👍",
	"체크":   "✅",
	"축하해":  "🥳",
	"폭죽":   "🎉",
}

// Mini attribution has no revision field. Require exact agreement with the
// triggering aggregate before replacing any Matrix state. A racing snapshot
// fails without advancing the durable revision; the next push can reconcile.
func addMiniReactionUsers(users map[networkid.UserID]*bridgev2.ReactionSyncUser, details reactions.DetailsResponse, change events.ReactionChanged, self int64, login networkid.UserLoginID) error {
	if details.Status != 0 || details.Details == nil {
		return errReactionLookup
	}
	expected := make(map[string]events.ReactionItem)
	for _, item := range change.Items {
		if item.Kind != 2 {
			continue
		}
		if item.ID == "" || len(item.ID) > 128 || strings.ContainsAny(item.ID, "\x00\r\n") || item.Count < 0 {
			return errReactionUnsupported
		}
		if _, duplicate := expected[item.ID]; duplicate {
			return errReactionUnsupported
		}
		expected[item.ID] = item
	}
	seen := make(map[string]bool)
	for _, detail := range details.Details {
		if detail.Kind != 1 && detail.Kind != 2 {
			return errReactionUnsupported
		}
		if detail.Kind != 2 {
			continue
		}
		item, ok := expected[detail.ReactionID]
		if !ok || seen[detail.ReactionID] {
			return errReactionRevision
		}
		seen[detail.ReactionID] = true
		actors := make(map[int64]bool)
		for _, actor := range detail.UserIDs {
			if actor <= 0 || actors[actor] {
				return errReactionUnsupported
			}
			actors[actor] = true
		}
		if int64(len(actors)) != item.Count {
			return errReactionRevision
		}
		label := miniReactionItemEmoji[item.ID]
		if label == "" {
			label = item.Alt["en"]
		}
		if label == "" {
			keys := make([]string, 0, len(item.Alt))
			for k := range item.Alt {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if item.Alt[k] != "" {
					label = item.Alt[k]
					break
				}
			}
		}
		if label == "" && detail.ItemMeta != nil {
			label = detail.ItemMeta.Title
		}
		if label == "" {
			label = fmt.Sprintf("Kakao reaction %s", item.ID)
		}
		// Display approximations for localized Korean mini-reaction labels.
		// Preserve the original mini item identity and do not infer outbound support.
		if mapped, ok := miniReactionLabelEmoji[label]; ok {
			label = mapped
		}
		if !utf8.ValidString(label) || len(label) > 512 || strings.ContainsAny(label, "\x00\r\n") {
			return errReactionUnsupported
		}
		for actor := range actors {
			id := makeUserID(actor)
			user := users[id]
			if user == nil {
				user = &bridgev2.ReactionSyncUser{HasAllReactions: true}
				users[id] = user
			}
			sender := bridgev2.EventSender{Sender: id}
			if actor == self {
				sender.IsFromMe = true
				sender.SenderLogin = login
			}
			user.Reactions = append(user.Reactions, &bridgev2.BackfillReaction{Sender: sender, EmojiID: networkid.EmojiID("kakao:mini:" + item.ID), Emoji: label})
		}
	}
	for key, item := range expected {
		if item.Count > 0 && !seen[key] {
			return errReactionRevision
		}
	}
	return nil
}
