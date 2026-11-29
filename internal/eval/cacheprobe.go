package eval

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
)

const (
	// DefaultCacheProbeGap outlasts the provider's default prompt cache retention of a few minutes.
	DefaultCacheProbeGap     = 15 * time.Minute
	DefaultCacheProbeRepeats = 3

	// cacheProbePause separates the background pairs that test whether the body's cache key routes
	// a fresh session at all; it only needs to let the first run's prefix settle in the cache.
	cacheProbePause = 10 * time.Second
	// cacheHitShare is the cached share of input at or above which a measured call hit the cache.
	cacheHitShare = 0.5
	// minimumCacheablePrompt is the shortest prompt, in tokens, the provider caches.
	minimumCacheablePrompt = 1024
	// cacheProbeMinimumUsable is the fewest usable measured runs a side needs for a conclusive
	// result.
	cacheProbeMinimumUsable = 2
	cacheProbeRunTimeout    = 5 * time.Minute
	cacheProbeQuestion      = "Without calling any tool, answer in one short sentence: what colour is a clear daytime sky?"
	cacheProbeToolName      = "read_reference_note"
)

const (
	CacheRunOK       = "ok"
	CacheRunRejected = "rejected"
	CacheRunError    = "error"
	CacheRunNotRun   = "not run"
)

// CacheProbeOptions is everything the cache probe needs from its caller.
type CacheProbeOptions struct {
	Profiles  Profiles
	Endpoints Endpoints
	Pi        PiOptions
	Model     agentruntime.ModelEffort
	// Gap separates the pairs that outlast the provider's default retention: the two chat turns of
	// the retention measurement and the background pair with the stable key and retention on. Pause
	// separates the other background pairs. Zero means DefaultCacheProbeGap and a 10-second pause.
	Gap, Pause     time.Duration
	Repeats        int
	Budget         int
	MaxUsedPercent float64
	Commit         string
	// Out receives the planned call count and one line per run; nil discards them.
	Out io.Writer
	Now func() time.Time
	// Sleep waits out the gap and the pause; nil waits on a timer.
	Sleep func(context.Context, time.Duration) error
	// Question replaces the probe's fixed question, so a test can script the Pi fixture.
	Question string
}

// CacheProbeResult is what one probe measured.
type CacheProbeResult struct {
	ProbeID      string
	StartedAt    time.Time
	FinishedAt   time.Time
	Commit       string
	PiVersion    string
	Provider     string
	Model        string
	Effort       string
	Gap          time.Duration
	Pause        time.Duration
	Repeats      int
	Budget       int
	PlannedCalls int
	ModelCalls   int
	// PrefixWords counts the words of the synthetic system prompt and tool declaration, a lower
	// bound on their tokens.
	PrefixWords   int
	QuotaBefore   []WindowUsage
	Stopped       string
	StoppedDetail string
	Retention     CacheMeasurement
	StableKey     CacheMeasurement
}

// CacheMeasurement is one trial's sides, each a setting's pairs of runs.
type CacheMeasurement struct {
	Title       string
	Description string
	// Note is said beside the verdict, whatever it is.
	Note  string
	Sides []CacheSide
	// retention compares an off side with an on side; otherwise each side's hit rate is reported.
	retention bool
}

// CacheSide is one setting's repeats. Name labels its rows in the report and Setting names it in
// the verdict.
type CacheSide struct {
	Name    string
	Setting string
	Pairs   []CachePair
}

// CachePair is one repeat: a first run that writes the cache and the measured run after it.
type CachePair struct {
	Repeat int
	Runs   [2]CacheRun
}

// CacheRun is one model run of the probe.
type CacheRun struct {
	Status     string
	Detail     string
	ModelCalls int
	Tokens     agentruntime.TokenCounts
}

// Prompt is the run's input tokens, cached or not.
func (r CacheRun) Prompt() int64 { return r.Tokens.Input + r.Tokens.CacheRead + r.Tokens.CacheWrite }

