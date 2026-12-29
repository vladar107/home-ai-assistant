package telegram

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
)

// A run is what a user sent or forwarded in one go, which becomes one turn.

const runSeparator = "\n\n"

// Only a typed or forwarded message with nothing else to it can join. A caption or text that starts
// with "/" stands alone, since /restore is read from a caption. So does the user's own recording,
// which is a whole message of its own.
func joinsRun(update Update) bool {
	if !newPrivateMessage(update) {
		return false
	}
	message := update.Message
	if message.Location != nil || message.Venue != nil || isRecording(message) && !message.Forwarded() {
		return false
	}
	body := strings.TrimSpace(messageBody(message))
	return !strings.HasPrefix(body, "/") && (body != "" || carriesFile(message))
}

func isRecording(message *Message) bool {
	return message.Voice != nil || message.Audio != nil
}

// Files the model cannot be given count too, so one of them in an album does not split it.
func carriesFile(message *Message) bool {
	return len(message.Photo) > 0 || message.Document != nil || message.Video != nil || message.Animation != nil ||
		message.VideoNote != nil || message.Sticker != nil || isRecording(message)
}

func isOwnText(message *Message) bool {
	return !message.Forwarded() && !carriesFile(message)
}

// Telegram sends an album as one message per photo, and a comment typed while forwarding as a text
// before the forwarded messages, and it may split either between batches. Fetching again from the
// same offset confirms nothing.
func (s *Service) settleRun(ctx context.Context, offset int64, updates []Update) []Update {
	if s.conversation == nil {
		return updates
	}
	deadline := time.Now().Add(maximumMediaQuiets * s.mediaQuiet)
	for time.Now().Before(deadline) {
		last, found := newestUpdate(updates)
		if !found || last.UpdateID < offset || !joinsRun(last) {
			return updates
		}
		principalID := s.mergingPrincipal(ctx, last.Message.From)
		if principalID == "" || s.standsAlone(ctx, principalID, last.Message) {
			return updates
		}
		quiet := s.mediaQuiet
		if isOwnText(last.Message) {
			quiet /= textQuietShare
		}
		if !waitForRetry(ctx, min(quiet, time.Until(deadline))) {
			return updates
		}
		grown, err := s.client.GetUpdates(ctx, offset)
		if err != nil {
			return updates
		}
		newest, found := newestUpdate(grown)
		if !found || newest.UpdateID <= last.UpdateID {
			return updates
		}
		updates = grown
	}
	return updates
}

func newestUpdate(updates []Update) (Update, bool) {
	if len(updates) == 0 {
		return Update{}, false
	}
	return slices.MaxFunc(updates, func(left, right Update) int {
		return cmp.Compare(left.UpdateID, right.UpdateID)
	}), true
}

type runSize struct {
	ownRunes       int
	forwardedRunes int
	fileBytes      int64
}

func (r *runSize) add(message *Message) {
	r.fileBytes += mediaBytes(message)
	runes := utf8.RuneCountInString(messageBody(message))
	if runes == 0 {
		return
	}
	target := &r.ownRunes
	if message.Forwarded() {
		target = &r.forwardedRunes
	}
	if *target > 0 {
		runes += len(runSeparator)
	}
	*target += runes
}

func (r *runSize) fits() bool {
	return r.ownRunes <= conversation.MaximumMessageRunes &&
		r.forwardedRunes <= conversation.MaximumForwardedRunes &&
		r.fileBytes <= maximumRunBytes
}

// A guarded text or caption stands alone, because a secret guard only recognizes a token sent as
// the whole message. So does every message of a sender an intake is waiting for, so the intake is
// offered each as it was sent.
func (s *Service) mergeRun(ctx context.Context, pending []Update, retryCap int64) ([]Update, int) {
	first := pending[0]
	if !joinsRun(first) {
		return pending[:1], 1
	}
	members := []Update{first}
	var size runSize
	size.add(first.Message)
	principalID := ""
	consumed := 1
	for ; consumed < len(pending); consumed++ {
		candidate := pending[consumed]
		last := members[len(members)-1]
		if candidate.UpdateID == last.UpdateID {
			continue
		}
		if !joinsRun(candidate) || last.UpdateID <= retryCap && candidate.UpdateID > retryCap {
			break
		}
		message := candidate.Message
		if message.From.ID != first.Message.From.ID || message.Chat.ID != first.Message.Chat.ID ||
			message.MessageThreadID != first.Message.MessageThreadID {
			break
		}
		// Every message of an album sent as a reply names the same target.
		if target := repliedTo(message); target != 0 && target != repliedTo(first.Message) {
			break
		}
		if size.add(message); !size.fits() {
			break
		}
		if principalID == "" {
			principalID = s.mergingPrincipal(ctx, first.Message.From)
			if principalID == "" || s.standsAlone(ctx, principalID, first.Message) {
				return pending[:1], 1
			}
		}
		if s.standsAlone(ctx, principalID, message) {
			break
		}
		members = append(members, candidate)
	}
	return members, consumed
}

func (s *Service) standsAlone(ctx context.Context, principalID string, message *Message) bool {
	body := messageBody(message)
	if body == "" && !isRecording(message) {
		return false
	}
	return s.awaitsMessage(principalID) || s.guardSecrets(ctx, principalID, body).handled
}

