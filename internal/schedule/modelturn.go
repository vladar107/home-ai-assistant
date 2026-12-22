package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/thread"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const (
	TypeModelTurn = "model.turn"

	modelTurnCatchUp         = 6 * time.Hour
	modelTurnMinimumInterval = time.Hour
	maximumPromptRunes       = 10000
)

type TurnRunner interface {
	RunScheduled(ctx context.Context, principalID, turn, message string, model agentruntime.ModelEffort) (turn.ScheduledReply, error)
}

type modelTurnConfig struct {
	Prompt string `json:"prompt"`
	// "id:effort"; without it the job runs on its default.
	Model string `json:"model,omitempty"`
}

func (s *Service) ModelTurn(runner TurnRunner) JobType {
	return JobType{
		Name:            TypeModelTurn,
		Handler:         modelTurn{runner: runner, service: s},
		CatchUp:         modelTurnCatchUp,
		MinimumInterval: modelTurnMinimumInterval,
	}
}

func ModelTurnConfig(prompt string) (json.RawMessage, error) {
	return ModelTurnConfigWithModel(prompt, "")
}

// model is "id:effort", or "" for the default.
func ModelTurnConfigWithModel(prompt, model string) (json.RawMessage, error) {
	return json.Marshal(modelTurnConfig{Prompt: strings.TrimSpace(prompt), Model: model})
}

func ModelTurnPrompt(config json.RawMessage) string {
	var decoded modelTurnConfig
	if err := json.Unmarshal(config, &decoded); err != nil {
		return ""
	}
	return decoded.Prompt
}

func ModelTurnModel(config json.RawMessage) string {
	var decoded modelTurnConfig
	if err := json.Unmarshal(config, &decoded); err != nil {
		return ""
	}
	return decoded.Model
}

type modelTurn struct {
	runner  TurnRunner
	service *Service
}

func (m modelTurn) Validate(config json.RawMessage) error {
	_, err := decodeModelTurn(config)
	return err
}

func decodeModelTurn(config json.RawMessage) (modelTurnConfig, error) {
	decoder := json.NewDecoder(bytes.NewReader(config))
	decoder.DisallowUnknownFields()
	var decoded modelTurnConfig
	if err := decoder.Decode(&decoded); err != nil {
		return modelTurnConfig{}, fmt.Errorf("the job's instructions could not be read")
	}
	prompt := strings.TrimSpace(decoded.Prompt)
	switch runes := utf8.RuneCountInString(prompt); {
	case prompt == "":
		return modelTurnConfig{}, fmt.Errorf("the job's instructions are empty")
	case !utf8.ValidString(prompt):
		return modelTurnConfig{}, fmt.Errorf("the job's instructions must be valid UTF-8")
	case runes > maximumPromptRunes:
		return modelTurnConfig{}, fmt.Errorf("the job's instructions are %d characters and may be at most %d, so cut %d or more", runes, maximumPromptRunes, runes-maximumPromptRunes)
	}
	decoded.Prompt = prompt
	if decoded.Model != "" {
		model, err := agentruntime.ParseModelEffort(decoded.Model)
		if err != nil || !modelcatalog.ValidChoice(model) || model.String() != decoded.Model {
			return modelTurnConfig{}, fmt.Errorf("the job's model must be written as id:effort")
		}
	}
	return decoded, nil
}