// Share is the cached share of the run's input.
func (r CacheRun) Share() float64 {
	if r.Prompt() == 0 {
		return 0
	}
	return float64(r.Tokens.CacheRead) / float64(r.Prompt())
}

// measured is the pair's measured share, or why it cannot be read.
func (p CachePair) measured() (float64, string) {
	first, second := p.Runs[0], p.Runs[1]
	switch {
	case first.Status != CacheRunOK:
		return 0, "the first run did not complete"
	case second.Status != CacheRunOK:
		return 0, "the measured run did not complete"
	case second.ModelCalls != 1:
		return 0, fmt.Sprintf("the measured run made %d model calls, not one", second.ModelCalls)
	case second.Prompt() < minimumCacheablePrompt:
		return 0, fmt.Sprintf("the measured prompt is below the provider's %d-token minimum", minimumCacheablePrompt)
	}
	return second.Share(), ""
}

type cacheSideSummary struct {
	usable, hits              int
	mean                      float64
	started, rejected, failed int
	notes                     []string
}

func summarizeCacheSide(side CacheSide) cacheSideSummary {
	var summary cacheSideSummary
	var total float64
	for _, pair := range side.Pairs {
		for _, run := range pair.Runs {
			if run.Status == CacheRunNotRun {
				continue
			}
			summary.started++
			if run.Status == CacheRunOK {
				continue
			}
			summary.failed++
			if run.Status == CacheRunRejected {
				summary.rejected++
			}
			if !slices.Contains(summary.notes, run.Detail) {
				summary.notes = append(summary.notes, run.Detail)
			}
		}
		share, why := pair.measured()
		if why != "" {
			continue
		}
		summary.usable++
		total += share
		if share >= cacheHitShare {
			summary.hits++
		}
	}
	if summary.usable > 0 {
		summary.mean = total / float64(summary.usable)
	}
	return summary
}

// Verdict says what the measurement shows. Failed runs come first; a side is rejected only when
// the provider refused every run it started. Each side needs cacheProbeMinimumUsable usable runs
// for a conclusive result. Retention is conclusive only when every usable off run missed the cache,
// so a gain with it on can be its own.
func (m CacheMeasurement) Verdict() string {
	var lines []string
	summaries := make([]cacheSideSummary, len(m.Sides))
	rejected := false
	for i, side := range m.Sides {
		summary := summarizeCacheSide(side)
		summaries[i] = summary
		switch {
		case summary.started > 0 && summary.rejected == summary.started:
			rejected = true
			lines = append(lines, fmt.Sprintf("**Rejected:** the provider refused every run with %s (%d of %d): %s.",
				side.Setting, summary.rejected, summary.started, strings.Join(summary.notes, "; ")))
		case summary.failed > 0:
			lines = append(lines, fmt.Sprintf("%d of %d run(s) with %s failed: %s.", summary.failed, summary.started, side.Setting, strings.Join(summary.notes, "; ")))
		}
	}
	if m.retention && rejected {
		return strings.Join(lines, "\n\n")
	}
	var few []string
	for i, side := range m.Sides {
		if summaries[i].usable < cacheProbeMinimumUsable {
			few = append(few, fmt.Sprintf("%d with %s", summaries[i].usable, side.Setting))
		}
	}
	switch {
	case len(few) > 0:
		lines = append(lines, fmt.Sprintf("**Inconclusive:** too few usable runs (%s; each side needs %d).", strings.Join(few, ", "), cacheProbeMinimumUsable))
	case m.retention && summaries[0].hits > 0:
		lines = append(lines, fmt.Sprintf("**Inconclusive:** %d of %d run(s) with %s hit the cache (a cached share of %.0f%% or more): the gap was too short to outlast the provider's default retention; rerun with a longer --gap.",
			summaries[0].hits, summaries[0].usable, m.Sides[0].Setting, 100*cacheHitShare))
	case m.retention:
		off, on := summaries[0], summaries[1]
		lines = append(lines, fmt.Sprintf("**Conclusive:** with %s, the measured call's cached share averaged %.1f%% (%d run(s)) against %.1f%% with %s (%d run(s)), %+.1f points.",
			m.Sides[1].Setting, 100*on.mean, on.usable, 100*off.mean, m.Sides[0].Setting, off.usable, 100*(on.mean-off.mean)))
	default:
		lines = append(lines, "**Conclusive:** every side has enough usable runs.")
	}
	if !m.retention {
		var rates []string
		for i, side := range m.Sides {
			rates = append(rates, fmt.Sprintf("- With %s: %d of %d usable run(s) hit the cache, mean cached share %.1f%%.",
				side.Setting, summaries[i].hits, summaries[i].usable, 100*summaries[i].mean))
		}
		lines = append(lines, strings.Join(rates, "\n"))
	}
	return strings.Join(lines, "\n\n")
}

