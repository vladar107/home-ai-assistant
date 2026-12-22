package conversation

import (
	"context"
	"errors"
	"fmt"

	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

var ErrUnsupportedChoice = errors.New("the model or effort is not available")

type LaneTurn struct {
	// Set when the catalog no longer offered the lane's choice, so the turn ran on the chat
	// default; empty when the choice was used.
	PassedOver agentruntime.ModelEffort
	// Ran is false until a turn finishes after the service started. Model is empty when the runtime
	// did not report it.
	Ran    bool
	Model  string
	Tokens agentruntime.TokenCounts
}

func (t LaneTurn) Stale() bool { return t.PassedOver.Model != "" }

// Returned as stored, even if the catalog has since dropped it; false means the lane runs on the
// chat default.
func (s *Service) Choice(ctx context.Context, lane Lane) (agentruntime.ModelEffort, bool, error) {
	return s.repository.LaneModel(ctx, lane)
}

// Reads the principal's catalog; a caller that already has the models uses SetChoiceFrom.
func (s *Service) SetChoice(ctx context.Context, lane Lane, choice agentruntime.ModelEffort) error {
	models, err := s.catalog(ctx, lane.PrincipalID)
	if err != nil {
		return err
	}
	return s.SetChoiceFrom(ctx, lane, choice, models)
}

// A nil list means the catalog could not be read, and only the pairs the configured defaults name
// are accepted. An alias level is stored as the level the model runs it as.
func (s *Service) SetChoiceFrom(ctx context.Context, lane Lane, choice agentruntime.ModelEffort, models []modelcatalog.Model) error {
	if !modelcatalog.ValidChoice(choice) {
		return fmt.Errorf("%w: %s", ErrUnsupportedChoice, choice.Effort)
	}
	if models == nil {
		models = modelcatalog.Fallback(s.config.ChatModel, s.config.TaskModel)
	}
	canonical, ok := modelcatalog.Offered(models, choice)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnsupportedChoice, choice)
	}
	choice.Effort = canonical
	if err := s.repository.SaveLaneModel(ctx, lane, choice); err != nil {
		return err
	}
	s.resetLane(lane)
	return nil
}

func (s *Service) ClearChoice(ctx context.Context, lane Lane) error {
	if err := s.repository.ClearLaneModel(ctx, lane); err != nil {
		return err
	}
	s.resetLane(lane)
	return nil
}

func (s *Service) LaneTurn(lane Lane) LaneTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.laneTurns[lane]
}

// stale reports a choice that was passed over. A catalog that cannot be read is trusted to be
// unchanged.
func (s *Service) EffectiveChoice(ctx context.Context, lane Lane) (choice agentruntime.ModelEffort, stale bool, err error) {
	choice, passedOver, _, err := s.resolveChoice(ctx, lane)
	return choice, passedOver.Model != "", err
}

// Takes models the caller already read, nil meaning the catalog could not be read, so Pi's catalog
// lock is not taken again.
func (s *Service) EffectiveChoiceFrom(ctx context.Context, lane Lane, models []modelcatalog.Model) (choice agentruntime.ModelEffort, stale bool, err error) {
	choice, passedOver, _, err := s.resolveChoiceWith(ctx, lane, func() ([]modelcatalog.Model, error) { return models, nil })
	return choice, passedOver.Model != "", err
}

// epoch is from before anything was read, which recordLaneTurn needs to ignore a turn that a later
// change has overtaken.
func (s *Service) resolveChoice(ctx context.Context, lane Lane) (choice, passedOver agentruntime.ModelEffort, epoch int, err error) {
	return s.resolveChoiceWith(ctx, lane, func() ([]modelcatalog.Model, error) { return s.catalog(ctx, lane.PrincipalID) })
}

func (s *Service) resolveChoiceWith(ctx context.Context, lane Lane, load func() ([]modelcatalog.Model, error)) (choice, passedOver agentruntime.ModelEffort, epoch int, err error) {
	s.mu.Lock()
	epoch = s.laneEpochs[lane]
	s.mu.Unlock()
	stored, found, err := s.repository.LaneModel(ctx, lane)
	if err != nil {
		return agentruntime.ModelEffort{}, agentruntime.ModelEffort{}, epoch, err
	}
	if !found {
		return s.config.ChatModel, agentruntime.ModelEffort{}, epoch, nil
	}
	models, err := load()
	if err != nil {
		return agentruntime.ModelEffort{}, agentruntime.ModelEffort{}, epoch, err
	}
	if models == nil {
		return stored, agentruntime.ModelEffort{}, epoch, nil
	}
	canonical, ok := modelcatalog.Offered(models, stored)
	if !ok {
		return s.config.ChatModel, stored, epoch, nil
	}
	stored.Effort = canonical
	return stored, agentruntime.ModelEffort{}, epoch, nil
}

// nil means the catalog cannot be read.
func (s *Service) catalog(ctx context.Context, principalID string) ([]modelcatalog.Model, error) {
	if s.config.Models == nil {
		return nil, nil
	}
	models, err := s.config.Models.Models(ctx, principalID)
	if errors.Is(err, modelcatalog.ErrUnavailable) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read model catalog: %w", err)
	}
	if models == nil {
		models = []modelcatalog.Model{}
	}
	return models, nil
}

// Also invalidates the turns still running under the old choice.
func (s *Service) resetLane(lane Lane) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.laneTurns, lane)
	s.laneEpochs[lane]++
}

func (s *Service) recordLaneTurn(lane Lane, epoch int, passedOver agentruntime.ModelEffort, result agentruntime.RunResult, succeeded bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.laneEpochs[lane] != epoch {
		return
	}
	turn := s.laneTurns[lane]
	turn.PassedOver = passedOver
	if succeeded {
		turn.Ran, turn.Model, turn.Tokens = true, result.Model, result.Tokens
	}
	s.laneTurns[lane] = turn
}
