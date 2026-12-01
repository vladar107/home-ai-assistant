package oauth

import "slices"

// OfflineAccess is the scope that asks for a refresh token. It is requested when the
// authorization server lists it, and never counts against the operator's maximum.
const OfflineAccess = "offline_access"

// ScopeError is ErrScopeExceeded with the scopes beyond the maximum, which are not secret and
// may go in the operator's log line.
type ScopeError struct {
	Excess []string
	// Revocation is how revoking an over-broad grant failed, for the log: nil when the tokens were
	// revoked, when there was no revocation endpoint, or when nothing was granted.
	Revocation error
}

func (e *ScopeError) Error() string { return ErrScopeExceeded.Error() }
func (e *ScopeError) Unwrap() error { return ErrScopeExceeded }

// RequestScopes are the scopes a Connect asks for under the entry's maximum. A challenge's scope
// is authoritative and must lie within the maximum; without one, the protected resource
// metadata's scopes_supported narrowed to the maximum; when neither names scopes, the maximum.
// OfflineAccess is added when the authorization server lists it. An empty result means the
// request carries no scope parameter.
func RequestScopes(found Discovery, maximum []string) ([]string, error) {
	var requested []string
	switch {
	case found.ChallengeScopes != nil:
		if excess := beyondMaximum(found.ChallengeScopes, maximum); len(excess) > 0 {
			return nil, &ScopeError{Excess: excess}
		}
		requested = UnionScopes(nil, found.ChallengeScopes)
	case found.ResourceScopes != nil:
		for _, scope := range found.ResourceScopes {
			if slices.Contains(maximum, scope) {
				requested = UnionScopes(requested, []string{scope})
			}
		}
	default:
		requested = UnionScopes(nil, maximum)
	}
	if slices.Contains(found.ServerScopes, OfflineAccess) {
		requested = UnionScopes(requested, []string{OfflineAccess})
	}
	return requested, nil
}

// StepUpScopes are the scopes a reconnect asks for after an insufficient_scope challenge: the
// scopes already granted and the challenge's, refused when the challenge goes beyond the maximum.
func StepUpScopes(granted, challenge, maximum []string) ([]string, error) {
	if excess := beyondMaximum(challenge, maximum); len(excess) > 0 {
		return nil, &ScopeError{Excess: excess}
	}
	return UnionScopes(UnionScopes(nil, granted), challenge), nil
}

// beyondMaximum are the scopes neither in maximum nor OfflineAccess.
func beyondMaximum(scopes, maximum []string) []string {
	var excess []string
	for _, scope := range scopes {
		if scope != OfflineAccess && !slices.Contains(maximum, scope) && !slices.Contains(excess, scope) {
			excess = append(excess, scope)
		}
	}
	return excess
}

// UnionScopes appends to scopes those of more it lacks, keeping the order and dropping duplicates.
func UnionScopes(scopes, more []string) []string {
	for _, scope := range more {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}
