package wiring

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/vladar107/home-ai-assistant/internal/connection"
)

// ModelLists saves the models the runtime offers a principal.
type ModelLists interface {
	RefreshModels(ctx context.Context, principalID string) error
}

// modelListRefresh refreshes every connected principal's model list once, in the background, so a
// new Pi release's models can be chosen before the principal's first turn on it.
type modelListRefresh struct {
	lists       ModelLists
	connections *connection.Service
	principals  []string
	logger      *slog.Logger

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (m *modelListRefresh) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for _, principalID := range m.principals {
			if err := m.refresh(ctx, principalID); err != nil {
				if ctx.Err() != nil {
					return
				}
				m.logger.Warn("pi.models.refresh_failed", "principal_id", principalID, "error", err)
			}
		}
	}()
	return nil
}

func (m *modelListRefresh) refresh(ctx context.Context, principalID string) error {
	connected, err := m.connections.Ready(ctx, principalID)
	if err != nil || !connected {
		return err
	}
	return m.lists.RefreshModels(ctx, principalID)
}

func (m *modelListRefresh) Shutdown(ctx context.Context) error {
	if m.cancel == nil {
		return nil
	}
	m.cancel()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop refreshing model lists: %w", ctx.Err())
	}
}