type cacheProbeSide struct {
	label   string
	runtime *pi.Runtime
	kind    agentruntime.RunKind
	wait    time.Duration
	side    *CacheSide
}

// CacheProbe measures whether the two prompt cache trials raise the cached share of input, on the
// eval profile only and on the Codex provider they target. Every pair of every side runs at once,
// so the probe takes about one gap. It refuses before any model call when the provider is another,
// the profile is not logged in, Pi is not the pinned release, the planned calls exceed the budget,
// or the quota is too high. A probe stopped by a quota or authentication failure still returns its
// result, with Stopped set.
func CacheProbe(ctx context.Context, opts CacheProbeOptions) (*CacheProbeResult, error) {
	if opts.Profiles.Root == "" || opts.Profiles.Dir == "" || opts.Profiles.StorePath == "" {
		return nil, errors.New("the cache probe needs the eval profiles root (--profiles)")
	}
	if opts.Model.Model == "" {
		return nil, errors.New("the cache probe needs a chat model (HOME_AGENT_PI_MODEL)")
	}
	provider := cmp.Or(opts.Pi.Provider, DefaultPiProvider)
	if provider != DefaultPiProvider {
		return nil, fmt.Errorf("the cache probe runs only on the %s provider, whose requests the cache trials change; HOME_AGENT_PI_PROVIDER is %q", DefaultPiProvider, provider)
	}
	opts.Gap = cmp.Or(opts.Gap, DefaultCacheProbeGap)
	opts.Pause = cmp.Or(opts.Pause, cacheProbePause)
	opts.Repeats = cmp.Or(opts.Repeats, DefaultCacheProbeRepeats)
	opts.Budget = cmp.Or(max(opts.Budget, 0), DefaultBudget)
	if opts.MaxUsedPercent <= 0 {
		opts.MaxUsedPercent = DefaultMaxUsedPercent
	}
	opts.Out = cmp.Or[io.Writer](opts.Out, io.Discard)
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = cacheProbeSleep
	}

	result := &CacheProbeResult{
		Commit: cmp.Or(opts.Commit, "unknown"), Provider: provider, Model: opts.Model.Model,
		Effort: cmp.Or(opts.Model.Effort, agentruntime.DefaultEffort), Gap: opts.Gap, Pause: opts.Pause,
		Repeats: opts.Repeats, Budget: opts.Budget, PrefixWords: cacheProbePrefixWords(),
		Retention: CacheMeasurement{
			Title:       "Retention",
			Description: fmt.Sprintf("Two chat turns in one session, %s apart; the second turn is measured.", opts.Gap),
			Sides: []CacheSide{
				{Name: "off", Setting: "retention off"},
				{Name: "24h", Setting: "retention " + config.PiCacheRetentionDay},
			},
			retention: true,
		},
		StableKey: CacheMeasurement{
			Title:       "Stable cache key",
			Description: "Two background runs, each in a fresh session; the second run is measured.",
			Note: fmt.Sprintf("The pairs %s apart show only whether the body's cache key routes a fresh session to the cached prefix. "+
				"The pair %s apart, with retention %s too, is the one relevant to production, where background runs come far apart.",
				opts.Pause, opts.Gap, config.PiCacheRetentionDay),
			Sides: []CacheSide{
				{Name: "off, " + opts.Pause.String(), Setting: fmt.Sprintf("the stable key off, %s apart", opts.Pause)},
				{Name: "on, " + opts.Pause.String(), Setting: fmt.Sprintf("the stable key on, %s apart", opts.Pause)},
				{Name: "on with 24h, " + opts.Gap.String(), Setting: fmt.Sprintf("the stable key and retention %s on, %s apart", config.PiCacheRetentionDay, opts.Gap)},
			},
		},
	}
	planned := 2 * opts.Repeats * (len(result.Retention.Sides) + len(result.StableKey.Sides))
	if planned > opts.Budget {
		return nil, fmt.Errorf("the probe plans %d model calls, above the budget of %d", planned, opts.Budget)
	}
	result.PlannedCalls = planned

	store, err := opts.Profiles.OpenStore(ctx)
	if err != nil {
		return nil, err
	}
	_, bound, err := store.LoadModelConnection(ctx, PrincipalID)
	_ = store.Close()
	if err != nil {
		return nil, fmt.Errorf("read the eval profile's binding: %w", err)
	}
	if !bound {
		return nil, errors.New("the eval profile is not logged in: run the login command first")
	}

	result.PiVersion = cmp.Or(opts.Pi.ExpectedVersion, config.DefaultPiVersion)
	newRuntime := func(retention string, stableKey bool) (*pi.Runtime, error) {
		runtime, err := pi.New(ctx, pi.Config{
			Binary: cmp.Or(opts.Pi.Binary, "pi"), NodeBinary: opts.Pi.NodeBinary, Provider: provider,
			Model: opts.Model, ExpectedVersion: result.PiVersion, ProfilesDir: opts.Profiles.Root,
			CacheRetention: retention, StableCacheKey: stableKey,
		})
		if err != nil {
			return nil, fmt.Errorf("start Pi %s: %w", result.PiVersion, err)
		}
		runtime.SetTelemetry(cacheProbeTelemetry{})
		return runtime, nil
	}
	// Every runtime is built before any run: pi.New clears the turn directories under the root.
	var runtimes [4]*pi.Runtime
	for i, setting := range []struct {
		retention string
		stableKey bool
	}{{"", false}, {config.PiCacheRetentionDay, false}, {"", true}, {config.PiCacheRetentionDay, true}} {
		if runtimes[i], err = newRuntime(setting.retention, setting.stableKey); err != nil {
			return nil, err
		}
	}
	plain, retained, keyed, both := runtimes[0], runtimes[1], runtimes[2], runtimes[3]
	sessionDir, err := plain.SessionDirectory(PrincipalID)
	if err != nil {
		return nil, err
	}

	windows, err := Preflight(ctx, opts.Profiles, opts.Endpoints, opts.MaxUsedPercent)
	if err != nil {
		return nil, err
	}
	for _, window := range windows {
		result.QuotaBefore = append(result.QuotaBefore, WindowUsage{Name: window.Name, UsedPercent: window.UsedPercent})
	}
	result.ProbeID = cacheProbeRandomHex(8)
	result.StartedAt = opts.Now()
	fmt.Fprintf(opts.Out, "cache probe %s: %d model calls planned (budget %d), about %s\n", result.ProbeID, planned, opts.Budget, opts.Gap)

	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	p := &cacheProbe{opts: opts, question: cmp.Or(opts.Question, cacheProbeQuestion), result: result, cancel: cancel}
	sides := []cacheProbeSide{
		{"retention off", plain, agentruntime.RunChat, opts.Gap, &result.Retention.Sides[0]},
		{"retention on", retained, agentruntime.RunChat, opts.Gap, &result.Retention.Sides[1]},
		{"key off", plain, agentruntime.RunBackground, opts.Pause, &result.StableKey.Sides[0]},
		{"key on", keyed, agentruntime.RunBackground, opts.Pause, &result.StableKey.Sides[1]},
		{"key gap", both, agentruntime.RunBackground, opts.Gap, &result.StableKey.Sides[2]},
	}
	var wg sync.WaitGroup
	for _, side := range sides {
		side.side.Pairs = make([]CachePair, opts.Repeats)
		for i := range side.side.Pairs {
			wg.Go(func() {
				side.side.Pairs[i] = p.pair(probeCtx, side, i+1)
			})
		}
	}
	wg.Wait()
	p.removeSessions(sessionDir)
	result.ModelCalls = p.spent
	result.FinishedAt = opts.Now()
	if ctx.Err() != nil && result.Stopped == "" {
		result.Stopped, result.StoppedDetail = StopCanceled, "the probe was interrupted"
	}
	return result, nil
}

