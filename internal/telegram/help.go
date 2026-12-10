package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	toolAppHelp = "app_help"

	helpTopicSettings  = "settings"
	helpTopicCommands  = "commands"
	helpTopicJobs      = "jobs"
	helpTopicWebSearch = "web_search"

	helpGuidance = "App help: for any question about this assistant itself, such as how to connect or turn on an integration, what a /settings page or button does, how /jobs or /memory work, or how web search works, call app_help with the topic and answer from what it returns, naming the exact buttons; never describe setup steps from general knowledge. " +
		"Clear requests to change a scheduled job, reminder, watch, saved route, collection, collection record, project, memory instruction, or Notion property are done at once and shown with an Undo button that works for 24 hours; changes made after reading outside content, such as a web page or an email, still ask for Confirm first, except a scheduled job or watch the user clearly asked for when safety checks are on. " +
		"When a web search is waiting for the user's confirmation, say so once, plainly; do not reword the query to get around it."
)

const webSearchHelp = "Web search is offered while web access is on for the user in /settings › Everyday tools. " +
	"Once the conversation has read content from outside the household, such as a web page or an email, each query is checked before it is sent out. " +
	"An ordinary question searches as usual. A query that contains a web address, a host name, an email address, a number or token, or a file path, or that does not look like part of the user's request, " +
	"is shown to the user as \"Search the web for: ...\" with Confirm and Reject buttons and runs only after Confirm, once; searching again afterwards with exactly the same query is allowed. " +
	"If that content looked like an attempt to instruct the assistant, every search needs confirmation. " +
	"Scheduled jobs and background tasks have no one to ask, so such a search is skipped there. /new starts a fresh conversation that has read nothing yet, so its searches run freely until it does."

// pressMessages are what a button sends as a message of its own, such as sign-in steps, keyed by
// the button's callback data.
var pressMessages = map[string]func(context.Context) string{
	notionSectionPrefix + ":" + notionConnectAction:     func(ctx context.Context) string { return NotionConnectInstructions.Format(ctx) },
	googleSectionPrefix + ":" + googleConnectAction:     func(ctx context.Context) string { return googleSignInSteps.Format(ctx) + googleLinkFollows.Format(ctx) },
	personalCallback(personalSetVerb, personal.Email):   personalAsk(personal.Email),
	personalCallback(personalSetVerb, personal.Phone):   personalAsk(personal.Phone),
	personalCallback(personalSetVerb, personal.Address): personalAsk(personal.Address),
}

// Help is the app_help tool: this app's own instructions for a principal, rendered from the same
// settings pages and command list the principal sees, so they cannot drift from the app.
func (s *Service) Help() tools.Provider { return helpProvider{service: s} }

type helpProvider struct {
	service *Service
}

var _ tools.Provider = helpProvider{}

