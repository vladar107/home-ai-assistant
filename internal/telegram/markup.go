package telegram

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	boldMarker    = "**"
	fenceMarker   = "```"
	quoteMarker   = "> "
	spoilerMarker = "||"
)

var (
	textEscaper      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	attributeEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

// Every byte is escaped first, so arbitrary content can never open a tag of its own. Underscores
// and single asterisks are deliberately not emphasis, so identifiers such as notion_update_page
// reach the chat unchanged.
func renderMarkup(text string) string {
	return renderBlocks(strings.ReplaceAll(text, "\r\n", "\n"), true)
}

func renderBlocks(text string, quotes bool) string {
	var rendered strings.Builder
	for index := 0; index < len(text); {
		if quotes && (index == 0 || text[index-1] == '\n') {
			if quote, width, ok := renderQuote(text[index:]); ok {
				rendered.WriteString(quote)
				index += width
				continue
			}
		}
		offset := strings.IndexByte(text[index:], '`')
		if quotes {
			if line := nextQuoteLine(text[index:]); line >= 0 && (offset < 0 || line < offset) {
				rendered.WriteString(renderInline(text[index : index+line]))
				index += line
				continue
			}
		}
		if offset < 0 {
			rendered.WriteString(renderInline(text[index:]))
			break
		}
		rendered.WriteString(renderInline(text[index : index+offset]))
		index += offset
		code, width, ok := renderCode(text[index:])
		if !ok {
			// The whole run stays literal; stopping short of it would match its own backticks.
			rendered.WriteString(text[index : index+width])
			index += width
			continue
		}
		rendered.WriteString(code)
		index += width
	}
	return rendered.String()
}

func nextQuoteLine(text string) int {
	for index := 0; ; {
		newline := strings.IndexByte(text[index:], '\n')
		if newline < 0 {
			return -1
		}
		index += newline + 1
		if strings.HasPrefix(text[index:], quoteMarker) {
			return index
		}
	}
}

// The width stops before the newline ending the run, so that newline stays a line break outside the
// quote.
func renderQuote(text string) (string, int, bool) {
	if !strings.HasPrefix(text, quoteMarker) {
		return "", 0, false
	}
	var lines []string
	width := 0
	for index := 0; index < len(text); {
		end := strings.IndexByte(text[index:], '\n')
		if end < 0 {
			end = len(text) - index
		}
		line := text[index : index+end]
		switch {
		case strings.HasPrefix(line, quoteMarker):
			lines = append(lines, line[len(quoteMarker):])
		case line == ">":
			lines = append(lines, "")
		default:
			index = len(text)
			continue
		}
		width = index + end
		index += end + 1
	}
	content := strings.Trim(strings.Join(lines, "\n"), "\n")
	if strings.TrimSpace(content) == "" {
		return "", 0, false
	}
	return "<blockquote expandable>" + renderBlocks(content, false) + "</blockquote>", width, true
}

// Without a closing run of the same length, the width covers the opening run alone.
func renderCode(text string) (string, int, bool) {
	marker := len(text) - len(strings.TrimLeft(text, "`"))
	closing := strings.Index(text[marker:], text[:marker])
	if closing <= 0 {
		return "", marker, false
	}
	content := text[marker : marker+closing]
	width := marker + closing + marker
	if marker >= len(fenceMarker) {
		return "<pre><code>" + textEscaper.Replace(fencedContent(content)) + "</code></pre>", width, true
	}
	return "<code>" + textEscaper.Replace(content) + "</code>", width, true
}

// The info string is dropped so a language tag is not shown as the first line of the code.
func fencedContent(content string) string {
	if newline := strings.IndexByte(content, '\n'); newline >= 0 && !strings.ContainsAny(content[:newline], " \t") {
		content = content[newline+1:]
	}
	return strings.TrimSuffix(content, "\n")
}

// The text must hold no code span.
func renderInline(text string) string {
	var rendered strings.Builder
	for index := 0; index < len(text); {
		offset := strings.IndexAny(text[index:], "*[|")
		if offset < 0 {
			rendered.WriteString(textEscaper.Replace(text[index:]))
			break
		}
		rendered.WriteString(textEscaper.Replace(text[index : index+offset]))
		index += offset
		if bold, width, ok := renderBold(text[index:]); ok {
			rendered.WriteString(bold)
			index += width
			continue
		}
		if spoiler, width, ok := renderSpoiler(text[index:]); ok {
			rendered.WriteString(spoiler)
			index += width
			continue
		}
		if link, width, ok := renderLink(text[index:]); ok {
			rendered.WriteString(link)
			index += width
			continue
		}
		rendered.WriteString(textEscaper.Replace(text[index : index+1]))
		index++
	}
	return rendered.String()
}

func renderBold(text string) (string, int, bool) {
	if !strings.HasPrefix(text, boldMarker) {
		return "", 0, false
	}
	closing := strings.Index(text[len(boldMarker):], boldMarker)
	if closing <= 0 {
		return "", 0, false
	}
	content := text[len(boldMarker) : len(boldMarker)+closing]
	return "<b>" + renderInline(content) + "</b>", 2*len(boldMarker) + closing, true
}

// Whitespace at either end is refused so stray pipes in prose such as "a || b || c" stay literal,
// and a line break so they cannot hide whole paragraphs.
func renderSpoiler(text string) (string, int, bool) {
	if !strings.HasPrefix(text, spoilerMarker) {
		return "", 0, false
	}
	closing := strings.Index(text[len(spoilerMarker):], spoilerMarker)
	if closing <= 0 {
		return "", 0, false
	}
	content := text[len(spoilerMarker) : len(spoilerMarker)+closing]
	first, _ := utf8.DecodeRuneInString(content)
	last, _ := utf8.DecodeLastRuneInString(content)
	if unicode.IsSpace(first) || unicode.IsSpace(last) || strings.ContainsAny(content, "\n\r") {
		return "", 0, false
	}
	return "<tg-spoiler>" + renderInline(content) + "</tg-spoiler>", 2*len(spoilerMarker) + closing, true
}

func renderLink(text string) (string, int, bool) {
	if !strings.HasPrefix(text, "[") {
		return "", 0, false
	}
	label := strings.IndexByte(text, ']')
	if label <= 1 || !strings.HasPrefix(text[label+1:], "(") {
		return "", 0, false
	}
	target := strings.IndexByte(text[label+2:], ')')
	if target < 0 {
		return "", 0, false
	}
	address := text[label+2 : label+2+target]
	if !isLinkTarget(address) {
		return "", 0, false
	}
	anchor := `<a href="` + attributeEscaper.Replace(address) + `">` + renderInline(text[1:label]) + "</a>"
	return anchor, label + 3 + target, true
}

func isLinkTarget(address string) bool {
	lowered := strings.ToLower(address)
	if !strings.HasPrefix(lowered, "http://") && !strings.HasPrefix(lowered, "https://") {
		return false
	}
	return strings.IndexFunc(address, func(r rune) bool { return r <= ' ' || r == 0x7f }) < 0
}
