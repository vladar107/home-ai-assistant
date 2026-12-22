package oauth

import "slices"

// Requested when the authorization server lists it, and never counted against the operator's
// maximum.
const OfflineAccess = "offline_access"

// The excess scopes are not secret and may go in the operator's log line.
type ScopeError struct {
	Excess []string
	// For the log; nil when the tokens were revoked, when there was no revocation endpoint, or when
	// nothing was granted.
	Revocation error
}

func (e *ScopeError) Error() string { return ErrScopeExceeded.Error() }
func (e *ScopeError) Unwrap() error { return ErrScopeExceeded }

// A challenge's scope is authoritative and must lie within the maximum. An empty result means the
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

func StepUpScopes(granted, challenge, maximum []string) ([]string, error) {
	if excess := beyondMaximum(challenge, maximum); len(excess) > 0 {
		return nil, &ScopeError{Excess: excess}
	}
	return UnionScopes(UnionScopes(nil, granted), challenge), nil
}

func beyondMaximum(scopes, maximum []string) []string {
	var excess []string
	for _, scope := range scopes {
		if scope != OfflineAccess && !slices.Contains(maximum, scope) && !slices.Contains(excess, scope) {
			excess = append(excess, scope)
		}
	}
	return excess
}

func UnionScopes(scopes, more []string) []string {
	for _, scope := range more {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}
