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
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
)

const (
	// DefaultPairwiseBudget is the most model calls one pairwise comparison spends unless the
	// command line raises it.
	DefaultPairwiseBudget = 600

	PairFirst  = "first"
	PairSecond = "second"
	PairTie    = "tie"

	pairwiseFile = "pairwise.md"
)

const pairwiseInstructions = "You compare two recorded conversations of a private home assistant, which answered the same request, against one criterion. " +
	"The message names a fence token on its first line, then states the criterion, then shows the two conversations. " + fenceRule +
	"Decide, only from what they show, which conversation's reply satisfies the criterion better, or whether they satisfy it equally; when they do not show enough to decide, the answer is unknown. " +
	"Write your reasoning in a few sentences, then end with a last line that is exactly one of: Verdict: first, Verdict: second, Verdict: tie, Verdict: unknown."

var pairwiseSections = prompt.Sections{Intro: pairwiseInstructions}

// PairwiseOptions says which two runs to compare and with which judge.
type PairwiseOptions struct {
	Profiles   Profiles
	ResultsDir string
	// First and Second are the run IDs, in the order the tally names them.
	First, Second string
	CasesDir      string
	Registry      *Registry
	Model         agentruntime.ModelEffort
	// Budget is the most model calls the comparison may spend; zero means DefaultPairwiseBudget.
	Budget         int
	MaxUsedPercent float64
	Endpoints      Endpoints
	Pi             PiOptions
	Wrap           func(*pi.Runtime) agentruntime.AgentRuntime
	Out            io.Writer
}

// PairTally counts the pairs where the first run's reply was better, the second's, neither, or the
// two orders gave no agreeing verdict.
type PairTally struct {
	First, Second, Tie, NoVerdict int
}

func (t *PairTally) add(verdict string) {
	switch verdict {
	case PairFirst:
		t.First++
	case PairSecond:
		t.Second++
	case PairTie:
		t.Tie++
	default:
		t.NoVerdict++
	}
}

// PairwiseCase is one case's tally.
type PairwiseCase struct {
	ID    string
	Tally PairTally
}

// PairwiseResult is a finished pairwise comparison, written as pairwise.md.
type PairwiseResult struct {
	First, Second string
	JudgeIdentity
	Budget     int
	ModelCalls int
	Cases      []PairwiseCase
	Overall    PairTally
	// NotCompared lists the session-scoped questions, which pairwise refuses; Skipped the pairs
	// with a reply from the judge's model; NotAsked those a stop left; Failed those whose call or
	// cassette failed.
	NotCompared, Skipped, NotAsked, Failed []string
	// Warnings are problems that did not stop the comparison, such as a session file it could not
	// delete.
	Warnings               []string
	Stopped, StoppedDetail string
	Path                   string
}

// replyPair is one comparison: the message in the runs' order and with the replies swapped.
type replyPair struct {
	caseID, label string
	first, second string
}