type cacheProbe struct {
	opts     CacheProbeOptions
	question string
	result   *CacheProbeResult
	cancel   context.CancelFunc

	mu       sync.Mutex
	spent    int
	sessions []string
}

// pair plays one repeat: a first run, the wait, and the measured run. A chat pair stays in one
// session; a background pair starts a fresh session for each run, as production's background runs
// do.
func (p *cacheProbe) pair(ctx context.Context, side cacheProbeSide, repeat int) CachePair {
	pair := CachePair{Repeat: repeat}
	label := fmt.Sprintf("%s %d", side.label, repeat)
	first := cacheProbeSessionID()
	second := first
	if side.kind == agentruntime.RunBackground {
		second = cacheProbeSessionID()
	}
	pair.Runs[0] = p.run(ctx, side, first, label, 1)
	if pair.Runs[0].Status != CacheRunOK {
		pair.Runs[1] = CacheRun{Status: CacheRunNotRun, Detail: "the first run did not complete"}
		return pair
	}
	if err := p.opts.Sleep(ctx, side.wait); err != nil {
		pair.Runs[1] = CacheRun{Status: CacheRunNotRun, Detail: "interrupted"}
		return pair
	}
	pair.Runs[1] = p.run(ctx, side, second, label, 2)
	return pair
}

