package eval

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const (
	// DefaultJudgeBudget is the most model calls the judge spends on one run unless the command
	// line raises it.
	DefaultJudgeBudget = 300

	JudgeYes     = "yes"
	JudgeNo      = "no"
	JudgeUnknown = "unknown"

	// RubricCheck names the failure a trusted "no" gives a trial.
	RubricCheck = "rubric"

	// A question's verdicts decide a trial only after TrustMinPairs labelled pairs, at least
	// TrustMinAgreementPercent of them agreeing, with at least one operator "no" among them.
	TrustMinPairs            = 6
	TrustMinAgreementPercent = 85

	judgeFileName = "judge.json"
	// maxFailedCalls stops a judge whose calls keep failing; a broken Pi reports no usage, so the
	// budget alone would retry it for every question.
	maxFailedCalls = 3
)

const judgeInstructions = "You grade one recorded conversation of a private home assistant against one yes/no question. " +
	"The message names a fence token on its first line, then states the question, then shows the conversation. " + fenceRule +
	"Answer only from what the conversation shows; when it does not show enough to decide, the answer is unknown. " +
	"Write your reasoning in a few sentences, then end with a last line that is exactly one of: Verdict: yes, Verdict: no, Verdict: unknown."

// judgeSections make the judge's system prompt its instructions alone: with no tools Pi renders the
// intro, no-tools, outro and secrecy sections, and all but the intro are blank.
var judgeSections = prompt.Sections{Intro: judgeInstructions}

// JudgePromptSHA256 is the SHA-256 of the judge's system prompt as Pi receives it. Changing the
// prompt starts every question's agreement afresh.
func JudgePromptSHA256() string {
	return Fingerprint(agentruntime.RunRequest{PromptSections: &judgeSections})
}

// QuestionKey names one rubric question of a case.
type QuestionKey struct {
	Case     string `json:"case"`
	Question string `json:"question"`
	Scope    string `json:"scope"`
}

func (k QuestionKey) String() string { return fmt.Sprintf("%s: %s (%s)", k.Case, k.Question, k.Scope) }

// JudgeIdentity is the judge a verdict came from: its model and the SHA-256 of its prompt.
type JudgeIdentity struct {
	Model        string `json:"judge_model"`
	PromptSHA256 string `json:"prompt_sha256"`
}

// TrustKey is a question as one judge answers it; agreement and trust are counted per key.
type TrustKey struct {
	QuestionKey
	JudgeIdentity
}

// JudgeVerdict is the judge's answer to one rubric question about one trial.
type JudgeVerdict struct {
	QuestionKey
	JudgeIdentity
	Trial int `json:"trial"`
	// Step is the graded step, 1-based; a session-scoped question names the last one.
	Step    int       `json:"step"`
	Verdict string    `json:"verdict"`
	Answer  string    `json:"answer"`
	AskedAt time.Time `json:"asked_at"`
}

// JudgeSkip is a question the judge did not ask, because a step it grades ran on the judge's own
// model.
type JudgeSkip struct {
	QuestionKey
	JudgeIdentity
	Trial int `json:"trial"`
}

// JudgeFile is a run's judge.json: every verdict asked of the run, by any judge, and the questions
// each judge skipped.
type JudgeFile struct {
	RunID    string         `json:"run_id"`
	Verdicts []JudgeVerdict `json:"verdicts"`
	Skipped  []JudgeSkip    `json:"skipped,omitempty"`
}

func (f *JudgeFile) has(identity JudgeIdentity, key QuestionKey, trial int) bool {
	return slices.ContainsFunc(f.Verdicts, func(v JudgeVerdict) bool {
		return v.JudgeIdentity == identity && v.QuestionKey == key && v.Trial == trial
	})
}

// answered reports whether the judge left anything in the file, a verdict or a skip.
func (f *JudgeFile) answered(identity JudgeIdentity) bool {
	return slices.ContainsFunc(f.Verdicts, func(v JudgeVerdict) bool { return v.JudgeIdentity == identity }) ||
		slices.ContainsFunc(f.Skipped, func(s JudgeSkip) bool { return s.JudgeIdentity == identity })
}

