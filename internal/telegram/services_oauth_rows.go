package telegram

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var (
	ServicesOAuthPrivacyLine = locale.T("Services you sign in to: when you connect one, its access and refresh tokens are stored in your own credential file on the home server, and a record of the grant (the service, the access granted, who granted it, and when) in the assistant's database. Disconnect deletes both and asks the service to revoke the access where it allows.", "Сервисы, в которые ты входишь: когда ты подключаешь такой сервис, его токены доступа и обновления хранятся в твоём собственном файле учётных данных на домашнем сервере, а запись о доступе (сервис, предоставленный доступ, кто его предоставил и когда) — в базе ассистента. Отключение удаляет и то и другое и просит сервис отозвать доступ, если он это позволяет.")

	servicesReconnectButton   = locale.T("Reconnect %s", "Подключить %s заново")
	servicesSignInButton      = locale.T("Sign in to %s", "Войти в %s")
	servicesSignInSteps       = locale.T("Press the button to sign in to %[1]s in your browser; the link expires in ten minutes. What you ask %[1]s is then sent there with your access, to a service outside the household. When you have allowed access, the browser ends on an address that normally shows an error page: copy it from the browser's address bar and paste it here as a message on its own. I delete it right away and never show it again.", "Нажми кнопку, чтобы войти в %[1]s в браузере; ссылка действует десять минут. После этого всё, что ты спрашиваешь у %[1]s, отправляется туда с твоим доступом, в сервис вне дома. Когда доступ будет разрешён, браузер окажется на адресе, где обычно показана страница с ошибкой: скопируй его из адресной строки браузера и вставь сюда отдельным сообщением. Я сразу удалю его и никогда больше не покажу.")
	servicesNeedsMoreDetail   = locale.T("%[1]s now asks for more access than you granted. Press Reconnect %[1]s to review it.", "Сервис %[1]s теперь просит больше доступа, чем предоставлено. Нажми «Подключить %[1]s заново», чтобы посмотреть.")
	servicesStaleDetail       = locale.T("%[1]s changed how it signs in, so your old connection is not used. Press Reconnect %[1]s.", "Сервис %[1]s изменил способ входа, поэтому прежнее подключение не используется. Нажми «Подключить %[1]s заново».")
	servicesLostDetail        = locale.T("The connection to %[1]s stopped working. Press Reconnect %[1]s.", "Подключение к %[1]s перестало работать. Нажми «Подключить %[1]s заново».")
	servicesRefusedDetail     = locale.T("%[1]s asked for more access too often, so it is not used. Press Reconnect %[1]s to review it, or Disconnect.", "Сервис %[1]s слишком часто просил больше доступа, поэтому он не используется. Нажми «Подключить %[1]s заново», чтобы посмотреть, или «Отключить».")
	servicesOrphanLine        = locale.T("%s: connected, no longer offered", "%s: подключён, больше не предлагается")
	servicesOrphanDetail      = locale.T("%s is no longer in the catalog or no longer signs in this way. Its stored access is never used; Disconnect removes it.", "Сервис %s больше не входит в каталог или больше не использует такой вход. Сохранённый доступ не используется; «Отключить» удалит его.")
	servicesChangedNote       = locale.T("%s changed how it signs in, so I did not start the sign-in and nothing was connected.", "Сервис %s изменил способ входа, поэтому вход не начат и ничего не подключено.")
	servicesExceededNote      = locale.T("%s asks for more access than the household allows, so I did not start the sign-in.", "Сервис %s просит больше доступа, чем разрешено в доме, поэтому вход не начат.")
	servicesOperatorNote      = locale.T("%s cannot be signed in to with its current setup, so I did not start the sign-in. The operator needs to check its setup.", "Войти в %s с текущей настройкой нельзя, поэтому вход не начат. Оператору нужно проверить настройку.")
	servicesUnavailableNote   = locale.T("The sign-in to %s is not available right now, so nothing was connected. Try again later.", "Вход в %s сейчас недоступен, поэтому ничего не подключено. Попробуй позже.")
	servicesRemovedNote       = locale.T("Your connection to %s is removed and the service is off.", "Подключение к %s удалено, сервис выключен.")
	servicesOrphanRemovedNote = locale.T("Your stored access to %s is removed.", "Сохранённый доступ к %s удалён.")
	servicesRevokedNote       = locale.T("The service was asked to revoke the access, and it did.", "Сервис попросили отозвать доступ, и он это сделал.")
	servicesUnrevokedNote     = locale.T("This service offers no way to revoke access from here, so it may still need removing in the service itself.", "Этот сервис не позволяет отозвать доступ отсюда, поэтому его, возможно, ещё нужно убрать в самом сервисе.")
	servicesRevokeFailedNote  = locale.T("The service did not confirm revoking the access, so it may still need removing in the service itself.", "Сервис не подтвердил отзыв доступа, поэтому его, возможно, ещё нужно убрать в самом сервисе.")
)

// The notes below are the English texts, as a test reads them.

func ServicesRemovedNote(title string) string {
	return servicesRemovedNote.FormatIn(locale.English, title)
}