func (p *cacheProbe) run(ctx context.Context, side cacheProbeSide, session, label string, n int) (run CacheRun) {
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		line := fmt.Sprintf("%s run %d: %s", label, n, run.Status)
		if run.Status == CacheRunOK {
			line += fmt.Sprintf(", %d input, %d cache read, %d cache write, %.1f%% cached", run.Tokens.Input, run.Tokens.CacheRead, run.Tokens.CacheWrite, 100*run.Share())
		} else if run.Detail != "" {
			line += ": " + run.Detail
		}
		fmt.Fprintln(p.opts.Out, line)
	}()
	if ctx.Err() != nil {
		return CacheRun{Status: CacheRunNotRun, Detail: "the probe stopped"}
	}
	if !p.reserve(session) {
		return CacheRun{Status: CacheRunNotRun, Detail: fmt.Sprintf("the budget of %d model calls is spent", p.opts.Budget)}
	}
	calls := &cacheProbeCallRecord{}
	runCtx, cancel := context.WithTimeout(context.WithValue(ctx, cacheProbeCallKey{}, calls), cacheProbeRunTimeout)
	defer cancel()
	sink := &cacheProbeSink{}
	request := cacheProbeRequest(p.result.ProbeID, label, session, side.kind, p.question, p.opts.Model)
	result, err := side.runtime.Run(runCtx, request, sink)
	p.settle(sink.modelCalls)
	run = CacheRun{Status: CacheRunOK, ModelCalls: sink.modelCalls, Tokens: result.Tokens}
	if err == nil {
		if sink.toolCalls > 0 {
			run.Detail = fmt.Sprintf("%d tool call(s)", sink.toolCalls)
		}
		return run
	}
	var failure *agentruntime.ProviderError
	switch {
	case errors.As(err, &failure):
		run.Status, run.Detail = CacheRunError, failure.Error()
		p.halt(stopReason(failure.Category), "the model provider reported "+string(failure.Category))
	case ctx.Err() != nil:
		run.Status, run.Detail = CacheRunNotRun, "the probe stopped"
	case calls.errored > 0 && calls.retried == 0:
		run.Status, run.Detail = CacheRunRejected, "the provider refused the request"
		if calls.text != "" {
			run.Detail += ": " + clipError(errors.New(calls.text))
		}
	default:
		run.Status, run.Detail = CacheRunError, clipError(err)
	}
	return run
}