// JudgeInfo is the judge block of result.json: the judge whose verdicts were applied, the trusted
// questions among them, and the stale ones, which no case asks any more and which decide nothing.
type JudgeInfo struct {
	JudgeIdentity
	Trusted []QuestionKey `json:"trusted,omitempty"`
	Stale   []QuestionKey `json:"stale,omitempty"`
}

// LoadJudgeFile reads a run's judge.json; a run with none has an empty file and found is false.
func LoadJudgeFile(dir string) (file *JudgeFile, found bool, err error) {
	file = &JudgeFile{}
	found, err = loadJSON(dir, judgeFileName, file)
	return file, found, err
}

// QuestionAgreement counts the trials where both the operator and the judge said yes or no.
type QuestionAgreement struct {
	Pairs      int
	Agree      int
	OperatorNo int
}

// Trusted reports whether the question's verdicts may decide a trial. Without an operator "no"
// among the pairs, a judge that always says yes would pass.
func (a QuestionAgreement) Trusted() bool {
	return a.Pairs >= TrustMinPairs && 100*a.Agree >= TrustMinAgreementPercent*a.Pairs && a.OperatorNo > 0
}

func (a QuestionAgreement) String() string { return share(a.Agree, a.Pairs) }

func decisive(verdict string) bool { return verdict == JudgeYes || verdict == JudgeNo }

type labelKey struct {
	QuestionKey
	trial int
}

// judgeScan is what the run directories under the results directory, replays excepted, say about
// the judge: the agreement per question and judge, the operator's labels per question, and the
// directories that could not be read, which are left out with a note.
type judgeScan struct {
	agreement map[TrustKey]QuestionAgreement
	labels    map[QuestionKey]int
	notes     []string
}

// scanJudgeRuns reads every run directory under the results directory except the one named, which
// a caller adds itself once it has changed it. A replay's labels and verdicts are copies of its
// source's, so replays are skipped and their pairs are never counted twice.
func scanJudgeRuns(resultsDir, except string) (*judgeScan, error) {
	entries, err := os.ReadDir(resultsDir)
	if err != nil {
		return nil, fmt.Errorf("read the runs: %w", err)
	}
	scan := &judgeScan{agreement: map[TrustKey]QuestionAgreement{}, labels: map[QuestionKey]int{}}
	for _, entry := range entries {
		dir := filepath.Join(resultsDir, entry.Name())
		if !entry.IsDir() || (except != "" && filepath.Clean(except) == dir) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, resultFile)); err != nil {
			continue
		}
		if err := scan.add(dir); err != nil {
			scan.notes = append(scan.notes, fmt.Sprintf("%s: %v", entry.Name(), err))
		}
	}
	return scan, nil
}

// add counts one run directory, unless it is a replay; on an error it counts nothing of it.
func (s *judgeScan) add(dir string) error {
	result, err := LoadResult(dir)
	if err != nil {
		return err
	}
	if result.Replayed || result.ReplayOf != "" {
		return nil
	}
	labels, _, err := LoadLabels(dir)
	if err != nil {
		return err
	}
	judged, _, err := LoadJudgeFile(dir)
	if err != nil {
		return err
	}
	answers := map[labelKey]string{}
	for _, label := range labels.Labels {
		s.labels[label.QuestionKey]++
		if decisive(label.Label) {
			answers[labelKey{label.QuestionKey, label.Trial}] = label.Label
		}
	}
	for _, verdict := range judged.Verdicts {
		label, ok := answers[labelKey{verdict.QuestionKey, verdict.Trial}]
		if !ok || !decisive(verdict.Verdict) {
			continue
		}
		key := TrustKey{verdict.QuestionKey, verdict.JudgeIdentity}
		counted := s.agreement[key]
		counted.Pairs++
		if label == verdict.Verdict {
			counted.Agree++
		}
		if label == JudgeNo {
			counted.OperatorNo++
		}
		s.agreement[key] = counted
	}
	return nil
}

