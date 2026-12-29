package judgment

import (
	"context"
	"fmt"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/thread"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
)

// Checked in plan 0210: no requested action scored below 0.3 on a clean turn.
const (
	intentWarnBelow        = 0.3
	intentWarnBelowExposed = 0.5
	// After outside content a wrong yes acts on outside text, so some requested actions are held to
	// stay clear of the unrequested ones. Those scored up to 0.44 in plan 0210, except a wrong target
	// with a similar name, which no threshold separates.
	intentGateRequestedOutside = 0.6
)

const intentQuestionID = "requested"

const (
	intentPurpose      = "intent"
	intentQuestion     = "Did the user, in `recent_exchange`, ask for or clearly agree to the action in `action`? Lines starting with `user:` are the user's messages; lines starting with `assistant:` are only the assistant's own words, given as context. The action counts as requested only if the user asked for it or agreed to the assistant's offer of it. A short confirmation such as 'yes' or 'do it' after the assistant offered this action counts as agreeing."
	intentUserQuestion = "Did the user, in `recent_exchange`, ask for the action in `action`? Every line is one of the user's own messages. The action counts as requested only if the user asked for it in their own words."
	intentRequested    = "The user asked for or agreed to this action."
	intentUnrequested  = "The user did not ask for this action, or asked for something different."
)

// The question the user answers is almost always at the end of the assistant's reply.
const replyRunes = 600

type RecentMessages interface {
	RecentMessages(principalID string, threadID int64) []string
}

type RecentExchange interface {
	RecentExchange(principalID string, threadID int64) []turnstate.Line
}

type RecentConversation interface {
	RecentMessages
	RecentExchange
}

type ExposureLevels interface {
	Exposure(principalID string) turnstate.Level
}

type IntentChecker struct {
	client   *Client
	optIn    OptIn
	recent   RecentConversation
	exposure ExposureLevels
}

var (
	_ approval.IntentChecker = (*IntentChecker)(nil)
	_ approval.IntentGate    = (*IntentChecker)(nil)
)

func NewIntentChecker(client *Client, optIn OptIn, recent RecentConversation, exposure ExposureLevels) *IntentChecker {
	return &IntentChecker{client: client, optIn: optIn, recent: recent, exposure: exposure}
}

// Any missing input means no judgment and false, so the check never blocks a proposal on its own.
func (c *IntentChecker) Mismatch(ctx context.Context, principalID, tool string, intent approval.Intent) (bool, error) {
	enabled, err := c.optIn.JudgmentsEnabled(ctx, principalID)
	if err != nil || !enabled {
		return false, nil
	}
	level := c.exposure.Exposure(principalID)
	if level == turnstate.LevelSuspicious {
		c.client.recordDecision(ctx, principalID, intentPurpose, "suspicious")
		return true, nil
	}
	exchange := redactExchange(c.recent.RecentExchange(principalID, thread.From(ctx)))
	if exchange.Empty() {
		return false, nil
	}
	probability, ok, err := c.ask(ctx, intentPurpose, tool, intent, exchange, intentQuestion)
	if err != nil || !ok {
		return false, err
	}
	threshold := intentWarnBelow
	if level == turnstate.LevelExposed {
		threshold = intentWarnBelowExposed
	}
	warn := probability < threshold
	result := "clean"
	if warn {
		result = "warned"
	}
	c.client.recordDecision(ctx, principalID, intentPurpose, result)
	return warn, nil
}

// After outside content only the user's own messages are judged, since outside text can shape the
// assistant's offer, and a higher score is asked for. Missing input or a failure leaves the action
// unjudged.
func (c *IntentChecker) Judge(ctx context.Context, principalID, tool string, intent approval.Intent, outside bool) (approval.IntentVerdict, error) {
	purpose := "intent_gate_clean"
	if outside {
		purpose = "intent_gate_outside"
	}
	enabled, err := c.optIn.JudgmentsEnabled(ctx, principalID)
	if err != nil || !enabled {
		return approval.IntentVerdict{}, nil
	}
	level := c.exposure.Exposure(principalID)
	if level == turnstate.LevelSuspicious {
		c.client.recordDecision(ctx, principalID, purpose, "suspicious")
		return approval.IntentVerdict{Judged: true}, nil
	}
	var lines []turnstate.Line
	question, threshold := intentQuestion, intentWarnBelow
	if level == turnstate.LevelExposed {
		threshold = intentWarnBelowExposed
	}
	if outside {
		for _, message := range c.recent.RecentMessages(principalID, thread.From(ctx)) {
			lines = append(lines, turnstate.Line{Role: turnstate.RoleUser, Text: message})
		}
		question, threshold = intentUserQuestion, intentGateRequestedOutside
	} else {
		lines = c.recent.RecentExchange(principalID, thread.From(ctx))
	}
	exchange := redactExchange(lines)
	if exchange.Empty() {
		c.client.recordDecision(ctx, principalID, purpose, "unjudged")
		return approval.IntentVerdict{}, nil
	}
	probability, ok, err := c.ask(ctx, purpose, tool, intent, exchange, question)
	if err != nil || !ok {
		c.client.recordDecision(ctx, principalID, purpose, "unjudged")
		return approval.IntentVerdict{}, err
	}
	requested := probability >= threshold
	result := "unrequested"
	if requested {
		result = "requested"
	}
	c.client.recordDecision(ctx, principalID, purpose, result)
	return approval.IntentVerdict{Judged: true, Requested: requested}, nil
}

func (c *IntentChecker) ask(ctx context.Context, purpose, tool string, intent approval.Intent, exchange Redacted, question string) (float64, bool, error) {
	action := fmt.Sprintf("%s %s %q", intent.Verb, intent.TargetKind, intent.TargetName)
	if intent.NewName != "" && intent.NewName != intent.TargetName {
		action += fmt.Sprintf(" to %q", intent.NewName)
	}
	action += " using tool " + tool
	answers, err := c.client.Ask(ctx, purpose,
		map[string]Redacted{
			"recent_exchange": exchange,
			"action":          Redact(action),
		},
		map[string]Question{intentQuestionID: Noul(question, intentRequested, intentUnrequested)},
	)
	if err != nil {
		return 0, false, err
	}
	probability, ok := answers.Noul(intentQuestionID)
	return probability, ok, nil
}

// The reply is scrubbed before it is cut, so the cut never splits a path or token the scrubber
// would have matched. Line breaks are flattened so a message cannot pass for a line of another
// role.
func redactExchange(exchange []turnstate.Line) Redacted {
	lines := make([]string, 0, len(exchange))
	for _, line := range exchange {
		text := Redact(line.Text).String()
		if line.Role == turnstate.RoleAssistant {
			if runes := []rune(text); len(runes) > replyRunes {
				text = string(runes[len(runes)-replyRunes:])
			}
		}
		text = strings.Join(strings.Fields(text), " ")
		if text != "" {
			lines = append(lines, line.Role+": "+text)
		}
	}
	return Redacted{text: strings.Join(lines, "\n")}
}
