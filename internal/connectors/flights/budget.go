package flights

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Flight status is a tier 2 endpoint on AeroDataBox.
	UnitsPerLookup = 2

	// ScopeSpent is a period the marketplace said was used up.
	ScopeAll   = "all"
	ScopeTool  = "tool"
	ScopeSpent = "spent"
	scopeUser  = "user:"

	// requestSpacing keeps requests under the free plan's one a second and 1,000 an hour.
	requestSpacing = 2 * time.Second

	quotaBodyBytes = 4 << 10
)

// RapidAPI sends the second, AeroDataBox's own gateway the first.
var remainingHeaders = []string{"X-Api-Credits-Remaining", "X-Ratelimit-Api-Units-Remaining"}

type Purpose string

const (
	PurposeTool     Purpose = "tool"
	PurposeTracking Purpose = "tracking"
)

type UnitLimit struct {
	Scope string
	Limit int
}

type Units interface {
	// Adds the units to every scope or to none, in one transaction. Returns "" when it added them,
	// otherwise the scope that refused, ScopeSpent for a spent period.
	ReserveFlightUnits(ctx context.Context, period string, units int, limits []UnitLimit) (string, error)
	FlightUnitsUsed(ctx context.Context, period, scope string) (int, error)
	MarkFlightPeriodSpent(ctx context.Context, period string, at time.Time) error
	FlightPeriodSpent(ctx context.Context, period string) (bool, error)
}

// The tool and each user have a share, so questions cannot starve the tracking or one user the
// others.
type Budget struct {
	Monthly  int
	Tool     int
	User     int
	ResetDay int
}

// The shares are 100 and 50 units at the default of 340, and scale with the budget.
func NewBudget(monthly, resetDay int) Budget {
	return Budget{Monthly: monthly, Tool: monthly * 10 / 34, User: monthly * 5 / 34, ResetDay: resetDay}
}

func (b Budget) Period(at time.Time) (time.Time, time.Time) {
	at = at.UTC()
	start := b.resetIn(at.Year(), at.Month())
	if at.Before(start) {
		start = b.resetIn(at.Year(), at.Month()-1)
	}
	return start, b.resetIn(start.Year(), start.Month()+1)
}

func (b Budget) resetIn(year int, month time.Month) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(max(b.ResetDay, 1), last)-1)
}

func periodKey(start time.Time) string { return start.Format(time.DateOnly) }

func (b Budget) limits(purpose Purpose, principalID string) []UnitLimit {
	limits := []UnitLimit{{ScopeAll, b.Monthly}}
	if purpose == PurposeTool {
		limits = append(limits, UnitLimit{ScopeTool, b.Tool}, UnitLimit{scopeUser + principalID, b.User})
	}
	return limits
}

type requestKey struct{}

type requestInfo struct {
	purpose     Purpose
	principalID string
}

func withRequest(ctx context.Context, purpose Purpose, principalID string) context.Context {
	return context.WithValue(ctx, requestKey{}, requestInfo{purpose: purpose, principalID: principalID})
}

func requestFrom(ctx context.Context) requestInfo {
	info, _ := ctx.Value(requestKey{}).(requestInfo)
	if info.purpose == "" {
		info.purpose = PurposeTracking
	}
	return info
}

// The lock is held while waiting, so requests leave one by one.
type limiter struct {
	mu    sync.Mutex
	next  time.Time
	gap   time.Duration
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

func (l *limiter) wait(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if wait := l.next.Sub(l.now()); wait > 0 {
		if err := l.sleep(ctx, wait); err != nil {
			return err
		}
	}
	l.next = l.now().Add(l.gap)
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Sits under the retrying transport, so retries reserve units too.
type meteredTransport struct {
	next    http.RoundTripper
	units   Units
	budget  Budget
	limiter *limiter
	now     func() time.Time
	used    func(ctx context.Context, used int)
}

func (t *meteredTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	info := requestFrom(ctx)
	start, _ := t.budget.Period(t.now())
	period := periodKey(start)
	refused, err := t.units.ReserveFlightUnits(ctx, period, UnitsPerLookup, t.budget.limits(info.purpose, info.principalID))
	if err != nil {
		return nil, &budgetError{err: err}
	}
	if refused != "" {
		return nil, &spentError{scope: refused}
	}
	if t.used != nil {
		if used, err := t.units.FlightUnitsUsed(ctx, period, ScopeAll); err == nil {
			t.used(ctx, used)
		}
	}
	if err := t.limiter.wait(ctx); err != nil {
		return nil, err
	}
	response, err := t.next.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	// AeroDataBox answers 402 once the plan's units are spent.
	if response.StatusCode == http.StatusPaymentRequired || response.StatusCode == http.StatusTooManyRequests && quotaRefusal(response) {
		_ = response.Body.Close()
		return nil, t.spend(ctx, period)
	}
	for _, name := range remainingHeaders {
		value := response.Header.Get(name)
		if value == "" {
			continue
		}
		if remaining, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && remaining < UnitsPerLookup {
			// The answer still holds the flight; only the lookups after it are stopped.
			_ = t.units.MarkFlightPeriodSpent(ctx, period, t.now())
		}
	}
	return response, nil
}

func (t *meteredTransport) spend(ctx context.Context, period string) error {
	if err := t.units.MarkFlightPeriodSpent(ctx, period, t.now()); err != nil {
		return &budgetError{err: err}
	}
	return &spentError{scope: ScopeSpent}
}

// RapidAPI words a 429 as a quota exceeded when the plan's units are spent, and as a rate limit
// otherwise. The body is closed only in the former case.
func quotaRefusal(response *http.Response) bool {
	body, err := io.ReadAll(io.LimitReader(response.Body, quotaBodyBytes))
	if err != nil {
		return false
	}
	if strings.Contains(strings.ToLower(string(body)), "quota") {
		return true
	}
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(string(body)), response.Body), response.Body}
	return false
}

type spentError struct {
	scope string
}

func (e *spentError) Error() string { return fmt.Sprintf("flight units spent for %s", e.scope) }

type budgetError struct {
	err error
}

func (e *budgetError) Error() string { return "flight units: " + e.err.Error() }
func (e *budgetError) Unwrap() error { return e.err }