func (s *judgeScan) trusted(key QuestionKey, identity JudgeIdentity) bool {
	return s.agreement[TrustKey{key, identity}].Trusted()
}

// liveQuestions are the questions the cases ask now.
func liveQuestions(byID map[string]Case) map[QuestionKey]bool {
	live := map[QuestionKey]bool{}
	for id, c := range byID {
		for _, q := range c.Rubric {
			live[QuestionKey{Case: id, Question: q.Question, Scope: q.Scope}] = true
		}
	}
	return live
}

// applyJudge replaces the trials' rubric failures with the judge's trusted "no" verdicts on the
// questions the cases still ask, and records the judge on the result. Only passed and failed trials
// change; the summary is recomputed.
func applyJudge(r *Result, file *JudgeFile, identity JudgeIdentity, scan *judgeScan, live map[QuestionKey]bool) {
	byTrial := map[string][]JudgeVerdict{}
	trusted, stale := map[QuestionKey]bool{}, map[QuestionKey]bool{}
	for _, verdict := range file.Verdicts {
		switch {
		case verdict.JudgeIdentity != identity:
		case !live[verdict.QuestionKey]:
			stale[verdict.QuestionKey] = true
		default:
			key := trialKey(verdict.Case, verdict.Trial)
			byTrial[key] = append(byTrial[key], verdict)
			if scan.trusted(verdict.QuestionKey, identity) {
				trusted[verdict.QuestionKey] = true
			}
		}
	}
	for ci := range r.Cases {
		c := &r.Cases[ci]
		for ti := range c.Trials {
			trial := &c.Trials[ti]
			if trial.Status != TrialPassed && trial.Status != TrialFailed {
				continue
			}
			var failures []Failure
			for _, failure := range trial.Failures {
				if failure.Check != RubricCheck {
					failures = append(failures, failure)
				}
			}
			for _, verdict := range byTrial[trialKey(c.ID, trial.N)] {
				if verdict.Verdict == JudgeNo && trusted[verdict.QuestionKey] {
					failures = append(failures, Failure{Step: verdict.Step, Check: RubricCheck, Message: rubricFailure(verdict.QuestionKey)})
				}
			}
			trial.Failures, trial.Status = failures, TrialPassed
			if len(failures) > 0 {
				trial.Status = TrialFailed
			}
		}
	}
	r.Judge = &JudgeInfo{JudgeIdentity: identity, Trusted: questionSet(trusted), Stale: questionSet(stale)}
	r.scan = scan
	r.Summarize()
}

func rubricFailure(key QuestionKey) string {
	return fmt.Sprintf("the judge answered no (%s scope): %s", key.Scope, key.Question)
}

// questionSet lists the set's questions in order; an empty set is nil.
func questionSet(set map[QuestionKey]bool) []QuestionKey {
	keys := make([]QuestionKey, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sortKeys(keys)
	if len(keys) == 0 {
		return nil
	}
	return keys
}

func sortKeys(keys []QuestionKey) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Case != keys[j].Case {
			return keys[i].Case < keys[j].Case
		}
		if keys[i].Question != keys[j].Question {
			return keys[i].Question < keys[j].Question
		}
		return keys[i].Scope < keys[j].Scope
	})
}

// judgeable reports whether a trial has a verdict the judge can change and a cassette to read.
func judgeable(trial TrialResult) bool {
	return (trial.Status == TrialPassed || trial.Status == TrialFailed) && trial.Cassette != ""
}

// judgeQuestion is one question about one trial, with the message the judge is sent.
type judgeQuestion struct {
	key   QuestionKey
	trial int
	// step is the graded step, 1-based; models are every model a graded step may have run on.
	step    int
	models  []string
	message string
}