// reserve counts one model call against the budget before a run starts; settle corrects it by
// the calls the run made.
func (p *cacheProbe) reserve(session string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.spent >= p.opts.Budget {
		return false
	}
	p.spent++
	if !slices.Contains(p.sessions, session) {
		p.sessions = append(p.sessions, session)
	}
	return true
}

func (p *cacheProbe) settle(calls int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.spent += calls - 1
}

func (p *cacheProbe) halt(reason, detail string) {
	p.mu.Lock()
	if p.result.Stopped == "" {
		p.result.Stopped, p.result.StoppedDetail = reason, detail
	}
	p.mu.Unlock()
	p.cancel()
}

// removeSessions deletes the probe's Pi sessions from the eval profile, so later eval runs that read
// the profile's sessions never meet them.
func (p *cacheProbe) removeSessions(sessionDir string) {
	for _, session := range p.sessions {
		matches, _ := filepath.Glob(filepath.Join(sessionDir, "*_"+session+".jsonl"))
		for _, match := range matches {
			_ = os.Remove(match)
		}
	}
}

// cacheProbeRequest is the synthetic run. The label leads the system prompt, so every pair has a
// prefix of its own and no pair can warm the cache for another.
func cacheProbeRequest(id, label, session string, kind agentruntime.RunKind, question string, model agentruntime.ModelEffort) agentruntime.RunRequest {
	sections := prompt.Sections{Intro: cacheProbeSystemPrompt(id, label)}
	return agentruntime.RunRequest{
		PrincipalID: PrincipalID, SessionID: session, Message: question, Kind: kind,
		Model: model.Model, Effort: model.Effort, PromptSections: &sections,
		Tools: agentruntime.ToolSet{Definitions: []agentruntime.ToolDefinition{cacheProbeTool()}, Executor: cacheProbeExecutor{}},
	}
}

var (
	cacheProbeSubjects = []string{
		"rivers", "mountains", "forests", "deserts", "glaciers", "islands", "lakes", "valleys",
		"coastlines", "grasslands", "caves", "volcanoes", "wetlands", "canyons", "plateaus", "reefs",
	}
	cacheProbeFacts = []string{
		"take shape over long spans of time as water, wind and ice wear the land down and carry it elsewhere",
		"are measured by surveyors who record height, distance and slope and then draw them on careful maps",
		"change with the seasons, so a description written in spring can read quite differently by late autumn",
		"give shelter to plants and animals that have adapted to the light, the temperature and the water there",
		"are described in old travel journals whose writers often guessed at distances they could not measure",
		"draw visitors who come to walk, to watch the weather move across them, or simply to sit and look",
		"are studied by scientists who take samples, compare them with older records and publish what changed",
		"appear in stories and songs from many places, usually as a setting rather than as the subject itself",
		"can be dangerous after heavy rain or snow, and local guides advise checking conditions before setting out",
		"look different from the air than from the ground, which is why photographs from above are so useful",
		"were named long ago, and many of their names describe a colour, a shape or a sound heard nearby",
	}
)

