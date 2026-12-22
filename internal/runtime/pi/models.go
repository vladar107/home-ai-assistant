package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

// modelListTimeout covers starting Pi while the application itself is still starting, on the same
// slow disk and single CPU as versionTimeout.
const modelListTimeout = time.Minute

// RefreshModels asks Pi which models it offers the principal and saves them for the picker and the
// model checks, without a prompt or a session. On an error the saved list stays as it was.
func (r *Runtime) RefreshModels(ctx context.Context, principalID string) error {
	agentDir, _, workDir, err := r.principalDirectories(principalID)
	if err != nil {
		return err
	}
	release, err := r.processes.acquire(ctx, agentruntime.RunBackground)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, modelListTimeout)
	defer cancel()

	args := append(append([]string(nil), r.argsPrefix...),
		"--mode", "rpc",
		"--provider", r.provider,
		"--no-session",
		"--no-tools",
	)
	args = append(args, lockdownFlags...)
	if r.model.Model != "" {
		args = append(args, "--model", r.model.Model)
	}
	if r.model.Effort != "" {
		args = append(args, "--thinking", r.model.Effort)
	}
	environment := append(append([]string(nil), r.environment...), "PI_CODING_AGENT_DIR="+agentDir)
	process, err := r.startProcess(ctx, args, environment, workDir, maximumEventBytes)
	if err != nil {
		return err
	}
	defer process.release()
	if err := json.NewEncoder(process.stdin).Encode(map[string]string{"type": "get_available_models"}); err != nil {
		r.stopProcess(process.cmd, process.stdin, process.waitResult)
		return fmt.Errorf("send Pi model list request: request could not be written")
	}
	for {
		select {
		case event, ok := <-process.events:
			if !ok {
				exited, waitErr := r.stopProcess(process.cmd, process.stdin, process.waitResult)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := <-process.scanErrors; err != nil {
					return fmt.Errorf("read Pi output: invalid event stream")
				}
				return r.exitedEarly(ctx, principalID, "Pi runtime exited before listing its models", waitErr, exited, process.stderr)
			}
			if event.Type != "response" || event.Command != "get_available_models" {
				continue
			}
			r.stopProcess(process.cmd, process.stdin, process.waitResult)
			if !event.Success {
				return fmt.Errorf("Pi runtime did not list its models")
			}
			offered, err := offeredModels(event, r.provider)
			if err != nil {
				return fmt.Errorf("read Pi model list: %w", err)
			}
			if len(offered) == 0 {
				return fmt.Errorf("Pi runtime offers no models of the configured provider")
			}
			return modelcatalog.SaveOffered(agentDir, r.provider, offered)
		case <-ctx.Done():
			r.stopProcess(process.cmd, process.stdin, process.waitResult)
			return ctx.Err()
		}
	}
}

// offeredModels are the provider's models in Pi's answer to get_available_models.
func offeredModels(event rpcEvent, provider string) ([]json.RawMessage, error) {
	var data struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return nil, err
	}
	var offered []json.RawMessage
	for _, model := range data.Models {
		var head struct {
			Provider string `json:"provider"`
		}
		if json.Unmarshal(model, &head) == nil && head.Provider == provider {
			offered = append(offered, model)
		}
	}
	return offered, nil
}