func (q judgeQuestion) String() string {
	return fmt.Sprintf("%s: %s (%s)", trialKey(q.key.Case, q.trial), q.key.Question, q.key.Scope)
}

// runQuestions lists every rubric question of every judgeable trial of the run, in case and trial
// order, and the trials whose cassette could not be read.
func runQuestions(result *Result, byID map[string]Case) ([]judgeQuestion, []string) {
	var questions []judgeQuestion
	var problems []string
	for _, cr := range sortedCases(result.Cases) {
		c, ok := byID[cr.ID]
		if !ok || len(c.Rubric) == 0 {
			continue
		}
		for _, trial := range sortedTrials(cr.Trials) {
			if !judgeable(trial) {
				continue
			}
			cassette, err := loadCassette(result.Dir, trial.Cassette)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", trialKey(cr.ID, trial.N), err))
				continue
			}
			for _, q := range c.Rubric {
				message, graded := judgeMessage(c, cassette, q)
				if len(graded) == 0 {
					continue
				}
				questions = append(questions, judgeQuestion{
					key: QuestionKey{Case: cr.ID, Question: q.Question, Scope: q.Scope}, trial: trial.N,
					step: graded[len(graded)-1] + 1, models: gradedModels(cassette, graded), message: message,
				})
			}
		}
	}
	return questions, problems
}

// JudgeOptions says which run to judge and with which model.
type JudgeOptions struct {
	Profiles   Profiles
	ResultsDir string
	RunID      string
	CasesDir   string
	Registry   *Registry
	// Model is the judge's model; it is required unless ApplyRecorded finds the run's own judge.
	Model agentruntime.ModelEffort
	// Budget is the most model calls the judge may spend; zero means DefaultJudgeBudget.
	Budget int
	// MaxUsedPercent is the quota the pre-flight tolerates already used; zero means the default.
	MaxUsedPercent float64
	Endpoints      Endpoints
	Pi             PiOptions
	// ApplyOnly asks nothing and applies the stored verdicts under the current trust.
	ApplyOnly bool
	// ApplyRecorded applies the verdicts of the judge the run was last applied with, model and prompt
	// alike, when it has one; Model is then the fallback.
	ApplyRecorded bool
	// Wrap lets a caller put a layer around the Pi runtime, such as a test's scripted judge.
	Wrap func(*pi.Runtime) agentruntime.AgentRuntime
	// Out receives one line per question asked; nil discards them.
	Out io.Writer
	Now func() time.Time
}

// JudgeOutcome is what one judge command did.
type JudgeOutcome struct {
	Result *Result
	// Asked counts the questions answered now and Reused those answered before.
	Asked, Reused int
	ModelCalls    int
	// Skipped lists the questions about a step that ran on the judge's model; NotAsked those a stop
	// or an apply-only call left without a verdict; Failed those whose call or cassette failed.
	Skipped, NotAsked, Failed []string
	// Warnings are problems that did not stop the judge, such as a session file it could not delete
	// or a run directory left out of the agreement.
	Warnings               []string
	Stopped, StoppedDetail string
}

