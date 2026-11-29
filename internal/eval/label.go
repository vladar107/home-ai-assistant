package eval

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const labelsFileName = "labels.json"

// LabelEntry is the operator's own answer to one rubric question about one trial.
type LabelEntry struct {
	QuestionKey
	Trial     int       `json:"trial"`
	Label     string    `json:"label"`
	LabeledAt time.Time `json:"labeled_at"`
}

// LabelFile is a run's labels.json.
type LabelFile struct {
	RunID  string       `json:"run_id"`
	Labels []LabelEntry `json:"labels"`
}

func (f *LabelFile) find(key QuestionKey, trial int) (int, bool) {
	for i, entry := range f.Labels {
		if entry.QuestionKey == key && entry.Trial == trial {
			return i, true
		}
	}
	return 0, false
}

// LoadLabels reads a run's labels.json; a run with none has an empty file and found is false.
func LoadLabels(dir string) (file *LabelFile, found bool, err error) {
	file = &LabelFile{}
	found, err = loadJSON(dir, labelsFileName, file)
	return file, found, err
}

// LabelOptions configures a labelling session over one run's directory.
type LabelOptions struct {
	Dir      string
	CasesDir string
	Registry *Registry
	// All shows questions that already have a label in this run too.
	All bool
	In  io.Reader
	Out io.Writer
}

// Label shows the operator what the judge sees for each rubric question of the run's trials,
// without the judge's verdict, and records their answer after each one. The questions with the
// fewest labels across the results directory come first. It ends with the agreement per question
// for every judge that answered the run. A replay's labels would never count, so it is refused.
func Label(opts LabelOptions) error {
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	out := opts.Out
	result, err := LoadResult(opts.Dir)
	if err != nil {
		return err
	}
	if result.Replayed || result.ReplayOf != "" {
		return fmt.Errorf("run %s is a replay, whose labels never count; label its source run %s instead", result.RunID, result.ReplayOf)
	}
	cases, err := cmp.Or(opts.Registry, DefaultRegistry).LoadCases(opts.CasesDir)
	if err != nil {
		return err
	}
	byID := map[string]Case{}
	for _, c := range cases {
		byID[c.ID] = c
	}
	labels, _, err := LoadLabels(opts.Dir)
	if err != nil {
		return err
	}
	labels.RunID = result.RunID
	scan, err := scanJudgeRuns(filepath.Dir(opts.Dir), opts.Dir)
	if err != nil {
		return err
	}
	for _, note := range scan.notes {
		fmt.Fprintf(out, "left out of the agreement: %s\n", note)
	}
	counts := map[QuestionKey]int{}
	for key, n := range scan.labels {
		counts[key] = n
	}
	for _, label := range labels.Labels {
		counts[label.QuestionKey]++
	}

	questions, problems := runQuestions(result, byID)
	for _, problem := range problems {
		fmt.Fprintf(out, "not shown: %s\n", problem)
	}
	if !opts.All {
		questions = slices.DeleteFunc(questions, func(q judgeQuestion) bool {
			_, done := labels.find(q.key, q.trial)
			return done
		})
	}
	sort.SliceStable(questions, func(i, j int) bool { return counts[questions[i].key] < counts[questions[j].key] })

	in := bufio.NewReader(opts.In)
	if len(questions) == 0 {
		fmt.Fprintln(out, "nothing to label: every rubric question of the run has a label")
	}
loop:
	for i, q := range questions {
		fmt.Fprintf(out, "\n%s\n[%d/%d] %s, %d label(s) so far\n\n%s\n", strings.Repeat("=", reviewWidth), i+1, len(questions), q, counts[q.key], q.message)
		if index, done := labels.find(q.key, q.trial); done {
			fmt.Fprintf(out, "previous label: %s\n", labels.Labels[index].Label)
		}
		for {
			fmt.Fprint(out, "\nlabel [y]es [n]o [u]nknown [s]kip [q]uit: ")
			line, err := readLine(in)
			if err != nil {
				fmt.Fprintln(out)
				break loop
			}
			var label string
			switch strings.ToLower(strings.TrimSpace(line)) {
			case "y", "yes":
				label = JudgeYes
			case "n", "no":
				label = JudgeNo
			case "u", "unknown":
				label = JudgeUnknown
			case "s", "skip":
				continue loop
			case "q", "quit":
				break loop
			default:
				continue
			}
			entry := LabelEntry{QuestionKey: q.key, Trial: q.trial, Label: label, LabeledAt: time.Now().UTC()}
			if index, done := labels.find(q.key, q.trial); done {
				labels.Labels[index] = entry
			} else {
				labels.Labels = append(labels.Labels, entry)
			}
			if err := saveJSON(opts.Dir, labelsFileName, labels); err != nil {
				return err
			}
			continue loop
		}
	}
	if err := scan.add(opts.Dir); err != nil {
		return err
	}
	return writeAgreement(out, opts.Dir, scan, byID, result)
}

// writeAgreement prints, for every judge that answered the run, each of the run's questions with
// its agreement and whether it is trusted.
func writeAgreement(out io.Writer, dir string, scan *judgeScan, byID map[string]Case, result *Result) error {
	file, _, err := LoadJudgeFile(dir)
	if err != nil {
		return err
	}
	var identities []JudgeIdentity
	for _, verdict := range file.Verdicts {
		if !slices.Contains(identities, verdict.JudgeIdentity) {
			identities = append(identities, verdict.JudgeIdentity)
		}
	}
	if len(identities) == 0 {
		fmt.Fprintln(out, "\nno judge has answered this run yet, so there is no agreement to show: run the judge command")
		return nil
	}
	var keys []QuestionKey
	for _, cr := range result.Cases {
		for _, q := range byID[cr.ID].Rubric {
			keys = append(keys, QuestionKey{Case: cr.ID, Question: q.Question, Scope: q.Scope})
		}
	}
	sortKeys(keys)
	for _, identity := range identities {
		fmt.Fprintf(out, "\nagreement with judge %s (prompt %s):\n", identity.Model, shortHash(identity.PromptSHA256))
		for _, key := range keys {
			counted := scan.agreement[TrustKey{key, identity}]
			trusted := "not trusted"
			if counted.Trusted() {
				trusted = "trusted"
			}
			fmt.Fprintf(out, "  %s: %s, %d pair(s), %d operator no, %s\n", key, counted, counted.Pairs, counted.OperatorNo, trusted)
		}
	}
	fmt.Fprintf(out, "\napply the new trust to this run with: home-agent-eval judge --apply --run %s\n", result.RunID)
	return nil
}