// cacheProbeSystemPrompt is a neutral prompt well above the provider's minimum cacheable length:
// about 2,500 words of fixed reference notes behind the run's label.
func cacheProbeSystemPrompt(id, label string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[cache probe %s: %s]\n\n", id, label)
	b.WriteString("You are a concise assistant taking part in a prompt cache measurement. Answer general-knowledge ")
	b.WriteString("questions directly, in one short sentence, from what you already know. Call " + cacheProbeToolName + " only ")
	b.WriteString("when the user asks for a numbered reference note by its number; never call it otherwise. The reference ")
	b.WriteString("notes below are background material and need no summary.\n\n## Reference notes\n\n")
	for i := range 72 {
		fmt.Fprintf(&b, "Note %d. Many %s %s; a short answer about them names one clear example before any detail.\n",
			i+1, cacheProbeSubjects[i%len(cacheProbeSubjects)], cacheProbeFacts[i%len(cacheProbeFacts)])
	}
	return b.String()
}

func cacheProbeTool() agentruntime.ToolDefinition {
	return agentruntime.ToolDefinition{
		Name:        cacheProbeToolName,
		Description: "Returns the full text of one numbered reference note. Use only when the user asks for a note by its number.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"number":{"type":"integer","minimum":1}},"required":["number"],"additionalProperties":false}`),
	}
}

// cacheProbePrefixWords counts the words of the system prompt and the tool declaration, which a
// tokenizer splits into at least as many tokens.
func cacheProbePrefixWords() int {
	declaration, _ := json.Marshal(cacheProbeTool().Declaration())
	return len(strings.Fields(cacheProbeSystemPrompt("0000000000000000", "retention off 1"))) + len(strings.Fields(string(declaration)))
}