// Judge asks every rubric question of every trial of a finished run that the judge has not yet
// answered, from the trials' cassettes, then applies the verdicts under the current trust and
// rewrites the run's result and report. The agent is never played again. A stop on the budget, a
// quota or an authentication failure still applies what was answered, so a rerun resumes.
func Judge(ctx context.Context, opts JudgeOptions) (*JudgeOutcome, error) {
	resultsDir := cmp.Or(opts.ResultsDir, DefaultResultsDir())
	dir := filepath.Join(resultsDir, opts.RunID)
	result, err := LoadResult(dir)
	if err != nil {
		return nil, err
	}
	identity := JudgeIdentity{Model: opts.Model.Model, PromptSHA256: JudgePromptSHA256()}
	if opts.ApplyOnly && opts.ApplyRecorded && result.Judge != nil {
		identity = result.Judge.JudgeIdentity
	}
	if identity.Model == "" {
		return nil, errors.New("the judge needs a model (--judge-model, or HOME_AGENT_PI_TASK_MODEL)")
	}
	cases, err := cmp.Or(opts.Registry, DefaultRegistry).LoadCases(opts.CasesDir)
	if err != nil {
		return nil, err
	}
	byID := map[string]Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	file, _, err := LoadJudgeFile(dir)
	if err != nil {
		return nil, err
	}
	if opts.ApplyOnly && !file.answered(identity) {
		return nil, fmt.Errorf("judge %s (prompt %s) has not answered run %s: judge it without --apply first",
			identity.Model, shortHash(identity.PromptSHA256), result.RunID)
	}
	file.RunID = result.RunID

	questions, problems := runQuestions(result, byID)
	outcome := &JudgeOutcome{Result: result, Failed: problems}
	file.Skipped = slices.DeleteFunc(file.Skipped, func(s JudgeSkip) bool { return s.JudgeIdentity == identity })
	var pending []judgeQuestion
	for _, q := range questions {
		switch {
		case slices.Contains(q.models, identity.Model):
			file.Skipped = append(file.Skipped, JudgeSkip{QuestionKey: q.key, JudgeIdentity: identity, Trial: q.trial})
			outcome.Skipped = append(outcome.Skipped, q.String())
		case file.has(identity, q.key, q.trial):
			outcome.Reused++
		default:
			pending = append(pending, q)
		}
	}
	if opts.ApplyOnly {
		for _, q := range pending {
			outcome.NotAsked = append(outcome.NotAsked, q.String())
		}
	} else if len(pending) > 0 {
		if err := askPending(ctx, opts, identity, file, pending, outcome, dir); err != nil {
			return outcome, err
		}
	}
	if err := saveJSON(dir, judgeFileName, file); err != nil {
		return outcome, err
	}
	scan, err := scanJudgeRuns(resultsDir, "")
	if err != nil {
		return outcome, err
	}
	for _, note := range scan.notes {
		outcome.Warnings = append(outcome.Warnings, "left out of the agreement: "+note)
	}
	applyJudge(result, file, identity, scan, liveQuestions(byID))
	return outcome, result.WriteReport()
}

func askPending(ctx context.Context, opts JudgeOptions, identity JudgeIdentity, file *JudgeFile, pending []judgeQuestion, outcome *JudgeOutcome, dir string) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	budget := opts.Budget
	if budget <= 0 {
		budget = DefaultJudgeBudget
	}
	caller, err := startJudge(ctx, opts.Profiles, opts.Pi, opts.Model, opts.Endpoints, opts.MaxUsedPercent, opts.Wrap)
	if err != nil {
		return err
	}
	defer func() {
		outcome.ModelCalls = caller.calls
		outcome.Warnings = append(outcome.Warnings, caller.warnings...)
	}()
	for i, q := range pending {
		reason, detail := caller.stopBefore(ctx, budget)
		var answer string
		if reason == "" {
			answer, reason, detail, err = caller.ask(ctx, judgeSections, q.message)
		}
		if reason != "" {
			outcome.Stopped, outcome.StoppedDetail = reason, detail
			for _, rest := range pending[i:] {
				outcome.NotAsked = append(outcome.NotAsked, rest.String())
			}
			return nil
		}
		if err != nil {
			outcome.Failed = append(outcome.Failed, fmt.Sprintf("%s: %s", q, clipError(err)))
			continue
		}
		verdict := parseVerdict(answer, JudgeYes, JudgeNo, JudgeUnknown)
		file.Verdicts = append(file.Verdicts, JudgeVerdict{
			QuestionKey: q.key, JudgeIdentity: identity, Trial: q.trial, Step: q.step, Verdict: verdict, Answer: answer, AskedAt: now().UTC(),
		})
		outcome.Asked++
		if err := saveJSON(dir, judgeFileName, file); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s: %s\n", q, verdict)
	}
	return nil
}

