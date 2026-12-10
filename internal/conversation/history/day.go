package history

import (
	"context"
	"sort"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
)

// turnSlack is longer than any chat turn runs.
const turnSlack = time.Hour

// Day is what the principal and the assistant said in chat on one local day, in time order across
// conversations, with only the text of clean provenance kept.
type Day struct {
	Messages []DayMessage
	// LeftOut holds when each reply of the day was recorded that was left out because its turn came
	// after the conversation read third-party or private content.
	LeftOut []time.Time
}

// DayMessage is one kept message: the user's own text, or a reply from a turn that started before
// its conversation read third-party or private content.
type DayMessage struct {
	ConversationID string
	// User is true for what the user wrote or said, false for the assistant's reply.
	User bool
	At   time.Time
	Text string
}

// Day reads the principal's chat conversations on the local calendar day that day falls on in its
// own location, from that midnight to the next. Only conversations the store knows are read, so the
// session files of scheduled runs, tasks, and checks never are. The user's messages are kept
// throughout, except forwarded ones and those holding nothing but what the application added. A
// conversation's replies are kept only from turns that started before its mark, the first time it
// read third-party content, household tool results included, or private content: the marked turn
// starts at the last user message at or before the mark, and every reply after that message is
// left out, even one recorded before the mark.
func (s *Service) Day(ctx context.Context, principalID string, day time.Time) (Day, error) {
	location := day.Location()
	year, month, date := day.Date()
	start := time.Date(year, month, date, 0, 0, 0, 0, location)
	end := time.Date(year, month, date+1, 0, 0, 0, 0, location)

	sessions, err := s.sessions.ConversationSessions(ctx, principalID, maximumSessions)
	if err != nil {
		return Day{}, err
	}
	var result Day
	for _, session := range sessions {
		// Sessions come newest activity first. A session's activity is when its last request was
		// queued, which a turn's messages can follow by up to a turn's length, so a turn that ran past
		// midnight is still read.
		if session.LastActive.Before(start.Add(-turnSlack)) {
			break
		}
		var recorded []message
		if err := s.entries(ctx, principalID, session.RuntimeSessionID, true, func(current message) bool {
			recorded = append(recorded, current)
			return true
		}); err != nil {
			return Day{}, err
		}
		cut := markedTurn(recorded, session)
		for index, current := range recorded {
			if current.at.IsZero() || current.at.Before(start) || !current.at.Before(end) {
				continue
			}
			switch {
			case current.role == roleUser:
				if current.text == "" || current.forwarded {
					continue
				}
			case index > cut:
				result.LeftOut = append(result.LeftOut, current.at.In(location))
				continue
			}
			result.Messages = append(result.Messages, DayMessage{
				ConversationID: session.ID,
				User:           current.role == roleUser,
				At:             current.at.In(location),
				Text:           current.text,
			})
		}
	}
	sort.SliceStable(result.Messages, func(i, j int) bool {
		return result.Messages[i].At.Before(result.Messages[j].At)
	})
	return result, nil
}

// markedTurn returns the index of the user message that started the turn during which the session
// first read third-party or private content; replies after it are left out. It is past the last
// message when the session read none, and -1 when the mark precedes every user message. A user
// message with no recorded time cannot be placed against the mark, so it never moves the cut later.
func markedTurn(recorded []message, session conversation.SessionRecord) int {
	mark := session.ExposedAt
	if mark.IsZero() || !session.PrivateAt.IsZero() && session.PrivateAt.Before(mark) {
		mark = session.PrivateAt
	}
	if mark.IsZero() {
		return len(recorded)
	}
	cut := -1
	for index, current := range recorded {
		if current.role == roleUser && !current.at.IsZero() && !current.at.After(mark) {
			cut = index
		}
	}
	return cut
}
