package mcp

import (
	"context"
	"errors"
	"net"
	"net/http"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// Error is a failed exchange reduced to a class the caller can act on. Its text never carries the
// credential, the address, or anything the server sent.
type Error struct {
	class string
	text  string
}

func (e *Error) Error() string { return e.text }

// Class is a stable name for the failure, fit for a metric label.
func (e *Error) Class() string { return e.class }

var (
	ErrInvalidOptions     = &Error{"invalid_options", "the MCP client options are invalid"}
	ErrInvalidArguments   = &Error{"invalid_arguments", "the tool name or arguments are invalid"}
	ErrUnauthorized       = &Error{"unauthorized", "the MCP server refused the credential"}
	ErrNotFound           = &Error{"not_found", "the MCP endpoint was not found"}
	ErrSessionLost        = &Error{"session_lost", "the MCP server lost the session again after it was renewed"}
	ErrUnavailable        = &Error{"unavailable", "the MCP server is unavailable"}
	ErrTimeout            = &Error{"timeout", "the MCP server did not answer in time"}
	ErrMalformed          = &Error{"malformed", "the MCP server sent an unexpected answer"}
	ErrTooLarge           = &Error{"too_large", "the MCP server's answer exceeded the size limit"}
	ErrProtocol           = &Error{"protocol", "the MCP server rejected the request"}
	ErrUnsupportedVersion = &Error{"unsupported_version", "the MCP server speaks no protocol revision the client supports"}
	ErrRedirect           = &Error{"redirect_refused", "the MCP server answered with a redirect, which is not followed"}
	ErrClosed             = &Error{"closed", "the MCP client is closed"}
	// ErrAddressRefused is an address the outbound guard of an oauth entry does not allow.
	ErrAddressRefused = &Error{"ssrf_refused", "the MCP server's address is not allowed"}
	// ErrReconnect is a grant that works again only after the user connects the server again.
	ErrReconnect = &Error{"reconnect", "the MCP server must be connected again"}
	// ErrNeedsMoreAccess is a grant the server asked more scopes of, within the household's
	// maximum; a reconnect grants them.
	ErrNeedsMoreAccess = &Error{"needs_more_access", "the MCP server needs more access than the user granted"}
	// ErrAccessRefused is a grant refused after asking for more access too often.
	ErrAccessRefused = &Error{"refused", "access to the MCP server is refused until it is connected again"}
	// ErrScopeExceeded is a server that asked for more access than the household's maximum.
	ErrScopeExceeded = &Error{"scope_exceeded", "the MCP server asks for more access than the household allows"}
	// ErrCancelled is the caller giving up, which says nothing about the server.
	ErrCancelled = &Error{"cancelled", "the request was cancelled"}
)

// errSessionGone is a 404 to a request that carried a session ID, which the transport defines as
// the server having ended the session. It never leaves the package.
var errSessionGone = errors.New("mcp session gone")

// ClassOf returns the class of an error from this package, or "unknown".
func ClassOf(err error) string {
	var classified *Error
	if errors.As(err, &classified) {
		return classified.class
	}
	return "unknown"
}

func statusError(status int, session string) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ErrUnauthorized
	case status == http.StatusNotFound && session != "":
		return errSessionGone
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return ErrNotFound
	case status >= 300 && status < 400:
		return ErrRedirect
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		return ErrUnavailable
	case status >= 400:
		return ErrProtocol
	default:
		return ErrMalformed
	}
}

func transportError(err error) error {
	switch {
	case errors.Is(err, netguard.ErrRedirect), errors.Is(err, netguard.ErrTooManyRedirects):
		return ErrRedirect
	case errors.Is(err, netguard.ErrPrivateAddress), errors.Is(err, netguard.ErrUnsupportedURL):
		return ErrAddressRefused
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return ErrTimeout
	}
	if errors.Is(err, context.Canceled) {
		return ErrCancelled
	}
	return ErrUnavailable
}

// grantError reduces a failure of the grant behind an authorized request to this package's
// classes. A grant lost on refresh wraps its cause beside oauth.ErrReconnect, so reconnect is
// looked for before the causes.
func grantError(err error) error {
	switch {
	case errors.Is(err, oauth.ErrNeedsMoreAccess):
		return ErrNeedsMoreAccess
	case errors.Is(err, oauth.ErrGrantRefused):
		return ErrAccessRefused
	case errors.Is(err, oauth.ErrReconnect):
		return ErrReconnect
	case errors.Is(err, oauth.ErrScopeExceeded):
		return ErrScopeExceeded
	case errors.Is(err, oauth.ErrForbidden):
		return ErrUnauthorized
	case errors.Is(err, oauth.ErrCancelled):
		return ErrCancelled
	default:
		return ErrUnavailable
	}
}