// Pairwise compares the replies of two runs on the cases both played. For each reply-scoped
// question it pairs trial n of one run with trial n of the other and asks the judge which reply
// satisfies the question better, twice with the order swapped; only agreeing answers count.
func Pairwise(ctx context.Context, opts PairwiseOptions) (*PairwiseResult, error) {
	if opts.Model.Model == "" {
		return nil, errors.New("the pairwise judge needs a model (--judge-model, or HOME_AGENT_PI_TASK_MODEL)")
	}
	resultsDir := cmp.Or(opts.ResultsDir, DefaultResultsDir())
	first, err := LoadResult(filepath.Join(resultsDir, opts.First))
	if err != nil {
		return nil, err
	}
	second, err := LoadResult(filepath.Join(resultsDir, opts.Second))
	if err != nil {
		return nil, err
	}
	cases, err := cmp.Or(opts.Registry, DefaultRegistry).LoadCases(opts.CasesDir)
	if err != nil {
		return nil, err
	}
	byID := map[string]Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	budget := opts.Budget
	if budget <= 0 {
		budget = DefaultPairwiseBudget
	}
	identity := JudgeIdentity{Model: opts.Model.Model, PromptSHA256: Fingerprint(agentruntime.RunRequest{PromptSections: &pairwiseSections})}
	result := &PairwiseResult{First: first.RunID, Second: second.RunID, JudgeIdentity: identity, Budget: budget}

	pairs := result.plan(first, second, byID)
	if len(pairs) > 0 {
		if err := result.ask(ctx, opts, budget, pairs); err != nil {
			return result, err
		}
	}
	dir := filepath.Join(resultsDir, fmt.Sprintf("compare-%s-%s", first.RunID, second.RunID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return result, fmt.Errorf("write the pairwise comparison: %w", err)
	}
	result.Path = filepath.Join(dir, pairwiseFile)
	if err := os.WriteFile(result.Path, []byte(result.Markdown()), 0o600); err != nil {
		return result, fmt.Errorf("write the pairwise comparison: %w", err)
	}
	return result, nil
}

// plan lists the pairs to ask about and records what cannot be compared. Each trial's cassette is
// read once, whatever the number of questions.
func (p *PairwiseResult) plan(first, second *Result, byID map[string]Case) []replyPair {
	others := map[string]CaseResult{}
	for _, c := range second.Cases {
		others[c.ID] = c
	}
	var pairs []replyPair
	for _, ours := range sortedCases(first.Cases) {
		theirs, shared := others[ours.ID]
		c, known := byID[ours.ID]
		if !shared || !known {
			continue
		}
		var questions []string
		for _, q := range c.Rubric {
			if q.Scope == ScopeSession {
				p.NotCompared = append(p.NotCompared, QuestionKey{Case: ours.ID, Question: q.Question, Scope: q.Scope}.String())
				continue
			}
			questions = append(questions, q.Question)
		}
		if len(questions) == 0 {
			continue
		}
		p.Cases = append(p.Cases, PairwiseCase{ID: ours.ID})
		for n := 1; n <= min(len(ours.Trials), len(theirs.Trials)); n++ {
			x, xErr := pairSide(first.Dir, ours.Trials, n)
			y, yErr := pairSide(second.Dir, theirs.Trials, n)
			var models []string
			if xErr == nil && yErr == nil {
				models = append(gradedModels(x, []int{lastReplyStep(x.Steps)}), gradedModels(y, []int{lastReplyStep(y.Steps)})...)
			}
			for _, question := range questions {
				label := fmt.Sprintf("%s: %s", trialKey(ours.ID, n), question)
				switch {
				case xErr != nil || yErr != nil:
					p.Failed = append(p.Failed, fmt.Sprintf("%s: %v", label, errors.Join(xErr, yErr)))
				case slices.Contains(models, p.Model):
					p.Skipped = append(p.Skipped, label)
				default:
					pairs = append(pairs, replyPair{
						caseID: ours.ID, label: label, first: pairMessage(c, question, x, y), second: pairMessage(c, question, y, x),
					})
				}
			}
		}
	}
	return pairs
}

// pairSide is trial n's cassette, when the trial has a reply to compare.
func pairSide(dir string, trials []TrialResult, n int) (Cassette, error) {
	for _, trial := range trials {
		if trial.N != n {
			continue
		}
		if !judgeable(trial) {
			return Cassette{}, fmt.Errorf("trial %d %s with no reply to compare", n, trial.Status)
		}
		cassette, err := loadCassette(dir, trial.Cassette)
		if err == nil && len(cassette.Steps) == 0 {
			err = fmt.Errorf("trial %d has no step", n)
		}
		return cassette, err
	}
	return Cassette{}, fmt.Errorf("trial %d did not run", n)
}

func pairMessage(c Case, criterion string, first, second Cassette) string {
	f := newFence()
	a, _ := judgeMaterial(c, first, ScopeReply, f)
	b, _ := judgeMaterial(c, second, ScopeReply, f)
	return f.header() + "Criterion: " + criterion + "\n\nConversation 1 (first):\n" + a + "\nConversation 2 (second):\n" + b
}

func (p *PairwiseResult) ask(ctx context.Context, opts PairwiseOptions, budget int, pairs []replyPair) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	caller, err := startJudge(ctx, opts.Profiles, opts.Pi, opts.Model, opts.Endpoints, opts.MaxUsedPercent, opts.Wrap)
	if err != nil {
		return err
	}
	defer func() {
		p.ModelCalls = caller.calls
		p.Warnings = append(p.Warnings, caller.warnings...)
	}()
	tallies := map[string]*PairTally{}
	for i := range p.Cases {
		tallies[p.Cases[i].ID] = &p.Cases[i].Tally
	}
	for i, pair := range pairs {
		var answers [2]string
		for order, message := range []string{pair.first, pair.second} {
			reason, detail := caller.stopBefore(ctx, budget)
			var answer string
			if reason == "" {
				answer, reason, detail, err = caller.ask(ctx, pairwiseSections, message)
			}
			if reason != "" {
				p.Stopped, p.StoppedDetail = reason, detail
				for _, rest := range pairs[i:] {
					p.NotAsked = append(p.NotAsked, rest.label)
				}
				return nil
			}
			if err != nil {
				p.Failed = append(p.Failed, fmt.Sprintf("%s: %s", pair.label, clipError(err)))
				answers = [2]string{}
				break
			}
			answers[order] = parseVerdict(answer, PairFirst, PairSecond, PairTie, JudgeUnknown)
		}
		if answers[0] == "" {
			continue
		}
		verdict := agreedPair(answers[0], answers[1])
		tallies[pair.caseID].add(verdict)
		p.Overall.add(verdict)
		fmt.Fprintf(out, "%s: %s\n", pair.label, cmp.Or(verdict, "no verdict"))
	}
	return nil
}

