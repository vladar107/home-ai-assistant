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
	ClassUnavailable        = "unavailable"
	ClassCancelled          = "cancelled"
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
	ErrRedirect    = &Error{ClassSSRFRefused, "an address named during sign-in answered with a redirect, which is not followed"}
	ErrUnavailable = &Error{ClassUnavailable, "the MCP server's sign-in is unavailable"}
	// ErrCancelled is the caller giving up, which says nothing about the server.
	ErrCancelled = &Error{ClassCancelled, "the request was cancelled"}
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
