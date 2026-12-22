package conversation

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

// Startup creates each class's series at zero from FeedbackClasses, so a new class belongs there
// too.
const (
	FeedbackPositive = "positive"
	FeedbackNegative = "negative"
	FeedbackOther    = "other"
)

func FeedbackClasses() []string {
	return []string{FeedbackPositive, FeedbackNegative, FeedbackOther}
}

const (
	ReconsiderStarted = "started"
	ReconsiderBusy    = "busy"
	ReconsiderAlready = "already"
)

var positiveEmojis = []string{"👍", "❤", "🔥", "👌", "🎉", "🙏"}

// The bot's own message is neither the request actions are judged against, nor a message to hint
// tools for or react to.
func ownMessage(message string) bool {
	return message == prompt.Continue || strings.HasPrefix(message, prompt.Reconsider)
}

// A failed lookup leaves the step out; the memory tools refuse the lesson then too.
func (s *Service) learnsFromFeedback(ctx context.Context, principalID string) bool {
	if s.config.Memory == nil {
		return false
	}
	learn, err := s.config.Memory.LearnsFromFeedback(ctx, principalID)
	return err == nil && learn
}

// A failed lookup leaves the reply's time unknown.
func (s *Service) markReconsider(ctx context.Context, run *tools.Run, request Request) {
	origin, found, err := s.repository.ReplyOrigin(ctx, request.PrincipalID, request.ReplyToMessageID)
	if err != nil || !found {
		run.MarkReconsider(time.Time{})
		return
	}
	run.MarkReconsider(s.local(origin.SentAt))
}

type ReactionInput struct {
	BotUserID        int64
	TelegramUpdateID int64
	PrincipalID      string
	ChatID           int64
	MessageID        int64
	// Empty when the user removed their reactions.
	Emojis []string
	// Set while the bot has tabs off, so a reconsider turn runs in the main view whatever tab the
	// reply was sent to.
	TabsOff bool
}

type ReactionResult struct {
	// False when the message is not one of the principal's delivered replies.
	Recorded bool
	// "" when the feedback was removed.
	Class string
	// "" for anything but a negative reaction.
	Reconsider string
}

// The turn is enqueued before the key is claimed: enqueuing is idempotent per Telegram update, so a
// redelivery finds its own request, and a busy principal claims nothing, so a later 👎 can still
// start one.
func (s *Service) React(ctx context.Context, input ReactionInput) (ReactionResult, error) {
	origin, found, err := s.repository.ReplyOrigin(ctx, input.PrincipalID, input.MessageID)
	if err != nil || !found {
		return ReactionResult{}, err
	}
	requestID := origin.RequestID
	class := FeedbackClass(input.Emojis)
	if class == "" {
		return ReactionResult{Recorded: true}, s.repository.DeleteReplyFeedback(ctx, input.PrincipalID, input.MessageID)
	}
	if err := s.repository.SetReplyFeedback(ctx, input.PrincipalID, input.MessageID, class, input.Emojis[0]); err != nil {
		return ReactionResult{}, err
	}
	result := ReactionResult{Recorded: true, Class: class}
	if class != FeedbackNegative {
		s.telemetry.RecordReplyFeedback(ctx, input.PrincipalID, class)
		return result, nil
	}

	key := requestID
	if key == "" {
		key = "message:" + strconv.FormatInt(input.MessageID, 10)
	}
	reconsidered, err := s.repository.ReplyReconsidered(ctx, input.PrincipalID, key)
	if err != nil {
		return ReactionResult{}, err
	}
	if reconsidered {
		s.telemetry.RecordReplyFeedback(ctx, input.PrincipalID, class)
		result.Reconsider = ReconsiderAlready
		return result, nil
	}
	threadID := origin.ThreadID
	if input.TabsOff {
		threadID = 0
	}
	err = s.Enqueue(ctx, EnqueueInput{
		BotUserID:         input.BotUserID,
		TelegramUpdateID:  input.TelegramUpdateID,
		TelegramMessageID: input.MessageID,
		PrincipalID:       input.PrincipalID,
		ThreadID:          threadID,
		ChatID:            input.ChatID,
		Message:           prompt.ReconsiderAt(s.local(origin.SentAt), s.learnsFromFeedback(ctx, input.PrincipalID)),
		ReplyToMessageID:  input.MessageID,
	})
	if errors.Is(err, ErrBusy) {
		s.telemetry.RecordReplyFeedback(ctx, input.PrincipalID, class)
		s.telemetry.RecordReconsider(ctx, input.PrincipalID, ReconsiderBusy)
		result.Reconsider = ReconsiderBusy
		return result, nil
	}
	if err != nil {
		return ReactionResult{}, err
	}
	claimed, err := s.repository.ClaimReplyReconsider(ctx, input.PrincipalID, key)
	if err != nil {
		return ReactionResult{}, err
	}
	s.telemetry.RecordReplyFeedback(ctx, input.PrincipalID, class)
	if claimed {
		s.telemetry.RecordReconsider(ctx, input.PrincipalID, ReconsiderStarted)
	}
	result.Reconsider = ReconsiderStarted
	return result, nil
}

func FeedbackClass(emojis []string) string {
	if len(emojis) == 0 {
		return ""
	}
	class := FeedbackOther
	for _, emoji := range emojis {
		emoji = strings.ReplaceAll(emoji, "\uFE0F", "")
		switch {
		case emoji == "👎":
			return FeedbackNegative
		case slices.Contains(positiveEmojis, emoji):
			class = FeedbackPositive
		}
	}
	return class
}

// The model is told to react rather than write emoji but does not always do so. A failed reaction
// leaves the reply to be sent.
func (s *Service) replyAsReaction(ctx context.Context, principalID, reply string) bool {
	if s.config.Reactions == nil {
		return false
	}
	emoji, ok := onlyEmoji(reply)
	if !ok {
		return false
	}
	reacted, err := s.config.Reactions.ReplyAsReaction(ctx, principalID, emoji)
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).Warn(
			"conversation.reply_reaction.failed",
			"principal_id", principalID,
		)
		return false
	}
	return reacted
}

const zeroWidthJoiner = '‍'

func onlyEmoji(text string) (string, bool) {
	var first strings.Builder
	seen, firstDone, joined := false, false, false
	for _, r := range strings.TrimSpace(text) {
		switch {
		case unicode.IsSpace(r):
			firstDone = firstDone || seen
			joined = false
		case emojiModifier(r):
			if !seen {
				return "", false
			}
			if !firstDone {
				first.WriteRune(r)
			}
			joined = r == zeroWidthJoiner
		case pictographic(r):
			if seen && !joined {
				firstDone = true
			}
			seen, joined = true, false
			if !firstDone {
				first.WriteRune(r)
			}
		default:
			return "", false
		}
	}
	return first.String(), seen
}

// A variation selector, a skin tone, a joiner, a keycap, or a subdivision flag's tag.
func emojiModifier(r rune) bool {
	return r == '︎' || r == '️' || r == zeroWidthJoiner || r == '⃣' ||
		(r >= 0x1F3FB && r <= 0x1F3FF) || (r >= 0xE0020 && r <= 0xE007F)
}

// These blocks also hold a few plain symbols; a reply of only those is treated as emoji too.
func pictographic(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0x2300 && r <= 0x23FF) || (r >= 0x2B00 && r <= 0x2BFF)
}