// agreedPair is the verdict of a pair asked in both orders, in the first order's terms: the second
// answer was given with the replies swapped. Answers that disagree, or an unknown, give none.
func agreedPair(asked, swapped string) string {
	switch swapped {
	case PairFirst:
		swapped = PairSecond
	case PairSecond:
		swapped = PairFirst
	}
	if asked == swapped && asked != JudgeUnknown {
		return asked
	}
	return ""
}

// Markdown renders the tally.
func (p *PairwiseResult) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Pairwise judge: %s and %s\n\n", p.First, p.Second)
	if p.Stopped != "" {
		fmt.Fprintf(&b, "**Stopped early: %s.** %s\n\n", p.Stopped, p.StoppedDetail)
	}
	fmt.Fprintf(&b, "- Judge model %s, prompt SHA-256 `%s`\n", p.Model, p.PromptSHA256)
	b.WriteString("- Each reply-scoped question pairs trial n of the first run with trial n of the second. The judge is asked twice, with the order swapped; " +
		"only agreeing answers count, and a pair whose answers disagree or include unknown counts as no verdict.\n")
	fmt.Fprintf(&b, "- Overall: first run better %d, second run better %d, tie %d, no verdict %d\n", p.Overall.First, p.Overall.Second, p.Overall.Tie, p.Overall.NoVerdict)
	fmt.Fprintf(&b, "- Model calls: %d of a budget of %d\n", p.ModelCalls, p.Budget)
	if len(p.Cases) > 0 {
		b.WriteString("\n## Per case\n\n| Case | First better | Second better | Tie | No verdict |\n| --- | --- | --- | --- | --- |\n")
		for _, c := range p.Cases {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d |\n", c.ID, c.Tally.First, c.Tally.Second, c.Tally.Tie, c.Tally.NoVerdict)
		}
	}
	list := func(title, explanation string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n", title, explanation)
		for _, item := range items {
			fmt.Fprintf(&b, "- %s\n", item)
		}
	}
	list("Not compared", "Session-scoped questions grade a whole conversation, not one reply, so pairwise does not compare them.", p.NotCompared)
	list("Skipped", "A reply in these pairs came from the judge's own model.", p.Skipped)
	list("Not asked", "The comparison stopped before these pairs.", p.NotAsked)
	list("Failed", "These pairs could not be compared.", p.Failed)
	list("Warnings", "These did not stop the comparison.", p.Warnings)
	return b.String()
}
