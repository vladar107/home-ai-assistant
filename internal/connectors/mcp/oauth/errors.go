package oauth

import (
	"context"
	"errors"

	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// Stable names, fit for a log field or a metric label.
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

// Its text never carries an address, a credential, or anything a server sent.
type Error struct {
	class string
	text  string
}

func (e *Error) Error() string { return e.text }

func (e *Error) Class() string { return e.class }

var (
	ErrInvalidEntry       = &Error{ClassInvalidEntry, "the MCP server's OAuth settings are invalid"}
	ErrDiscovery          = &Error{ClassDiscovery, "the MCP server's sign-in could not be discovered"}
	ErrMalformed          = &Error{ClassDiscovery, "the MCP server's sign-in metadata is malformed"}
	ErrTooLarge           = &Error{ClassDiscovery, "an answer during sign-in exceeded the size limit"}
	ErrResourceMismatch   = &Error{ClassResourceMismatch, "the MCP server's sign-in changed: it names another resource"}
	ErrIssuerMismatch     = &Error{ClassIssuerMismatch, "the MCP server's sign-in changed: it names another authorization server"}
	ErrPKCEUnsupported    = &Error{ClassPKCEUnsupported, "the authorization server does not support PKCE with S256"}
	ErrCIMDUnsupported    = &Error{ClassCIMDUnsupported, "the authorization server does not accept a client metadata document"}
	ErrCIMDMismatch       = &Error{ClassCIMDMismatch, "the client metadata document does not match the configured client"}
	ErrDynamicUnsupported = &Error{ClassDynamicUnsupported, "the authorization server does not offer dynamic client registration"}
	ErrAddressRefused     = &Error{ClassSSRFRefused, "an address named during sign-in is not allowed"}
	ErrRedirect           = &Error{ClassSSRFRefused, "an address named during sign-in answered with a redirect, which is not followed"}
	ErrNotRedirect        = &Error{ClassPasteRefused, "the text is not the sign-in redirect address"}
	ErrMalformedPaste     = &Error{ClassPasteRefused, "the pasted address is malformed"}
	// Leaves the pending authorization in place.
	ErrStateUnmatched = &Error{ClassStateUnmatched, "the pasted address belongs to no pending sign-in"}
	// The response fails RFC 9207's iss check.
	ErrIssMismatch         = &Error{ClassIssMismatch, "the pasted address came from another authorization server"}
	ErrDenied              = &Error{ClassDenied, "access was not granted"}
	ErrAuthorizationFailed = &Error{ClassAuthorization, "the authorization server did not grant access"}
	ErrInvalidGrant        = &Error{ClassInvalidGrant, "the authorization server no longer accepts this grant"}
	ErrInvalidClient       = &Error{ClassInvalidClient, "the authorization server does not accept this client"}
	// The registration is forgotten, so the next Connect registers anew.
	ErrRegistrationDropped = &Error{ClassInvalidClient, "the authorization server no longer accepts this household's registration; try connecting again"}
	ErrTokenRefused        = &Error{ClassTokenRefused, "the authorization server refused the token request"}
	ErrTokenMalformed      = &Error{ClassTokenMalformed, "the authorization server's token response is not a valid bearer token"}
	ErrScopeExceeded       = &Error{ClassScopeExceeded, "this service asks for more access than the household allows"}
	ErrRevocation          = &Error{ClassRevocation, "the authorization server refused to revoke the token"}
	ErrUnavailable         = &Error{ClassUnavailable, "the MCP server's sign-in is unavailable"}
	// The caller gave up, which says nothing about the server.
	ErrCancelled = &Error{ClassCancelled, "the request was cancelled"}
	// A refresh that lost the grant wraps its cause beside it.
	ErrReconnect       = &Error{ClassReconnect, "the MCP server must be connected again"}
	ErrGrantRefused    = &Error{ClassRefused, "access to the MCP server is refused until it is connected again"}
	ErrNeedsMoreAccess = &Error{ClassNeedsMoreAccess, "the MCP server needs more access than the grant holds"}
	// The challenge names only scopes the grant already holds, which no reconnect can cure.
	ErrForbidden = &Error{ClassForbidden, "the MCP server refused the request although the grant holds the scopes it named"}
)

func ClassOf(err error) string {
	var classified *Error
	if errors.As(err, &classified) {
		return classified.class
	}
	return "unknown"
}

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
