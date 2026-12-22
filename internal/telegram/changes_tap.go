package telegram

import (
	"context"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
)

const (
	approvalCallbackPrefix = "approval:"
	// The form is approval:keep:<id>:<flags>, with one 0 or 1 per change.
	changesKeepPrefix = "approval:keep:"
	// The form is approval:read:<id>:<number>.
	changesReadPrefix = "approval:read:"
	// Twice the longest a proposal waits, which is 24 hours for the weekly review and the inbox.
	longReadMemory = 48 * time.Hour
)

func parseChangesID(text string) bool {
	if len(text) != approval.IDLength {
		return false
	}
	_, err := hex.DecodeString(text)
	return err == nil
}

func parseKeepTap(data string) (approvalID string, keep []bool, ok bool) {
	rest, found := strings.CutPrefix(data, changesKeepPrefix)
	if !found {
		return "", nil, false
	}
	approvalID, flags, found := strings.Cut(rest, ":")
	if !found || !parseChangesID(approvalID) || len(flags) == 0 || len(flags) > approval.MaximumBundleItems {
		return "", nil, false
	}
	keep = make([]bool, len(flags))
	for index, flag := range flags {
		switch flag {
		case '1':
			keep[index] = true
		case '0':
		default:
			return "", nil, false
		}
	}
	return approvalID, keep, true
}

func parseReadTap(data string) (approvalID string, number int, ok bool) {
	rest, found := strings.CutPrefix(data, changesReadPrefix)
	if !found {
		return "", 0, false
	}
	approvalID, digits, found := strings.Cut(rest, ":")
	if !found || !parseChangesID(approvalID) {
		return "", 0, false
	}
	number, err := strconv.Atoi(digits)
	if err != nil || number < 1 || number > approval.MaximumBundleItems || strconv.Itoa(number) != digits {
		return "", 0, false
	}
	return approvalID, number, true
}

// Like the proposal widget's taps, these act only from the message that shows the proposal.
func (s *Service) processChangesWidgetTap(ctx context.Context, bot Bot, updateID int64, tap press, principalID, data string) (bool, processingResult, string, error) {
	if s.approvals == nil {
		return false, processingResult{}, "", nil
	}
	if approvalID, keep, ok := parseKeepTap(data); ok {
		result, failure, err := s.processKeepTap(ctx, bot, updateID, tap, principalID, approvalID, keep)
		return true, result, failure, err
	}
	if approvalID, number, ok := parseReadTap(data); ok {
		result, failure, err := s.processReadTap(ctx, bot, tap, principalID, approvalID, number)
		return true, result, failure, err
	}
	return false, processingResult{}, "", nil
}

func (s *Service) processKeepTap(ctx context.Context, bot Bot, updateID int64, tap press, principalID, approvalID string, keep []bool) (processingResult, string, error) {
	ctx, ignored, result, failure, err := s.placeWidgetTap(ctx, bot, tap, principalID, approvalID)
	if ignored {
		return result, failure, err
	}
	result = processingResult{event: "telegram.callback.handled", principalID: principalID, command: "approval.keep"}
	current, err := s.approvals.KeepIsCurrent(ctx, principalID, approvalID, keep)
	if err != nil {
		return processingResult{}, "approval_press", err
	}
	answer := WidgetWorkingAnswer.Format(ctx)
	if !current {
		answer = approval.ProposalChanged.Format(ctx)
	}
	if err := tap.answer(ctx, answer); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, tap.failure, err
	}
	pressed, err := s.approvals.PressKept(ctx, principalID, approvalID, keep)
	if err != nil {
		return processingResult{}, "approval_press", err
	}
	if !pressed.Owned {
		result.event, result.reason = "telegram.update.ignored", "foreign_approval"
		return result, "", nil
	}
	if pressed.Ran {
		s.continueConversation(ctx, bot, updateID, tap, principalID)
	}
	shown := pressed.Shown
	if shown.Widget == approval.NotWidget {
		shown.Widget = approval.ProposalWidget
	}
	if pressed.Buttons.Confirm != "" {
		err = s.client.EditProposal(ctx, tap.chatID, tap.messageID, shown, pressed.Buttons)
	} else {
		err = s.client.EditText(ctx, tap.chatID, tap.messageID, shown)
	}
	if err != nil && isPermanentAPIError(err) {
		err = s.sendReplyChunks(ctx, tap.chatID, 0, shown.Text)
	}
	if err != nil {
		if isPermanentAPIError(err) {
			result.event, result.reason, result.err = "telegram.callback.undeliverable", "send_rejected", err
			return result, "", nil
		}
		return processingResult{}, "send_message", err
	}
	return result, "", nil
}

func (s *Service) processReadTap(ctx context.Context, bot Bot, tap press, principalID, approvalID string, number int) (processingResult, string, error) {
	ctx, ignored, result, failure, err := s.placeWidgetTap(ctx, bot, tap, principalID, approvalID)
	if ignored {
		return result, failure, err
	}
	summary, found, err := s.approvals.ChangeSummary(ctx, principalID, approvalID, number)
	if err != nil {
		return processingResult{}, "approval_change", err
	}
	if !found {
		return s.ignoreWidgetTap(ctx, tap, principalID, "unknown_change")
	}
	plain := plainWidgetText(summary)
	if err := tap.answer(ctx, plain); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, tap.failure, err
	}
	result = processingResult{event: "telegram.callback.handled", principalID: principalID, command: "approval.read"}
	key := approvalID + ":" + strconv.Itoa(number)
	if len(plain) <= widgetDataLimit || s.longReadSent(key) {
		return result, "", nil
	}
	if err := s.sendReplyChunks(ctx, tap.chatID, tap.messageID, summary); err != nil {
		if isPermanentAPIError(err) {
			result.event, result.reason, result.err = "telegram.callback.undeliverable", "send_rejected", err
			return result, "", nil
		}
		return processingResult{}, "send_message", err
	}
	s.markLongRead(key)
	return result, "", nil
}

func (s *Service) longReadSent(key string) bool {
	_, sent := s.longReads.Load(key)
	return sent
}

func (s *Service) markLongRead(key string) {
	now := time.Now()
	s.longReads.Range(func(key, sentAt any) bool {
		if now.Sub(sentAt.(time.Time)) > longReadMemory {
			s.longReads.Delete(key)
		}
		return true
	})
	s.longReads.Store(key, now)
}

func (s *Service) sendReplyChunks(ctx context.Context, chatID, replyTo int64, text string) error {
	for _, chunk := range conversation.SplitReply(text) {
		if err := s.client.SendReply(ctx, chatID, replyTo, chunk); err != nil {
			return err
		}
	}
	return nil
}