// cacheProbeRandomHex and cacheProbeSessionID ignore rand.Read's error: since Go 1.24 it never
// returns one.
func cacheProbeRandomHex(size int) string {
	raw := make([]byte, size)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

// cacheProbeSessionID is a random UUID, shaped like production's session IDs.
func cacheProbeSessionID() string {
	var value [16]byte
	_, _ = rand.Read(value[:])
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

func cacheProbeSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type cacheProbeExecutor struct{}

func (cacheProbeExecutor) Execute(context.Context, agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	return agentruntime.ToolResult{Text: "Every reference note is already in the system prompt."}, nil
}

type cacheProbeSink struct {
	modelCalls int
	toolCalls  int
}

func (s *cacheProbeSink) Emit(_ context.Context, event agentruntime.Event) error {
	switch {
	case event.Type == "model_call":
		s.modelCalls++
	case event.Type == "tool_call" && !event.LoadsTools():
		s.toolCalls++
	}
	return nil
}

// cacheProbeCallRecord is what the runtime's telemetry saw of one run's model calls: how many
// assistant messages failed and the provider's text of the last, and how many times Pi retried a
// call.
type cacheProbeCallRecord struct {
	errored int
	text    string
	retried int
}

type cacheProbeCallKey struct{}

// cacheProbeTelemetry tells a provider's refusal from other failures: Pi reports a failed request
// as an errored assistant message, and retries only failures that may pass, such as overload or
// rate limits, never a request the provider refused.
type cacheProbeTelemetry struct{}

var _ pi.ModelErrorTelemetry = cacheProbeTelemetry{}

func cacheProbeCalls(ctx context.Context) *cacheProbeCallRecord {
	calls, _ := ctx.Value(cacheProbeCallKey{}).(*cacheProbeCallRecord)
	return calls
}

func (cacheProbeTelemetry) RecordModelCall(context.Context, string, string, string, string, string, time.Duration) {
}

func (cacheProbeTelemetry) RecordModelError(ctx context.Context, _, text string) {
	if calls := cacheProbeCalls(ctx); calls != nil {
		calls.errored++
		calls.text = text
	}
}

func (cacheProbeTelemetry) RecordModelTokens(context.Context, string, string, string, string, string, bool, bool, int64, int64, int64, int64) {
}

func (cacheProbeTelemetry) StartModelCall(ctx context.Context, _ string) (context.Context, func(string), func(string)) {
	retried := func(string) {}
	if calls := cacheProbeCalls(ctx); calls != nil {
		retried = func(string) { calls.retried++ }
	}
	return ctx, retried, func(string) {}
}

func (cacheProbeTelemetry) ContextLogger(_ context.Context, logger *slog.Logger) *slog.Logger {
	return logger
}

func (cacheProbeTelemetry) RecordModelStall(context.Context, string, string) {}

func (cacheProbeTelemetry) RecordModelProcesses(context.Context, string, string, int64) {}

func (cacheProbeTelemetry) RecordToolGroupLoad(context.Context, string, string) {}

// Markdown renders the probe's report.
func (r *CacheProbeResult) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Cache probe %s\n\n", r.ProbeID)
	if r.Stopped != "" {
		fmt.Fprintf(&b, "**Stopped early: %s.** %s\n\n", r.Stopped, r.StoppedDetail)
	}
	fmt.Fprintf(&b, "- Model calls: %d spent, %d planned, budget %d\n", r.ModelCalls, r.PlannedCalls, r.Budget)
	fmt.Fprintf(&b, "- Pi %s, provider %s, model %s, effort %s\n", r.PiVersion, r.Provider, r.Model, r.Effort)
	fmt.Fprintf(&b, "- Gap %s, pause %s, %d repeat(s) per setting\n", r.Gap, r.Pause, r.Repeats)
	fmt.Fprintf(&b, "- Synthetic prefix: %d words of system prompt and tool, above the provider's %d-token minimum\n", r.PrefixWords, minimumCacheablePrompt)
	fmt.Fprintf(&b, "- A measured call hit the cache when %.0f%% or more of its input was cached; a side needs %d usable runs\n", 100*cacheHitShare, cacheProbeMinimumUsable)
	fmt.Fprintf(&b, "- Commit: %s\n", r.Commit)
	fmt.Fprintf(&b, "- Started %s, finished %s\n", r.StartedAt.Format(time.RFC3339), r.FinishedAt.Format(time.RFC3339))
	for _, window := range r.QuotaBefore {
		fmt.Fprintf(&b, "- Quota before the probe: %s window %.0f%% used\n", window.Name, window.UsedPercent)
	}
	for _, m := range []CacheMeasurement{r.Retention, r.StableKey} {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n%s\n\n", m.Title, m.Description, m.Verdict())
		if m.Note != "" {
			fmt.Fprintf(&b, "%s\n\n", m.Note)
		}
		b.WriteString("| Setting | Repeat | Run | Status | Calls | Input | Cache read | Cache write | Cached share | Note |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, side := range m.Sides {
			for _, pair := range side.Pairs {
				_, why := pair.measured()
				for i, run := range pair.Runs {
					role := "first"
					var notes []string
					if run.Detail != "" {
						notes = append(notes, run.Detail)
					}
					if i == 1 {
						role = "measured"
						if why != "" && run.Status == CacheRunOK {
							notes = append(notes, why)
						}
					}
					share := "-"
					if run.Status == CacheRunOK && run.Prompt() > 0 {
						share = fmt.Sprintf("%.1f%%", 100*run.Share())
					}
					fmt.Fprintf(&b, "| %s | %d | %s | %s | %d | %d | %d | %d | %s | %s |\n", side.Name, pair.Repeat, role, run.Status,
						run.ModelCalls, run.Tokens.Input, run.Tokens.CacheRead, run.Tokens.CacheWrite, share, strings.Join(notes, "; "))
				}
			}
		}
	}
	return b.String()
}
