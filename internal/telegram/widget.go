package telegram

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	// widgetDataLimit is the most chat data Telegram keeps with a widget message, in bytes.
	widgetDataLimit = 1024
)

var (
	WidgetWorkingAnswer = locale.T("Working on it…", "Выполняется…")
	WidgetIgnoredAnswer = locale.T("This no longer does anything.", "Эта кнопка больше не действует.")

	widgetTooManyTaps = locale.T("Too many taps; wait a moment and try again.", "Слишком много нажатий; подожди немного и попробуй снова.")
	widgetNoAnswer    = locale.T("No answer came; try again.", "Ответ не пришёл; попробуй ещё раз.")
)

var widgetLanguages = []locale.Language{locale.English, locale.Russian}

var widgetLabelSets = map[widgetKind]func(language locale.Language) map[string]any{
	changesWidget: changesLabels,
	parcelWidget:  parcelLabels,
}

// The labels travel in the template because Telegram limits the data to a kilobyte. Data with no
// language is drawn in English, so a widget sent before a language existed keeps working.
func widgetLabels(kind widgetKind) string {
	labels := make(map[string]map[string]any, len(widgetLanguages))
	for _, language := range widgetLanguages {
		set := map[string]any{
			"working":  WidgetWorkingAnswer.In(language),
			"ignored":  WidgetIgnoredAnswer.In(language),
			"tooMany":  widgetTooManyTaps.In(language),
			"noAnswer": widgetNoAnswer.In(language),
		}
		if own := widgetLabelSets[kind]; own != nil {
			maps.Copy(set, own(language))
		}
		labels[language.String()] = set
	}
	// The default escaping keeps a closing tag out of the script the labels are written into.
	encoded, err := json.Marshal(labels)
	if err != nil {
		panic(fmt.Sprintf("widget %s labels: %v", kind, err))
	}
	return string(encoded)
}

func widgetLanguage(language locale.Language) string {
	if language == locale.English {
		return ""
	}
	return language.String()
}

// A widget message keeps the program it was sent with, so a kind's data must stay readable by the
// views already sent.
type widgetKind string

const (
	proposalWidget widgetKind = "proposal"
	changesWidget  widgetKind = "changes"
	parcelWidget   widgetKind = "parcel"
)

//go:embed widgets
var widgetFiles embed.FS

// No part of a template comes from a conversation.
var widgetTemplates = map[widgetKind]string{
	proposalWidget: composeWidget(proposalWidget),
	changesWidget:  composeWidget(changesWidget),
	parcelWidget:   composeWidget(parcelWidget),
}

// A view's script runs inside the base's script, which expects it to define draw(data).
func composeWidget(kind widgetKind) string {
	read := func(name string) string {
		content, err := widgetFiles.ReadFile("widgets/" + name)
		if err != nil {
			panic(fmt.Sprintf("widget %s: %v", kind, err))
		}
		return string(content)
	}
	base := read("base.html")
	slots := []struct{ marker, extension string }{{"{{styles}}", ".css"}, {"{{markup}}", ".html"}, {"{{script}}", ".js"}}
	replacements := make([]string, 0, 2*len(slots)+2)
	if strings.Count(base, "{{labels}}") != 1 {
		panic("widget base must hold {{labels}} once")
	}
	replacements = append(replacements, "{{labels}}", widgetLabels(kind))
	for _, slot := range slots {
		if strings.Count(base, slot.marker) != 1 {
			panic(fmt.Sprintf("widget base must hold %s once", slot.marker))
		}
		part := read(string(kind) + slot.extension)
		// A closing tag inside a view's styles or script would end the base's block early.
		if lower := strings.ToLower(part); slot.extension != ".html" && (strings.Contains(lower, "</script") || strings.Contains(lower, "</style")) {
			panic(fmt.Sprintf("widget %s%s must not hold a closing script or style tag", kind, slot.extension))
		}
		replacements = append(replacements, slot.marker, strings.TrimSuffix(part, "\n"))
	}
	return strings.NewReplacer(replacements...).Replace(base)
}

func plainWidgetText(text string) string {
	return captionText(renderMarkup(text))
}

func marshalWidgetData(data any) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	// A widget's data is made of strings, slices, and structs of them, whose encoding cannot fail.
	_ = encoder.Encode(data)
	return strings.TrimSuffix(encoded.String(), "\n")
}