// The merged update carries the first message's reply target, so the turn resumes where the run
// began.
func mergeUpdates(members []Update) Update {
	last := members[len(members)-1]
	messages := make([]*Message, len(members))
	for i, member := range members {
		messages[i] = member.Message
	}
	merged := &Message{
		MessageID:       last.Message.MessageID,
		MessageThreadID: last.Message.MessageThreadID,
		From:            last.Message.From,
		Chat:            last.Message.Chat,
		Date:            last.Message.Date,
		ReplyToMessage:  members[0].Message.ReplyToMessage,
	}
	if slices.ContainsFunc(messages, func(message *Message) bool { return !isOwnText(message) }) {
		merged.joined = messages
	} else {
		texts := make([]string, len(messages))
		for i, message := range messages {
			texts[i] = message.Text
		}
		merged.Text = strings.Join(texts, runSeparator)
	}
	return Update{UpdateID: last.UpdateID, Message: merged}
}

// What a turn is given, with the user's own words apart from forwarded ones.
type turnParts struct {
	own          string
	forwarded    string
	hasForwarded bool
	files        []attachment.Incoming
	// Names what was left out and why.
	skipped string
	guarded []guardedMessage
}

type guardedMessage struct {
	message *Message
	result  interception
}

func (p *turnParts) add(message *Message, text string) {
	target := &p.own
	if message.Forwarded() {
		p.hasForwarded = true
		target = &p.forwarded
	}
	if text == "" {
		return
	}
	if *target != "" {
		*target += runSeparator
	}
	*target += text
}

func (p *turnParts) empty() bool {
	return strings.TrimSpace(p.own) == "" && strings.TrimSpace(p.forwarded) == "" && len(p.files) == 0
}

func (s *Service) processRun(ctx context.Context, bot Bot, updateID int64, message *Message, principalID string) (processingResult, string, error) {
	if s.conversation == nil {
		return processingResult{event: "telegram.update.ignored", reason: "unhandled_text", principalID: principalID}, "", nil
	}
	parts, failure, err := s.gatherRun(ctx, principalID, message.joined)
	if err != nil {
		return processingResult{}, failure, err
	}
	result := processingResult{event: "telegram.message.intercepted", reason: "transcript_guard", principalID: principalID}
	switch {
	case !parts.empty():
		result, failure, err = s.enqueueTurn(ctx, bot, updateID, message, principalID, parts)
	case parts.skipped != "":
		result, failure, err = s.sendMediaReply(ctx, message, principalID, "refused", parts.skipped)
	}
	if failure != "" {
		return processingResult{}, failure, err
	}
	// Last and not retried, because a retry would transcribe every recording of the run again.
	for _, guarded := range parts.guarded {
		outcome, _, err := s.finishInterception(ctx, guarded.message, principalID, guarded.result)
		if err = cmp.Or(err, outcome.err); err != nil {
			s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.run.guard_note_failed", "principal_id", principalID, "reason", guarded.result.reason, "error", err)
		}
	}
	return result, "", nil
}

func (s *Service) gatherRun(ctx context.Context, principalID string, messages []*Message) (turnParts, string, error) {
	var parts turnParts
	var size runSize
	texts := make([]string, len(messages))
	names, refusals := make([]string, len(messages)), make([]string, len(messages))
	total := 0
	for i, message := range messages {
		texts[i] = messageBody(message)
		size.add(message)
		if !carriesFile(message) {
			continue
		}
		total++
		if isRecording(message) && s.transcriber != nil {
			continue
		}
		files, name, refusal, err := s.fetchMedia(ctx, message)
		if err != nil {
			return turnParts{}, "fetch_media", err
		}
		names[i], refusals[i] = name, refusal
		parts.files = append(parts.files, files...)
	}
	// Transcribed only once every file is here, so a download that is tried again does not spend the
	// subscription on the same recordings again.
	for i, message := range messages {
		item, found := voiceRecording(message)
		if !found || s.transcriber == nil {
			continue
		}
		names[i] = recordingName.Format(ctx)
		transcript, refusal, _, err := s.transcribe(ctx, principalID, item)
		if err != nil {
			return turnParts{}, "transcribe_voice", err
		}
		if refusal != "" {
			refusals[i] = refusal
			continue
		}
		if guarded := s.guardSecrets(ctx, principalID, transcript); guarded.handled {
			texts[i] = ""
			parts.guarded = append(parts.guarded, guardedMessage{message, guarded})
			continue
		}
		text, refusal, _ := voiceTurn(ctx, transcript, message.Caption)
		if refusal != "" {
			refusals[i] = refusal
			continue
		}
		grown := size
		grown.forwardedRunes += len(runSeparator) + utf8.RuneCountInString(text) - utf8.RuneCountInString(message.Caption)
		if !grown.fits() {
			refusals[i] = TranscriptTooLongReply.Format(ctx)
			continue
		}
		texts[i], size = text, grown
	}

	var skipped []string
	position := 0
	for i, message := range messages {
		parts.add(message, texts[i])
		if carriesFile(message) {
			position++
		}
		switch {
		case refusals[i] == "":
		case total == 1:
			skipped = append(skipped, refusals[i])
		default:
			skipped = append(skipped, skippedFileLine.Format(ctx, position, total, clip.Runes(names[i], maximumSkippedNameRunes), refusals[i]))
		}
	}
	parts.skipped = strings.Join(skipped, "\n")
	return parts, "", nil
}