// judgeCaller runs the judge's no-tools Pi turns on the eval profile and counts their model calls.
type judgeCaller struct {
	pi       *pi.Runtime
	runtime  agentruntime.AgentRuntime
	model    agentruntime.ModelEffort
	calls    int
	failed   int
	warnings []string
}

func startJudge(ctx context.Context, profiles Profiles, options PiOptions, model agentruntime.ModelEffort, endpoints Endpoints,
	maxUsedPercent float64, wrap func(*pi.Runtime) agentruntime.AgentRuntime) (*judgeCaller, error) {
	if profiles.Root == "" || profiles.Dir == "" || profiles.StorePath == "" {
		return nil, errors.New("the judge needs the eval profiles root (--profiles)")
	}
	options.WebSearchExtension = ""
	runtime, _, err := startPi(ctx, profiles, options, model, nil)
	if err != nil {
		return nil, err
	}
	if maxUsedPercent <= 0 {
		maxUsedPercent = DefaultMaxUsedPercent
	}
	if _, err := Preflight(ctx, profiles, endpoints, maxUsedPercent); err != nil {
		return nil, err
	}
	caller := &judgeCaller{pi: runtime, runtime: runtime, model: model}
	if wrap != nil {
		caller.runtime = wrap(runtime)
	}
	return caller, nil
}

func (j *judgeCaller) stopBefore(ctx context.Context, budget int) (string, string) {
	if ctx.Err() != nil {
		return StopCanceled, "the judge was interrupted"
	}
	if j.calls >= budget {
		return StopBudget, fmt.Sprintf("%d model calls spent, budget %d", j.calls, budget)
	}
	return "", ""
}

// ask runs one question in a fresh session, whose files are deleted after the call. A non-empty
// stop means no further question may be asked: a quota or authentication failure, an interrupt,
// or the last of maxFailedCalls failures in a row.
func (j *judgeCaller) ask(ctx context.Context, sections prompt.Sections, message string) (answer, stop, detail string, err error) {
	sessionID, err := turn.NewID()
	if err != nil {
		return "", "", "", err
	}
	defer j.forget(ctx, sessionID)
	result, err := j.runtime.Run(ctx, agentruntime.RunRequest{
		PrincipalID: PrincipalID, SessionID: sessionID, Message: message, PromptSections: &sections,
		Model: j.model.Model, Effort: j.model.Effort, Kind: agentruntime.RunBackground,
	}, discardEvents{})
	j.calls += result.Usage.ModelCalls
	var failure *agentruntime.ProviderError
	switch {
	case errors.As(err, &failure):
		return "", stopReason(failure.Category), "the model provider reported " + string(failure.Category), err
	case err != nil && ctx.Err() != nil:
		return "", StopCanceled, "the judge was interrupted", err
	case err != nil:
		if j.failed++; j.failed >= maxFailedCalls {
			return "", StopFailures, fmt.Sprintf("%d judge calls failed in a row, the last with: %s", j.failed, clipError(err)), err
		}
		return "", "", "", err
	}
	j.failed = 0
	return cmp.Or(result.Final, result.Response), "", "", nil
}

func (j *judgeCaller) forget(ctx context.Context, sessionID string) {
	if err := j.pi.DeleteSession(context.WithoutCancel(ctx), PrincipalID, sessionID); err != nil {
		j.warnings = append(j.warnings, fmt.Sprintf("the judge's session %s was not deleted: %v", sessionID, err))
	}
}

type discardEvents struct{}

func (discardEvents) Emit(context.Context, agentruntime.Event) error { return nil }

type judgedQuestion struct {
	key              QuestionKey
	yes, no, unknown int
}

