package oauth

import (
	"context"
	"errors"

	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// The failure classes, stable names fit for a log field or a metric label.
const (
	ClassInvalidEntry       = "invalid_entry"
	ClassDiscovery          = "discovery"
	ClassResourceMismatch   = "resource_mismatch"
	ClassIssuerMismatch     = "issuer_mismatch"
	ClassPKCEUnsupported    = "pkce_unsupported"
	ClassCIMDUnsupported    = "cimd_unsupported"
	ClassCIMDMismatch       = "cimd_mismatch"
	ClassDynamicUnsupported = "dynamic_unsupported"
	ClassSSRFRefused        = "ssrf_refused"
	ClassPasteRefused       = "paste_refused"
	ClassStateUnmatched     = "state_unmatched"
	ClassIssMismatch        = "iss_mismatch"
	ClassDenied             = "denied"
	ClassAuthorization      = "authorization_failed"
	ClassInvalidGrant       = "invalid_grant"
	ClassInvalidClient      = "invalid_client"
	ClassTokenRefused       = "token_refused"
	ClassTokenMalformed     = "token_malformed"
	ClassScopeExceeded      = "scope_exceeded"
	ClassRevocation         = "revocation_refused"
	ClassUnavailable        = "unavailable"
	ClassCancelled          = "cancelled"
	ClassReconnect          = "reconnect"
	ClassRefused            = "refused"
	ClassNeedsMoreAccess    = "needs_more_access"
	ClassForbidden          = "forbidden"
)

// Error is an OAuth failure reduced to a class the caller can act on. Its text never carries an
// address, a credential, or anything a server sent.
type Error struct {
	class string
	text  string
}

func (e *Error) Error() string { return e.text }

// Class is a stable name for the failure, fit for a log field or a metric label.
func (e *Error) Class() string { return e.class }

var (
	ErrInvalidEntry = &Error{ClassInvalidEntry, "the MCP server's OAuth settings are invalid"}
	ErrDiscovery    = &Error{ClassDiscovery, "the MCP server's sign-in could not be discovered"}
	ErrMalformed    = &Error{ClassDiscovery, "the MCP server's sign-in metadata is malformed"}
	ErrTooLarge     = &Error{ClassDiscovery, "an answer during sign-in exceeded the size limit"}
	// ErrResourceMismatch is protected resource metadata that names another resource.
	ErrResourceMismatch = &Error{ClassResourceMismatch, "the MCP server's sign-in changed: it names another resource"}
	// ErrIssuerMismatch is a pinned issuer that the server's metadata does not name exactly.
	ErrIssuerMismatch     = &Error{ClassIssuerMismatch, "the MCP server's sign-in changed: it names another authorization server"}
	ErrPKCEUnsupported    = &Error{ClassPKCEUnsupported, "the authorization server does not support PKCE with S256"}
	ErrCIMDUnsupported    = &Error{ClassCIMDUnsupported, "the authorization server does not accept a client metadata document"}
	ErrCIMDMismatch       = &Error{ClassCIMDMismatch, "the client metadata document does not match the configured client"}
	ErrDynamicUnsupported = &Error{ClassDynamicUnsupported, "the authorization server does not offer dynamic client registration"}
	// ErrAddressRefused is an address that is not https or that the outbound guard does not allow.
	ErrAddressRefused = &Error{ClassSSRFRefused, "an address named during sign-in is not allowed"}
	// ErrRedirect is an answer during sign-in that redirected, which is never followed.
	ErrRedirect = &Error{ClassSSRFRefused, "an address named during sign-in answered with a redirect, which is not followed"}
	// ErrNotRedirect is text that is not the configured redirect address; ErrMalformedPaste is text
	// that is not an address at all.
	ErrNotRedirect    = &Error{ClassPasteRefused, "the text is not the sign-in redirect address"}
	ErrMalformedPaste = &Error{ClassPasteRefused, "the pasted address is malformed"}
	// ErrStateUnmatched is a pasted address of another authorization; it leaves the pending one in
	// place.
	ErrStateUnmatched = &Error{ClassStateUnmatched, "the pasted address belongs to no pending sign-in"}
	// ErrIssMismatch is an authorization response that fails RFC 9207's iss check.
	ErrIssMismatch = &Error{ClassIssMismatch, "the pasted address came from another authorization server"}
	// ErrDenied is consent the user declined.
	ErrDenied = &Error{ClassDenied, "access was not granted"}
	// ErrAuthorizationFailed is any other error response, or a response without a code.
	ErrAuthorizationFailed = &Error{ClassAuthorization, "the authorization server did not grant access"}
	ErrInvalidGrant        = &Error{ClassInvalidGrant, "the authorization server no longer accepts this grant"}
	ErrInvalidClient       = &Error{ClassInvalidClient, "the authorization server does not accept this client"}
	// ErrRegistrationDropped is a token endpoint that no longer accepts the household's dynamic
	// registration during a Connect. The registration is forgotten, so the next Connect registers
	// anew; this one fails and the user tries again.
	ErrRegistrationDropped = &Error{ClassInvalidClient, "the authorization server no longer accepts this household's registration; try connecting again"}
	// ErrTokenRefused is an OAuth error from the token endpoint other than invalid_grant and
	// invalid_client.
	ErrTokenRefused = &Error{ClassTokenRefused, "the authorization server refused the token request"}
	// ErrTokenMalformed is a token response that is not a valid Bearer token response, an
	// oversized one included.
	ErrTokenMalformed = &Error{ClassTokenMalformed, "the authorization server's token response is not a valid bearer token"}
	ErrScopeExceeded  = &Error{ClassScopeExceeded, "this service asks for more access than the household allows"}
	// ErrRevocation is a revocation answered with anything but success, invalid_client or
	// unavailability, an oversized answer included.
	ErrRevocation  = &Error{ClassRevocation, "the authorization server refused to revoke the token"}
	ErrUnavailable = &Error{ClassUnavailable, "the MCP server's sign-in is unavailable"}
	// ErrCancelled is the caller giving up, which says nothing about the server.
	ErrCancelled = &Error{ClassCancelled, "the request was cancelled"}
	// ErrReconnect is a grant that is gone, stale, or lost, and works again only after the user
	// connects the server again. A refresh that lost the grant wraps its cause beside it.
	ErrReconnect = &Error{ClassReconnect, "the MCP server must be connected again"}
	// ErrGrantRefused is a grant marked refused after too many requests for more access.
	ErrGrantRefused = &Error{ClassRefused, "access to the MCP server is refused until it is connected again"}
	// ErrNeedsMoreAccess is a grant the server asked more scopes of; a reconnect grants them.
	ErrNeedsMoreAccess = &Error{ClassNeedsMoreAccess, "the MCP server needs more access than the grant holds"}
	// ErrForbidden is an insufficient_scope challenge naming only scopes the grant already holds,
	// which no reconnect can cure.
	ErrForbidden = &Error{ClassForbidden, "the MCP server refused the request although the grant holds the scopes it named"}
)

// ClassOf returns the class of an error from this package, or "unknown".
func ClassOf(err error) string {
	var classified *Error
	if errors.As(err, &classified) {
		return classified.class
	}
	return "unknown"
}

// requestError classifies a failed request through the guard.
func requestError(err error) error {
	switch {
	case errors.Is(err, netguard.ErrPrivateAddress), errors.Is(err, netguard.ErrUnsupportedURL):
		return ErrAddressRefused
	case errors.Is(err, netguard.ErrRedirect), errors.Is(err, netguard.ErrTooManyRedirects):
		return ErrRedirect
	case errors.Is(err, context.Canceled):
		return ErrCancelled
	default:
		return ErrUnavailable
	}
}