func ServicesRevokedNote() string { return servicesRevokedNote.FormatIn(locale.English) }

func ServicesUnrevokedNote() string { return servicesUnrevokedNote.FormatIn(locale.English) }

func ServicesRevokeFailedNote() string { return servicesRevokeFailedNote.FormatIn(locale.English) }

// oauthRow is the buttons and the explanation of an oauth server's row for its grant. A grant that
// is lost, changed or refused is reconnected or removed, not switched.
func oauthRow(ctx context.Context, status mcp.ServerStatus, toggle, connect, disconnect InlineButton) ([]InlineButton, string) {
	reconnect := InlineButton{Text: servicesReconnectButton.Format(ctx, status.Title), CallbackData: connect.CallbackData}
	switch status.Grant {
	case mcp.GrantConnected:
		detail := ""
		if len(status.Scopes) > 0 {
			detail = servicesGrantedLine.Format(ctx, strings.Join(status.Scopes, ", "))
		}
		return []InlineButton{toggle, disconnect}, detail
	case mcp.GrantNeedsMoreAccess:
		return []InlineButton{toggle, reconnect, disconnect}, servicesNeedsMoreDetail.Format(ctx, status.Title)
	case mcp.GrantStale:
		return []InlineButton{reconnect, disconnect}, servicesStaleDetail.Format(ctx, status.Title)
	case mcp.GrantReconnect:
		return []InlineButton{reconnect, disconnect}, servicesLostDetail.Format(ctx, status.Title)
	case mcp.GrantRefused:
		return []InlineButton{reconnect, disconnect}, servicesRefusedDetail.Format(ctx, status.Title)
	default:
		return []InlineButton{toggle, connect}, ""
	}
}

// beginSignIn answers a Connect or Reconnect press with the consent link as a button, never in the
// text. A refusal is told in a note without the service's own words.
func (s servicesSection) beginSignIn(ctx context.Context, principalID string, status mcp.ServerStatus) (settingsOutcome, error) {
	link, err := s.services.BeginAuthorization(ctx, principalID, status.Name)
	if err != nil {
		if errors.Is(err, mcp.ErrUnknownServer) || errors.Is(err, mcp.ErrNotAllowed) || errors.Is(err, mcp.ErrNotOAuth) {
			return settingsOutcome{}, errUnknownSettingsAction
		}
		return settingsOutcome{note: signInRefusedNote(ctx, status.Title, oauth.ClassOf(err))}, nil
	}
	return settingsOutcome{
		message: servicesSignInSteps.Format(ctx, status.Title),
		link:    InlineButton{Text: servicesSignInButton.Format(ctx, status.Title), URL: link},
	}, nil
}

func signInRefusedNote(ctx context.Context, title, class string) string {
	switch class {
	case oauth.ClassResourceMismatch, oauth.ClassIssuerMismatch:
		return servicesChangedNote.Format(ctx, title)
	case oauth.ClassScopeExceeded:
		return servicesExceededNote.Format(ctx, title)
	case oauth.ClassInvalidEntry, oauth.ClassCIMDMismatch, oauth.ClassCIMDUnsupported, oauth.ClassDynamicUnsupported,
		oauth.ClassPKCEUnsupported, oauth.ClassSSRFRefused, oauth.ClassDiscovery:
		return servicesOperatorNote.Format(ctx, title)
	default:
		return servicesUnavailableNote.Format(ctx, title)
	}
}

func (s servicesSection) disconnectSignIn(ctx context.Context, principalID string, status mcp.ServerStatus) (settingsOutcome, error) {
	return s.removeGrant(ctx, principalID, status.Name, servicesRemovedNote.Format(ctx, status.Title))
}

// disconnectOrphan removes a grant of a server the principal no longer uses; a press for anything
// else is a stale or forged button.
func (s servicesSection) disconnectOrphan(ctx context.Context, principalID, server string) (settingsOutcome, error) {
	orphans, err := s.services.OrphanGrants(ctx, principalID)
	if err != nil {
		return settingsOutcome{}, err
	}
	if !slices.ContainsFunc(orphans, func(orphan mcp.OrphanGrant) bool { return orphan.Server == server }) {
		return settingsOutcome{}, errUnknownSettingsAction
	}
	return s.removeGrant(ctx, principalID, server, servicesOrphanRemovedNote.Format(ctx, s.titleOf(ctx, principalID, server)))
}

func (s servicesSection) removeGrant(ctx context.Context, principalID, server, removed string) (settingsOutcome, error) {
	result, err := s.services.DisconnectOAuth(ctx, principalID, server)
	if err != nil {
		return settingsOutcome{}, serviceActionError(err)
	}
	if !result.Removed {
		return settingsOutcome{}, nil
	}
	switch result.Revocation {
	case mcp.RevocationRevoked:
		removed += " " + servicesRevokedNote.Format(ctx)
	case mcp.RevocationUnsupported:
		removed += " " + servicesUnrevokedNote.Format(ctx)
	case mcp.RevocationFailed:
		removed += " " + servicesRevokeFailedNote.Format(ctx)
	}
	return settingsOutcome{note: removed}, nil
}
