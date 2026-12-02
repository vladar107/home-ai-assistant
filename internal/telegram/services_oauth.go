package telegram

import (
	"cmp"
	"context"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var (
	ServicesSignInGuardReply     = locale.T("That looked like a sign-in address for one of your services, so it was not sent to the model and connected nothing. To finish signing in, paste only the address, on its own as a text message.", "Это было похоже на адрес входа в один из твоих сервисов, поэтому он не отправлен модели и ничего не подключил. Чтобы завершить вход, вставь только адрес, отдельным текстовым сообщением.")
	ServicesNoSignInReply        = locale.T("No sign-in is waiting. If you just connected, /settings shows it.", "Ни один вход не ожидается. Если подключение только что прошло, это видно в /settings.")
	ServicesSignInMalformedReply = locale.T("That sign-in address was incomplete or changed, so nothing was connected. Copy the full address from your browser's address bar and paste it again.", "Этот адрес входа неполный или изменён, поэтому ничего не подключено. Скопируй полный адрес из адресной строки браузера и вставь его снова.")

	servicesSignedInReply        = locale.T("%s is connected and turned on.", "Сервис %s подключён и включён.")
	servicesSignedInOffReply     = locale.T("%[1]s is connected, but I could not turn it on. Press Turn on %[1]s in /settings.", "Сервис %[1]s подключён, но включить его не удалось. Нажми «Включить %[1]s» в /settings.")
	servicesGrantedLine          = locale.T("Access granted: %s.", "Предоставленный доступ: %s.")
	servicesSignInDeniedReply    = locale.T("Access to %s was not granted. Use /settings to try again.", "Доступ к %s не предоставлен. Чтобы попробовать снова, открой /settings.")
	servicesSignInExpiredReply   = locale.T("The sign-in to %[1]s had expired, so nothing was connected. Press Connect %[1]s or Reconnect %[1]s in /settings to start again.", "Время входа в %[1]s истекло, поэтому ничего не подключено. Нажми «Подключить %[1]s» или «Подключить %[1]s заново» в /settings, чтобы начать заново.")
	servicesSignInUnmatchedReply = locale.T("That address belongs to an older or another sign-in, so nothing was connected. Your sign-in to %s is still waiting: paste the address the browser shows after its newest sign-in link.", "Этот адрес относится к прежнему или другому входу, поэтому ничего не подключено. Вход в %s всё ещё ожидается: вставь адрес, который браузер покажет после его самой новой ссылки для входа.")
	servicesSignInRetryReply     = locale.T("The sign-in to %[1]s did not go through, so nothing was connected. Press Connect %[1]s or Reconnect %[1]s in /settings to try again.", "Вход в %[1]s не прошёл, поэтому ничего не подключено. Нажми «Подключить %[1]s» или «Подключить %[1]s заново» в /settings, чтобы попробовать снова.")
	servicesSignInFailedReply    = locale.T("I could not connect %[1]s, so nothing was stored. Press Connect %[1]s or Reconnect %[1]s in /settings to try again later.", "Не удалось подключить %[1]s, поэтому ничего не сохранено. Нажми «Подключить %[1]s» или «Подключить %[1]s заново» в /settings, чтобы попробовать позже.")
)

// The sign-in replies below are the English texts, as a test reads them.

func ServicesSignedInReply(title string, scopes []string, enabled bool) string {
	return signedInReply(locale.English, title, scopes, enabled)
}

func ServicesSignInDeniedReply(title string) string {
	return servicesSignInDeniedReply.FormatIn(locale.English, title)
}

func ServicesSignInExpiredReply(title string) string {
	return servicesSignInExpiredReply.FormatIn(locale.English, title)
}

func ServicesSignInUnmatchedReply(title string) string {
	return servicesSignInUnmatchedReply.FormatIn(locale.English, title)
}

func ServicesSignInRetryReply(title string) string {
	return servicesSignInRetryReply.FormatIn(locale.English, title)
}

func ServicesSignInFailedReply(title string) string {
	return servicesSignInFailedReply.FormatIn(locale.English, title)
}

func signedInReply(language locale.Language, title string, scopes []string, enabled bool) string {
	reply := servicesSignedInReply.FormatIn(language, title)
	if !enabled {
		reply = servicesSignedInOffReply.FormatIn(language, title)
	}
	if len(scopes) > 0 {
		reply += " " + servicesGrantedLine.FormatIn(language, strings.Join(scopes, ", "))
	}
	return reply
}

// pasteKind is what a message is to an MCP sign-in.
type pasteKind int

const (
	notSignInPaste pasteKind = iota
	// signInAddress is an address alone, which goes to the pending sign-in.
	signInAddress
	// signInAmidText carries the redirect address among other text, which completes nothing.
	signInAmidText
)

// addressPattern finds address-like tokens in text, with or without a scheme.
var addressPattern = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://)?[^\s/?#<>"'()]+/[^\s<>"']*`)

// classifyPaste matches text against the MCP redirect by scheme, host, port and path, as the
// connector does, and for an address alone also returns the address the connector is to read; one
// copied without its scheme gets the redirect's. Text without whitespace that resembles the
// redirect without matching it, such as one whose path differs in case, is an address alone too,
// so its reply asks for a full copy. Without an oauth entry nothing is a paste.
func (s servicesSection) classifyPaste(text string) (pasteKind, string) {
	raw := s.services.OAuthRedirectURL()
	if raw == "" {
		return notSignInPaste, ""
	}
	redirect, err := url.Parse(raw)
	if err != nil || redirect.Host == "" {
		return notSignInPaste, ""
	}
	trimmed := strings.TrimSpace(text)
	if trimmed != "" && !strings.ContainsFunc(trimmed, unicode.IsSpace) {
		address := withScheme(trimmed, redirect)
		if matchesRedirect(address, redirect) || mentionsRedirect(trimmed, redirect) {
			return signInAddress, address
		}
	}
	if mentionsRedirect(text, redirect) {
		return signInAmidText, ""
	}
	return notSignInPaste, ""
}

func withScheme(address string, redirect *url.URL) string {
	if strings.Contains(address, "://") {
		return address
	}
	return redirect.Scheme + "://" + address
}

func matchesRedirect(address string, redirect *url.URL) bool {
	parsed, err := url.Parse(address)
	return err == nil && oauth.SameRedirect(parsed, redirect)
}

// mentionsRedirect reports whether an address in text is the redirect, by the paste's rule, or
// failing that whether text contains the redirect's host, port and path, without case.
func mentionsRedirect(text string, redirect *url.URL) bool {
	for _, token := range addressPattern.FindAllString(text, -1) {
		if matchesRedirect(withScheme(token, redirect), redirect) {
			return true
		}
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(redirect.Host+redirect.Path))
}

func signInGuard(ctx context.Context) interception {
	return interception{handled: true, remove: true, reply: ServicesSignInGuardReply.Format(ctx), reason: "mcp_signin_guard"}
}

// completeSignIn hands a pasted redirect address to the principal's pending sign-in. The address
// is deleted whatever the outcome, and neither it nor its code or state is logged or repeated.
func (s servicesSection) completeSignIn(ctx context.Context, principalID, address string) interception {
	result, err := s.services.CompletePaste(ctx, principalID, address)
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "mcp.oauth.paste.failed", "principal_id", principalID, "server", result.Server, "error", err)
	}
	title := cmp.Or(result.Title, result.Server)
	consumed := interception{handled: true, remove: true, reason: "mcp_signin_" + string(result.Outcome)}
	switch result.Outcome {
	case mcp.PasteConnected:
		consumed.reply = signedInReply(locale.From(ctx), title, result.Scopes, result.Status.Enabled)
	case mcp.PasteDenied:
		consumed.reply = servicesSignInDeniedReply.Format(ctx, title)
	case mcp.PasteExpired:
		consumed.reply = servicesSignInExpiredReply.Format(ctx, title)
	case mcp.PasteUnmatched:
		consumed.reply = servicesSignInUnmatchedReply.Format(ctx, title)
	case mcp.PasteMalformed:
		consumed.reply = ServicesSignInMalformedReply.Format(ctx)
	case mcp.PasteNone:
		consumed.reply = ServicesNoSignInReply.Format(ctx)
	default:
		consumed.reply = servicesSignInFailedReply.Format(ctx, title)
		if result.Class == oauth.ClassInvalidClient {
			consumed.reply = servicesSignInRetryReply.Format(ctx, title)
		}
	}
	return consumed
}
