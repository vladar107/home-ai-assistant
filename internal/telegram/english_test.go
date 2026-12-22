package telegram

import (
	"context"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connectors/notion"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

func EventsCreatedReply(name string) string {
	return eventsCreatedReply.FormatIn(locale.English, name)
}

func ServicesConnectInstructions(title string, expires time.Time) string {
	return servicesConnectInstructions.FormatIn(locale.English, title, expires.Format("15:04"))
}

func ServicesConnectedReply(title string) string {
	return servicesConnectedReply.FormatIn(locale.English, title)
}

func ServicesNotAKeyReply(title string) string {
	return servicesNotAKeyReply.FormatIn(locale.English, title)
}

func ServicesRefusedReply(title string) string {
	return servicesRefusedReply.FormatIn(locale.English, title)
}

func ServicesUnverifiedReply(title string) string {
	return servicesUnverifiedReply.FormatIn(locale.English, title)
}

func ServicesExpiredReply(title string) string {
	return servicesExpiredReply.FormatIn(locale.English, title)
}

func ServicesDisconnectedNote(title string) string {
	return servicesDisconnectedNote.FormatIn(locale.English, title)
}

func ServicePrivacyLine(title string) string {
	return servicePrivacyLine.FormatIn(locale.English, title)
}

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

func ServicesRemovedNote(title string) string {
	return servicesRemovedNote.FormatIn(locale.English, title)
}

func ServicesRevokedNote() string { return servicesRevokedNote.FormatIn(locale.English) }

func ServicesUnrevokedNote() string { return servicesUnrevokedNote.FormatIn(locale.English) }

func ServicesRevokeFailedNote() string { return servicesRevokeFailedNote.FormatIn(locale.English) }

func SessionInTab(tabName string) string { return sessionInTab(context.Background(), tabName) }

func SessionOpenIn(threadID int64, tabName string) string {
	return sessionOpenIn(context.Background(), threadID, tabName)
}

func CloseTabQuestion(tabName string) string { return closeTabQuestion(context.Background(), tabName) }

func NotionConnectedLine(status notion.Status) string {
	return notionConnectedLineIn(context.Background(), status)
}

func NotionConnectedReply(status notion.Status) string {
	return notionConnectedReplyIn(context.Background(), status)
}

func tripCardText(found trip.Trip) string { return renderTripCard(context.Background(), found) }