func (h helpProvider) Contribute(_ context.Context, principalID string) (tools.Contribution, error) {
	topics := h.topics(principalID)
	encoded, err := json.Marshal(topics)
	if err != nil {
		return tools.Contribution{}, err
	}
	return tools.Contribution{Guidance: helpGuidance, Definitions: []tools.Definition{{
		Name:        toolAppHelp,
		Description: "Read this app's own help on one topic: what the user's /settings page for it shows right now and the buttons on it, the chat commands, scheduled jobs, or how web search works.",
		Risk:        tools.RiskRead,
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"topic":{"type":"string","enum":` + string(encoded) + `,"description":"settings for the overview, commands for the chat commands, jobs for reminders and scheduled jobs, web_search for how web search is checked, or an integration or settings section by name."}},` +
			`"required":["topic"],"additionalProperties":false}`),
	}}}, nil
}

func (h helpProvider) topics(principalID string) []string {
	topics := []string{helpTopicSettings, helpTopicCommands}
	if h.service.schedules != nil {
		topics = append(topics, helpTopicJobs)
	}
	topics = append(topics, helpTopicWebSearch)
	for _, section := range sectionsFor(h.service.sections, principalID) {
		if topic := helpTopicOf(section); topic != "" {
			topics = append(topics, topic)
		}
	}
	return topics
}

func (h helpProvider) Execute(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	if call.Name != toolAppHelp {
		return tools.Result{Text: "unknown help tool", IsError: true}, nil
	}
	var arguments struct {
		Topic string `json:"topic"`
	}
	if err := tools.DecodeArguments(call.Arguments, &arguments); err != nil || !slices.Contains(h.topics(principalID), arguments.Topic) {
		return tools.Result{Text: "topic must be one of " + strings.Join(h.topics(principalID), ", "), IsError: true}, nil
	}
	text, err := h.service.helpText(ctx, principalID, arguments.Topic)
	if err != nil {
		return tools.Result{}, err
	}
	return tools.Result{Text: text}, nil
}

func (s *Service) helpText(ctx context.Context, principalID, topic string) (string, error) {
	sections := sectionsFor(s.sections, principalID)
	var builder strings.Builder
	switch topic {
	case helpTopicSettings:
		text, keyboard, err := renderSettings(ctx, principalID, sections, settingsRootPage, "")
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&builder, "The user sends /settings and sees:\n%s\nButtons, each opening a group: %s", text, buttonTexts(ctx, keyboard))
	case helpTopicCommands:
		builder.WriteString("Chat commands:" + commandList(s.botCommands(locale.From(ctx))) + "\nNot in the menu but answered when typed:" + commandList(menuCommands(locale.From(ctx), typedCommands)))
	case helpTopicJobs:
		fmt.Fprintf(&builder, "/jobs: %s. It lists reminders, scheduled jobs, watches, and saved routes. Each job and reminder has buttons there to pause, resume, run now, or delete it; a watch has pause, resume, and delete, and a saved route has delete.\n%s\n%s", jobsDescription(s.botCommands(locale.From(ctx))), NoJobsReply.Format(ctx), SchedulePrivacyLine.Format(ctx))
	case helpTopicWebSearch:
		builder.WriteString(webSearchHelp)
	default:
		for _, section := range sections {
			if helpTopicOf(section) != topic {
				continue
			}
			summary, err := section.summary(ctx, principalID)
			if err != nil {
				return "", err
			}
			page := settingsPageOf(sections, section.prefix())
			text, keyboard, err := renderSettings(withHelpView(ctx), principalID, sections, page, "")
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&builder, "Where: send /settings, then %s.\nThat page shows the user now:\n%s\nButtons on it: %s", pathTo(ctx, page, summary.name), text, buttonTexts(ctx, keyboard))
			for _, row := range keyboard {
				for _, button := range row {
					if message, found := pressMessages[button.CallbackData]; found {
						fmt.Fprintf(&builder, "\nPressing %s sends: %s", button.Text, message(ctx))
					}
				}
			}
			if section.prefix() == modelSectionPrefix {
				fmt.Fprintf(&builder, "\n%s", modelCommandHelp.Format(ctx))
			}
			if section.prefix() == memorySectionPrefix {
				fmt.Fprintf(&builder, "\n%s", MemoryPrivacyLine.Format(ctx))
			}
			if section.prefix() == mcpSectionPrefix {
				fmt.Fprintf(&builder, "\n%s", ServicesHelp)
			}
			if section.prefix() == parcelsSectionPrefix {
				fmt.Fprintf(&builder, "\n%s", ParcelsHelp)
			}
			if section.prefix() == tripsSectionPrefix {
				fmt.Fprintf(&builder, "\n%s", TripsTabHelp)
			}
		}
	}
	return builder.String(), nil
}

// helpTopicOf is the app_help topic a section's page answers, or "" for none; the page itself
// supplies the help text.
func helpTopicOf(section Section) string {
	if help, ok := section.(helpSection); ok {
		return help.helpTopic()
	}
	return ""
}

// pathTo names the buttons that lead from the overview to a section's page.
func pathTo(ctx context.Context, page, sectionName string) string {
	groupID, sectionPrefix, _ := strings.Cut(page, ".")
	for _, group := range settingsGroups {
		if group.id != groupID {
			continue
		}
		if sectionPrefix != "" {
			return fmt.Sprintf("press %q, then %q", group.titleIn(ctx), sectionName)
		}
		return fmt.Sprintf("press %q", group.titleIn(ctx))
	}
	return "look at the overview"
}

func buttonTexts(ctx context.Context, keyboard InlineKeyboard) string {
	var texts []string
	for _, row := range keyboard {
		for _, button := range row {
			if button.CallbackData == labelCallbackData || button.Text == settingsBackLabel(ctx) {
				continue
			}
			texts = append(texts, button.Text)
		}
	}
	if len(texts) == 0 {
		return "none"
	}
	return strings.Join(texts, " | ")
}

func jobsDescription(commands []BotCommand) string {
	for _, command := range commands {
		if command.Command == "jobs" {
			return command.Description
		}
	}
	return ""
}