func longestFit(most int, fits func(limit int) bool) int {
	if !fits(0) {
		return -1
	}
	low, high := 0, most
	for low < high {
		middle := (low + high + 1) / 2
		if fits(middle) {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return low
}

// Cutting the middle keeps both the start of a proposal and the status line at its end readable.
func clipMiddle(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 0 {
		return ""
	}
	tail := (limit - 1) / 3
	head := limit - 1 - tail
	return strings.TrimRightFunc(string(runes[:head]), unicode.IsSpace) + "…" + strings.TrimLeftFunc(string(runes[len(runes)-tail:]), unicode.IsSpace)
}

func widgetCaption(line string) (caption string, plain bool) {
	shown := captionText(renderMarkup(line))
	if utf16Length(shown) <= captionLimit {
		return line, false
	}
	longest := longestFit(captionLimit, func(limit int) bool {
		return utf16Length(clipMiddle(shown, limit)) <= captionLimit
	})
	return clipMiddle(shown, longest), true
}

func setCaption(params url.Values, caption string, plain bool) {
	if plain {
		params.Set("caption", caption)
		params.Del("parse_mode")
		return
	}
	params.Set("caption", renderMarkup(caption))
	params.Set("parse_mode", "HTML")
}

func executeCaptioned[T any](c *Client, ctx context.Context, method string, params url.Values, line string) (T, error) {
	caption, plain := widgetCaption(line)
	setCaption(params, caption, plain)
	result, err := execute[T](c, ctx, method, params)
	if !plain && hasUnparsableEntities(err) {
		setCaption(params, captionText(renderMarkup(caption)), true)
		result, err = execute[T](c, ctx, method, params)
	}
	return result, err
}

// It never carries an inline keyboard, which makes some Telegram apps show a widget message as
// unsupported.
func (c *Client) sendWidgetWith(ctx context.Context, chatID int64, kind widgetKind, data, caption string, silent bool) (Message, error) {
	template, found := widgetTemplates[kind]
	if !found {
		return Message{}, fmt.Errorf("unknown widget kind %q", kind)
	}
	params := url.Values{
		"chat_id":       {strconv.FormatInt(chatID, 10)},
		"html":          {template},
		"chat_data":     {data},
		"allow_queries": {"true"},
	}
	if silent {
		params.Set("disable_notification", "true")
	}
	var message Message
	err := c.inTab(ctx, chatID, true, func(ctx context.Context) error {
		params.Del("message_thread_id")
		setThread(ctx, params)
		var err error
		message, err = executeCaptioned[Message](c, ctx, "sendWidget", params, caption)
		return err
	})
	return message, err
}

func (c *Client) editWidget(ctx context.Context, chatID, messageID int64, caption, data string) (bool, error) {
	params := url.Values{
		"chat_id":    {strconv.FormatInt(chatID, 10)},
		"message_id": {strconv.FormatInt(messageID, 10)},
	}
	_, captionErr := executeCaptioned[json.RawMessage](c, ctx, "editMessageCaption", params, caption)
	if isNotModified(captionErr) {
		captionErr = nil
	}
	var changed bool
	var dataErr error
	if data != "" {
		changed, dataErr = c.editWidgetData(ctx, chatID, messageID, data)
	}
	if captionErr != nil {
		return changed, captionErr
	}
	return changed, dataErr
}

func (c *Client) editWidgetData(ctx context.Context, chatID, messageID int64, data string) (bool, error) {
	params := url.Values{
		"chat_id":    {strconv.FormatInt(chatID, 10)},
		"message_id": {strconv.FormatInt(messageID, 10)},
		"chat_data":  {data},
	}
	_, err := execute[json.RawMessage](c, ctx, "editMessageWidgetData", params)
	if isNotModified(err) {
		return false, nil
	}
	return err == nil, err
}

// Telegram accepts the answer for 15 seconds after the tap.
func (c *Client) AnswerWidgetQuery(ctx context.Context, queryID, data string) error {
	params := url.Values{
		"widget_query_id": {queryID},
		"data":            {clip.Bytes(data, widgetDataLimit)},
	}
	_, err := execute[bool](c, ctx, "answerWidgetQuery", params)
	return err
}
