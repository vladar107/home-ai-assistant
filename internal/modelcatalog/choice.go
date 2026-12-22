package modelcatalog

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/chatgpt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

const (
	maximumModelIDLength = 200
	usageMaxAge          = 30 * time.Minute
)

const (
	FallbackCatalog = "catalog"
	FallbackUsage   = "usage"
)

// Never fetched on demand.
type CachedUsage interface {
	CachedUsage(principalID string, maxAge time.Duration) (chatgpt.Usage, bool)
}

func ValidChoice(choice agentruntime.ModelEffort) bool {
	id := choice.Model
	if id == "" || len(id) > maximumModelIDLength || id != strings.TrimSpace(id) || !agentruntime.ValidEffort(choice.Effort) {
		return false
	}
	return !strings.ContainsFunc(id, unicode.IsControl)
}

func Offered(models []Model, choice agentruntime.ModelEffort) (string, bool) {
	index := slices.IndexFunc(models, func(m Model) bool { return m.ID == choice.Model })
	if index < 0 {
		return "", false
	}
	return models[index].Canonical(choice.Effort)
}

// An unreadable catalog and a missing usage read are no reason to fall back. The error is for the
// caller to log; the returned pair still stands.
func Effective(ctx context.Context, models Reader, usage CachedUsage, principalID string, want, chat agentruntime.ModelEffort) (agentruntime.ModelEffort, string, error) {
	if want.Model == "" || want == chat || chat.Model == "" {
		return want, "", nil
	}
	var readErr error
	if models != nil {
		listed, err := models.Models(ctx, principalID)
		switch {
		case errors.Is(err, ErrUnavailable):
		case err != nil:
			readErr = err
		default:
			index := slices.IndexFunc(listed, func(m Model) bool { return m.ID == want.Model })
			if index < 0 || !listed[index].Supports(want.Effort) {
				return chat, FallbackCatalog, nil
			}
		}
	}
	if usage != nil {
		if read, ok := usage.CachedUsage(principalID, usageMaxAge); ok {
			if available, marked := read.ModelAvailable[want.Model]; marked && !available {
				return chat, FallbackUsage, readErr
			}
		}
	}
	return want, "", readErr
}
