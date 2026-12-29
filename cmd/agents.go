package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	glean "github.com/gleanwork/api-client-go"
	"github.com/gleanwork/api-client-go/models/components"
	"github.com/gleanwork/glean-cli/internal/cmdutil"
	"github.com/gleanwork/glean-cli/internal/output"
	"github.com/spf13/cobra"
)

// agentIDRequest is a CLI-only request struct for commands whose only input
// is an agent ID. The snake_case tag matches the platform input shape;
// cmdutil transparently normalizes camelCase agentId.
type agentIDRequest struct {
	AgentID string `json:"agent_id"`
}

// agentRunRequest is the CLI request for `agents run`. The platform route
// takes the agent ID as a path parameter (POST /api/agents/{agent_id}/runs),
// so the CLI folds it into the --json body alongside the run inputs.
type agentRunRequest struct {
	AgentID       string                            `json:"agent_id"`
	Input         map[string]any                    `json:"input,omitempty"`
	Messages      []components.PlatformMessageInput `json:"messages,omitempty"`
	Metadata      map[string]any                    `json:"metadata,omitempty"`
	ExecutionMode *components.ExecutionMode         `json:"execution_mode,omitempty"`
}

// agentRunIDRequest addresses one run of an agent.
type agentRunIDRequest struct {
	AgentID string `json:"agent_id"`
	RunID   string `json:"run_id"`
}

type agentRunRespondRequest struct {
	AgentID   string                                        `json:"agent_id"`
	RunID     string                                        `json:"run_id"`
	Responses []components.PlatformAgentRunApprovalDecision `json:"responses"`
}

func NewCmdAgents() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agents",
		Short: "Manage and run Glean agents",
		Long: `Manage and run Glean agents.

Agents are AI-powered workflows that can search, reason, and act on your company's knowledge.

Agent commands are served by the platform API (/api/agents/...) and responses
use its snake_case shape. list/get/schemas fall back to the classic API with a
warning when the platform API is not enabled; run does not fall back
automatically because its request body differs between the two surfaces. Set
GLEAN_LEGACY_APIS=1 to use the classic API directly (run then expects the
classic messages/fragments body).

Set "execution_mode":"DURABLE" in the run body to start a persisted run that
returns immediately with its run ID. Use the runs subcommands to check,
cancel, or approve it; they use the platform API only.

Example:
  glean agents list
  glean agents get --json '{"agent_id":"<id>"}'
  glean agents schemas --json '{"agent_id":"<id>"}'
  glean agents run --json '{"agent_id":"<id>","input":{"query":"summarize Q1 results"}}'
  glean agents run --json '{"agent_id":"<id>","messages":[{"role":"user","content":[{"type":"text","text":"summarize Q1 results"}]}]}'
  glean agents run --json '{"agent_id":"<id>","input":{"query":"summarize Q1 results"},"execution_mode":"DURABLE"}'
  glean agents runs get --json '{"agent_id":"<id>","run_id":"<run>"}'
  glean agents runs cancel --json '{"agent_id":"<id>","run_id":"<run>"}'
  glean agents runs respond --json '{"agent_id":"<id>","run_id":"<run>","responses":[{"interaction_id":"<interaction>","decision":"APPROVE"}]}'`,
	}
	cmd.AddCommand(
		newAgentsListCmd(),
		newAgentsGetCmd(),
		newAgentsSchemasCmd(),
		newAgentsRunCmd(),
		newAgentsRunsCmd(),
	)
	return cmd
}

// agentsListTextFn renders whichever agents list shape the request produced:
// the platform response (default) or the classic response (legacy fallback).
func agentsListTextFn(w io.Writer, v any) error {
	header := []string{"ID", "NAME", "DESCRIPTION"}
	switch resp := v.(type) {
	case *components.PlatformAgentsSearchResponse:
		rows := make([][]string, len(resp.Agents))
		for i, a := range resp.Agents {
			desc := ""
			if a.Description != nil {
				desc = output.Truncate(*a.Description, 60)
			}
			rows[i] = []string{a.AgentID, a.Name, desc}
		}
		return output.WriteTable(w, header, rows)
	case *components.SearchAgentsResponse:
		rows := make([][]string, len(resp.Agents))
		for i, a := range resp.Agents {
			desc := ""
			if a.Description != nil {
				desc = output.Truncate(*a.Description, 60)
			}
			rows[i] = []string{a.AgentID, a.Name, desc}
		}
		return output.WriteTable(w, header, rows)
	default:
		return output.WriteJSON(w, v)
	}
}

func newAgentsListCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[components.PlatformAgentsSearchRequest]{
		Use:      "list",
		Short:    "List available agents",
		Endpoint: "/api/agents/search",
		TextFn:   agentsListTextFn,
		Run: func(ctx context.Context, sdk *glean.Glean, req components.PlatformAgentsSearchRequest) (any, error) {
			resp, err := sdk.Agents.Search(ctx, req)
			if err != nil {
				return nil, err
			}
			return resp.PlatformAgentsSearchResponse, nil
		},
		LegacyRun: func(ctx context.Context, sdk *glean.Glean, rawJSON []byte) (any, error) {
			var req components.SearchAgentsRequest
			if len(rawJSON) > 0 {
				if err := json.Unmarshal(rawJSON, &req); err != nil {
					return nil, fmt.Errorf("invalid --json: %w", err)
				}
			}
			resp, err := sdk.Client.Agents.List(ctx, req)
			if err != nil {
				return nil, err
			}
			return resp.SearchAgentsResponse, nil
		},
	})
}

// parseAgentIDRequest is the shared LegacyRun payload parse for get/schemas:
// the input is a bare agent ID, identical on both surfaces.
func parseAgentIDRequest(rawJSON []byte) (agentIDRequest, error) {
	var req agentIDRequest
	if err := json.Unmarshal(rawJSON, &req); err != nil {
		return req, fmt.Errorf("invalid --json: %w", err)
	}
	return req, nil
}

func newAgentsGetCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[agentIDRequest]{
		Use:          "get",
		Short:        "Get an agent by ID",
		JSONRequired: true,
		Endpoint:     "/api/agents/{agent_id}",
		Run: func(ctx context.Context, sdk *glean.Glean, req agentIDRequest) (any, error) {
			resp, err := sdk.Agents.Get(ctx, req.AgentID)
			if err != nil {
				return nil, err
			}
			return resp.PlatformAgentGetResponse, nil
		},
		LegacyRun: func(ctx context.Context, sdk *glean.Glean, rawJSON []byte) (any, error) {
			req, err := parseAgentIDRequest(rawJSON)
			if err != nil {
				return nil, err
			}
			resp, err := sdk.Client.Agents.Retrieve(ctx, req.AgentID, nil, nil)
			if err != nil {
				return nil, err
			}
			return resp.Agent, nil
		},
	})
}

func newAgentsSchemasCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[agentIDRequest]{
		Use:          "schemas",
		Short:        "Get the schemas for an agent",
		JSONRequired: true,
		Endpoint:     "/api/agents/{agent_id}/schemas",
		Run: func(ctx context.Context, sdk *glean.Glean, req agentIDRequest) (any, error) {
			resp, err := sdk.Agents.GetSchemas(ctx, req.AgentID, nil)
			if err != nil {
				return nil, err
			}
			return resp.PlatformAgentSchemasResponse, nil
		},
		LegacyRun: func(ctx context.Context, sdk *glean.Glean, rawJSON []byte) (any, error) {
			req, err := parseAgentIDRequest(rawJSON)
			if err != nil {
				return nil, err
			}
			resp, err := sdk.Client.Agents.RetrieveSchemas(ctx, req.AgentID, nil, nil)
			if err != nil {
				return nil, err
			}
			return resp.AgentSchemas, nil
		},
	})
}

func newAgentsRunCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[agentRunRequest]{
		Use:          "run",
		Short:        "Run an agent (synchronous)",
		JSONRequired: true,
		Endpoint:     "/api/agents/{agent_id}/runs",
		// The run body is user-authored and shaped differently on the two
		// surfaces (platform input/messages vs classic messages/fragments),
		// so gate-closed errors instead of silently replaying the payload.
		FallbackMode: cmdutil.FallbackEnvOnly,
		Run: func(ctx context.Context, sdk *glean.Glean, req agentRunRequest) (any, error) {
			if req.AgentID == "" {
				return nil, fmt.Errorf("agent_id is required in the --json payload")
			}
			resp, err := sdk.Agents.CreateRun(ctx, req.AgentID, components.PlatformAgentRunCreateRequest{
				Input:         req.Input,
				Messages:      req.Messages,
				Metadata:      req.Metadata,
				ExecutionMode: req.ExecutionMode,
			})
			if err != nil {
				return nil, err
			}
			// DURABLE runs answer 201 with the stored run instead of waiting.
			if resp.PlatformAgentRunWaitResponse == nil && resp.PlatformAgentRunResponse != nil {
				return resp.PlatformAgentRunResponse, nil
			}
			return resp.PlatformAgentRunWaitResponse, nil
		},
		LegacyRun: func(ctx context.Context, sdk *glean.Glean, rawJSON []byte) (any, error) {
			var req components.AgentRunCreate
			if err := json.Unmarshal(rawJSON, &req); err != nil {
				return nil, fmt.Errorf("invalid --json: %w", err)
			}
			resp, err := sdk.Client.Agents.Run(ctx, req)
			if err != nil {
				return nil, err
			}
			return resp.AgentRunWaitResponse, nil
		},
	})
}

func requireAgentRun(agentID, runID string) error {
	if agentID == "" || runID == "" {
		return fmt.Errorf("agent_id and run_id are required in the --json payload")
	}
	return nil
}

// newAgentsRunsCmd groups the platform run-lifecycle calls. The classic API
// has no equivalent, so these never fall back.
func newAgentsRunsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "Check, cancel, or approve an agent run",
	}
	cmd.AddCommand(
		cmdutil.Build(cmdutil.Spec[agentRunIDRequest]{
			Use:          "get",
			Short:        "Get the status and output of a run",
			JSONRequired: true,
			Run: func(ctx context.Context, sdk *glean.Glean, req agentRunIDRequest) (any, error) {
				if err := requireAgentRun(req.AgentID, req.RunID); err != nil {
					return nil, err
				}
				resp, err := sdk.Agents.GetRun(ctx, req.AgentID, req.RunID)
				if err != nil {
					return nil, err
				}
				return resp.PlatformAgentRunResponse, nil
			},
		}),
		cmdutil.Build(cmdutil.Spec[agentRunIDRequest]{
			Use:          "cancel",
			Short:        "Cancel a run",
			JSONRequired: true,
			Run: func(ctx context.Context, sdk *glean.Glean, req agentRunIDRequest) (any, error) {
				if err := requireAgentRun(req.AgentID, req.RunID); err != nil {
					return nil, err
				}
				resp, err := sdk.Agents.CancelRun(ctx, req.AgentID, components.PlatformAgentRunCancellationRequest{RunID: req.RunID})
				if err != nil {
					return nil, err
				}
				return resp.PlatformAgentRunResponse, nil
			},
		}),
		cmdutil.Build(cmdutil.Spec[agentRunRespondRequest]{
			Use:          "respond",
			Short:        "Approve or reject the pending actions of a run",
			JSONRequired: true,
			Run: func(ctx context.Context, sdk *glean.Glean, req agentRunRespondRequest) (any, error) {
				if err := requireAgentRun(req.AgentID, req.RunID); err != nil {
					return nil, err
				}
				if len(req.Responses) == 0 {
					return nil, fmt.Errorf("responses is required in the --json payload")
				}
				for i, r := range req.Responses {
					// Key normalization is top-level only, so a nested
					// "interactionId" would otherwise arrive here as "".
					if r.InteractionID == "" {
						return nil, fmt.Errorf("responses[%d].interaction_id is required", i)
					}
				}
				resp, err := sdk.Agents.RespondToRun(ctx, req.AgentID, components.PlatformAgentRunResponsesRequest{
					RunID:     req.RunID,
					Responses: req.Responses,
				})
				if err != nil {
					return nil, err
				}
				return resp.PlatformAgentRunResponse, nil
			},
		}),
	)
	return cmd
}
