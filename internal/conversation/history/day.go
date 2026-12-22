package history

import (
	"context"
	"sort"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
)

// turnSlack is longer than any chat turn runs.
const turnSlack = time.Hour

type Day struct {
	Messages []DayMessage
	// When each reply was recorded that was left out because its turn came after the conversation
	// read third-party or private content.
	LeftOut []time.Time
}

type DayMessage struct {
	ConversationID string
	User           bool
	At             time.Time
	Text           string
}

// Replies count only from turns that started before the conversation first read third-party or
// private content. Every reply of the marked turn is left out, even one recorded before the mark.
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
		// Sessions come newest activity first. Activity is when the last request was queued, which
		// a turn's messages can follow, so a turn that ran past midnight is still read.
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

// Past the last message when the session read none, and -1 when the mark precedes every user
// message. A message with no recorded time never moves the cut later.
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