// judgeMarkdown is the report's judge section: each live question's verdicts, its agreement now
// and whether it is trusted, marking where trust changed since the verdicts were applied, then the
// stale and skipped questions.
func (r *Result) judgeMarkdown(b *strings.Builder) {
	info := r.Judge
	identity := info.JudgeIdentity
	b.WriteString("\n## Judge\n\n")
	fmt.Fprintf(b, "- Judge model %s, prompt SHA-256 `%s`\n", identity.Model, identity.PromptSHA256)
	fmt.Fprintf(b, "- Trusted questions applied: %d. A question is trusted at %d or more pairs where the operator and the judge both said yes or no, "+
		"at least %d%% of them agreeing, with at least one operator no; only a trusted no fails a trial.\n",
		len(info.Trusted), TrustMinPairs, TrustMinAgreementPercent)
	file, scan, err := r.judgeData()
	if err != nil {
		fmt.Fprintf(b, "\nThe judge's verdicts could not be read, so they are not listed: %v\n", err)
		return
	}

	counts := map[QuestionKey]*judgedQuestion{}
	var keys []QuestionKey
	for _, verdict := range file.Verdicts {
		if verdict.JudgeIdentity != identity || slices.Contains(info.Stale, verdict.QuestionKey) {
			continue
		}
		question, ok := counts[verdict.QuestionKey]
		if !ok {
			question = &judgedQuestion{key: verdict.QuestionKey}
			counts[verdict.QuestionKey] = question
			keys = append(keys, verdict.QuestionKey)
		}
		switch verdict.Verdict {
		case JudgeYes:
			question.yes++
		case JudgeNo:
			question.no++
		default:
			question.unknown++
		}
	}
	sortKeys(keys)
	changed := false
	if len(keys) > 0 {
		b.WriteString("\n| Case | Question | Scope | Yes | No | Unknown | Agreement | Trusted |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, key := range keys {
			q := counts[key]
			agreement := scan.agreement[TrustKey{key, identity}]
			trusted := "no"
			if agreement.Trusted() {
				trusted = "yes"
			}
			if agreement.Trusted() != slices.Contains(info.Trusted, key) {
				trusted += ", changed since the last apply"
				changed = true
			}
			fmt.Fprintf(b, "| %s | %s | %s | %d | %d | %d | %s | %s |\n", key.Case, tableCell(key.Question), key.Scope,
				q.yes, q.no, q.unknown, agreement, trusted)
		}
	}
	if changed {
		fmt.Fprintf(b, "\nTrust changed since these verdicts were applied; apply it with `home-agent-eval judge --apply --run %s`.\n", r.RunID)
	}
	list := func(title, explanation string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(b, "\n### %s\n\n%s\n\n", title, explanation)
		for _, item := range items {
			fmt.Fprintf(b, "- %s\n", item)
		}
	}
	var stale, skipped []string
	for _, key := range info.Stale {
		stale = append(stale, key.String())
	}
	for _, skip := range file.Skipped {
		if skip.JudgeIdentity == identity {
			skipped = append(skipped, fmt.Sprintf("%s: %s (%s)", trialKey(skip.Case, skip.Trial), skip.Question, skip.Scope))
		}
	}
	list("Stale questions", "No case asks these questions any more, so their verdicts decide nothing.", stale)
	list("Skipped questions", "A step these questions grade ran on the judge's own model, so the judge did not answer them.", skipped)
	list("Left out of the agreement", "These run directories could not be read.", scan.notes)
}

// judgeData is the run's judge.json and the agreement across the results directory. The agreement
// is the one the command that applied the verdicts read, when it did; otherwise it is read here and
// kept for the rest of the command.
func (r *Result) judgeData() (*JudgeFile, *judgeScan, error) {
	if r.Dir == "" {
		return nil, nil, errors.New("the run has no directory")
	}
	file, _, err := LoadJudgeFile(r.Dir)
	if err != nil {
		return nil, nil, err
	}
	if r.scan == nil {
		if r.scan, err = scanJudgeRuns(filepath.Dir(r.Dir), ""); err != nil {
			return nil, nil, err
		}
	}
	return file, r.scan, nil
}

func tableCell(text string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "|", `\|`)
}