func (m modelTurn) Run(ctx context.Context, occurrence Occurrence) (Result, error) {
	config, err := decodeModelTurn(occurrence.Config)
	if err != nil {
		return Result{Text: FailedText, ErrorKind: "config"}, nil
	}
	task := config.Prompt
	headsUp := occurrence.JobID == HeadsUpJobID(occurrence.PrincipalID)
	if headsUp {
		ctx = tools.WithCallBudget(ctx, headsUpCallBudget)
		task = HeadsUpTask(occurrence.JobID, config.Prompt)
	}
	if finding := occurrence.Condition; finding != nil {
		task = prompt.JobCondition(finding.Description, finding.Value, finding.Failed) + "\n\n" + task
	}
	if line := m.service.projectLine(ctx, occurrence); line != "" {
		task = line + "\n\n" + task
	}
	model := m.service.runModel(ctx, occurrence, config.Model)
	reply, err := m.runner.RunScheduled(ctx, occurrence.PrincipalID, outbox.ScheduledTurn(occurrence.RunID), prompt.ScheduledJob(occurrence.JobName, occurrence.ScheduledFor, occurrence.Location, task), model)
	if err != nil {
		return Result{}, err
	}
	result := Result{Text: reply.Text, ErrorKind: reply.ErrorKind, Private: reply.Private, External: reply.External}
	if reply.ErrorKind == "" && prompt.Silent(reply.Text) {
		result.Text, result.Quiet = "", true
	} else if reply.ErrorKind == "" && strings.Contains(reply.Text, prompt.NothingToAdd) {
		result.Text = strings.TrimSpace(strings.ReplaceAll(reply.Text, prompt.NothingToAdd, ""))
	}
	// A blank reply is a failed run, which gets no phrase; a quiet one gets the phrase alone.
	if headsUp && reply.ErrorKind == "" && (result.Quiet || strings.TrimSpace(result.Text) != "") {
		if block := m.service.headsUpPhraseBlock(ctx, occurrence, config.Prompt); block != "" {
			if !result.Quiet {
				block = strings.TrimSpace(result.Text) + "\n\n" + block
			}
			result.Text, result.Quiet = block, false
		}
	}
	return result, nil
}

const (
	modelSourceOwn     = "its own choice"
	modelSourceHeadsUp = "Heads-up default"
	modelSourceChat    = "chat default"
)

// The chat default may be the empty pair, which leaves the choice to Pi.
func (s *Service) jobModel(principalID, jobID, own string) (agentruntime.ModelEffort, string) {
	if own != "" {
		if model, err := agentruntime.ParseModelEffort(own); err == nil {
			return model, modelSourceOwn
		}
	}
	if jobID == HeadsUpJobID(principalID) && s.models.headsUp.Model != "" {
		return s.models.headsUp, modelSourceHeadsUp
	}
	return s.models.chat, modelSourceChat
}

func (s *Service) effectiveModel(ctx context.Context, principalID string, want agentruntime.ModelEffort) (agentruntime.ModelEffort, string) {
	model, fallback, err := modelcatalog.Effective(ctx, s.models.catalog, s.models.usage, principalID, want, s.models.chat)
	if err != nil {
		s.logger.WarnContext(ctx, "schedule.model_catalog.failed", "principal_id", principalID, "error", err)
	}
	return model, fallback
}

func (s *Service) runModel(ctx context.Context, occurrence Occurrence, own string) agentruntime.ModelEffort {
	want, source := s.jobModel(occurrence.PrincipalID, occurrence.JobID, own)
	if source == modelSourceChat {
		return agentruntime.ModelEffort{}
	}
	model, fallback := s.effectiveModel(ctx, occurrence.PrincipalID, want)
	if fallback != "" {
		s.logger.InfoContext(ctx, "schedule.model.fallback", "principal_id", occurrence.PrincipalID, "job_id", occurrence.JobID, "model", want.String(), "reason", fallback)
	}
	return model
}

func (s *Service) projectLine(ctx context.Context, occurrence Occurrence) string {
	projectID, isProject := thread.ProjectOf(occurrence.Destination)
	if !isProject || s.projects == nil {
		return ""
	}
	line, err := s.projects.ProjectLine(ctx, occurrence.PrincipalID, projectID)
	if err != nil {
		s.logger.WarnContext(ctx, "schedule.project_line.failed", "principal_id", occurrence.PrincipalID, "job_id", occurrence.JobID, "error", err)
		return ""
	}
	return line
}
