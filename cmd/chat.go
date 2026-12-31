package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/briandowns/spinner"
	glean "github.com/gleanwork/api-client-go"
	"github.com/gleanwork/api-client-go/models/components"
	"github.com/gleanwork/api-client-go/models/operations"
	gleanClient "github.com/gleanwork/glean-cli/internal/client"
	"github.com/gleanwork/glean-cli/internal/output"
	"github.com/gleanwork/glean-cli/internal/platform"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// platformChatEndpoint is the platform Chat API route that serves glean chat.
const platformChatEndpoint = "/api/chat"

// contentOnly extracts the user-visible text from a chat NDJSON stream.
// It skips UPDATE/CONTROL/DEBUG messages (internal reasoning/progress)
// and only collects CONTENT message fragments, stripping stage preamble lines.
func contentOnly(ndjson string) (string, error) {
	var sb strings.Builder
	var parseErrors int
	for _, line := range strings.Split(ndjson, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var resp components.ChatResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			parseErrors++
			continue
		}
		for _, msg := range resp.Messages {
			// Only CONTENT messages carry user-facing text.
			if msg.MessageType != nil && *msg.MessageType != components.MessageTypeContent {
				continue
			}
			for _, frag := range msg.Fragments {
				if frag.Text != nil && *frag.Text != "" {
					sb.WriteString(*frag.Text)
				}
			}
		}
	}
	result := sb.String()
	if result == "" && parseErrors > 0 {
		return "", fmt.Errorf("failed to parse %d response lines", parseErrors)
	}
	return result, nil
}

// NewCmdChat creates and returns the chat command.
func NewCmdChat() *cobra.Command {
	var saveChat bool
	var jsonPayload string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "chat [message]",
		Short: "Have a conversation with Glean's chat API",
		Long: `Have a conversation with Glean's chat API.

The chat API allows you to have natural language conversations with Glean's AI.

Chat is served by the platform Chat API (POST /api/chat). If the platform API
is not enabled on your instance, the command falls back to the classic API
with a warning; set GLEAN_LEGACY_APIS=1 to use the classic API directly.

When called without arguments, reads a message from stdin (type your message
and press Ctrl+D to send). This enables multiline input and piping.

Example:
  glean chat "What are the company holidays?"
  glean chat --no-save "What is the headcount?"
  glean chat --json '{"input":"What is Glean?","store":false}'
  glean chat --dry-run "test question"
  echo "What is Glean?" | glean chat
  glean chat                                # interactive multiline input, Ctrl+D to send`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if jsonPayload == "" && len(args) == 0 {
				message, err := readStdin()
				if err != nil {
					return err
				}
				args = []string{message}
			}

			// --json path: the payload shape is coupled to the endpoint, so a
			// user-authored body is never replayed against the other surface.
			// Platform shape by default; classic shape under GLEAN_LEGACY_APIS=1.
			if jsonPayload != "" {
				if platform.Legacy() {
					return runLegacyJSONChat(cmd, jsonPayload, dryRun)
				}
				var req operations.PlatformChatCreateStreamRequest
				if err := json.Unmarshal([]byte(jsonPayload), &req); err != nil {
					return fmt.Errorf("invalid --json payload: %w", err)
				}
				if req.Input.Str == nil && req.Input.ArrayOfPlatformChatInputMessage == nil {
					return fmt.Errorf("invalid --json payload: input is required")
				}
				if dryRun {
					return output.WriteJSON(cmd.OutOrStdout(), req)
				}
				sdk, err := gleanClient.NewFromConfig()
				if err != nil {
					return err
				}
				text, err := runPlatformChat(cmd.Context(), sdk, req)
				if err != nil {
					if platform.IsGateClosed(err) {
						return platform.GateClosedErr(platformChatEndpoint, err)
					}
					return err
				}
				return writeChatText(cmd, text)
			}

			question := args[0]
			if dryRun {
				if platform.Legacy() {
					return output.WriteJSON(cmd.OutOrStdout(), buildLegacyChatRequest(question, saveChat))
				}
				return output.WriteJSON(cmd.OutOrStdout(), buildPlatformChatRequest(question, saveChat))
			}
			return executeChatMessage(cmd, question, saveChat)
		},
	}

	cmd.Flags().StringVar(&jsonPayload, "json", "", "Complete JSON request body in the platform shape (overrides all other flags); with GLEAN_LEGACY_APIS=1, parsed as the classic shape")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print the request body without sending it")
	cmd.Flags().BoolVar(&saveChat, "save", true, "Persist this conversation to chat history (use --no-save for agent/script use to avoid polluting history)")

	return cmd
}

// readStdin reads a message from standard input. When stdin is a terminal
// (interactive mode), it prints a prompt so the user knows to type and press
// Ctrl+D. When stdin is a pipe, it reads silently.
func readStdin() (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintln(os.Stderr, "Enter your message (press Ctrl+D to send):")
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", fmt.Errorf("reading stdin: %w", err)
	}
	message := strings.TrimSpace(string(data))
	if message == "" {
		return "", fmt.Errorf("no message provided")
	}
	return message, nil
}

// buildPlatformChatRequest builds the platform Chat API request for a single
// user message. saveChat maps to store: false runs the turn ephemerally.
func buildPlatformChatRequest(question string, saveChat bool) operations.PlatformChatCreateStreamRequest {
	return operations.PlatformChatCreateStreamRequest{
		Input: operations.CreatePlatformChatCreateStreamInputStr(question),
		Store: &saveChat,
	}
}

// buildLegacyChatRequest builds the classic /rest/api/v1/chat request for a
// single user message.
func buildLegacyChatRequest(question string, saveChat bool) components.ChatRequest {
	stream := true
	return components.ChatRequest{
		Messages: []components.ChatMessage{
			{
				Author:      components.AuthorUser.ToPointer(),
				MessageType: components.MessageTypeContent.ToPointer(),
				Fragments:   []components.ChatMessageFragment{{Text: &question}},
			},
		},
		AgentConfig: &components.AgentConfig{
			Agent: components.AgentEnumDefault.ToPointer(),
			Mode:  components.ModeDefault.ToPointer(),
		},
		SaveChat: &saveChat,
		Stream:   &stream,
	}
}

// executeChatMessage sends a plain message through the platform Chat API,
// falling back to the classic API when the platform API is gated off.
func executeChatMessage(cmd *cobra.Command, question string, saveChat bool) error {
	sdk, err := gleanClient.NewFromConfig()
	if err != nil {
		return err
	}
	text, err := withSpinner(func() (string, error) {
		result, _, err := platform.Run(cmd.Context(), cmd.ErrOrStderr(), platformChatEndpoint,
			func(ctx context.Context) (any, error) {
				return runPlatformChat(ctx, sdk, buildPlatformChatRequest(question, saveChat))
			},
			func(ctx context.Context) (any, error) {
				return runLegacyChat(ctx, sdk, buildLegacyChatRequest(question, saveChat))
			},
		)
		if err != nil {
			return "", err
		}
		text, _ := result.(string)
		return text, nil
	})
	if err != nil {
		return err
	}
	return writeChatText(cmd, text)
}

// runLegacyJSONChat handles --json under GLEAN_LEGACY_APIS=1: the payload is
// parsed as the classic /rest/api/v1/chat request shape, exactly as before
// the platform migration.
func runLegacyJSONChat(cmd *cobra.Command, jsonPayload string, dryRun bool) error {
	var req components.ChatRequest
	if err := json.Unmarshal([]byte(jsonPayload), &req); err != nil {
		return fmt.Errorf("invalid --json payload: %w", err)
	}
	stream := true
	req.Stream = &stream
	if dryRun {
		return output.WriteJSON(cmd.OutOrStdout(), req)
	}
	sdk, err := gleanClient.NewFromConfig()
	if err != nil {
		return err
	}
	text, err := runLegacyChat(cmd.Context(), sdk, req)
	if err != nil {
		return err
	}
	return writeChatText(cmd, text)
}

// runPlatformChat streams a turn from the platform Chat API and returns the
// assistant's answer. Progress events are skipped. The completed response
// carries the full answer; the text deltas are used if the stream ends
// without one. A RESPONSE_FAILED event is returned as an error.
func runPlatformChat(ctx context.Context, sdk *glean.Glean, req operations.PlatformChatCreateStreamRequest) (string, error) {
	resp, err := sdk.Chat.CreateStream(ctx, req)
	if err != nil {
		return "", fmt.Errorf("chat request failed: %w", err)
	}
	events := resp.PlatformChatStreamEventServerSentEvent
	if events == nil {
		return "", nil
	}
	defer events.Close()

	var deltas strings.Builder
	var completed string
	for events.Next() {
		ev := events.Value()
		switch ev.Type {
		case components.PlatformChatStreamEventServerSentEventTypeResponseOutputTextDelta:
			deltas.WriteString(ev.PlatformChatStreamOutputTextDeltaServerSentEvent.Data.Delta)
		case components.PlatformChatStreamEventServerSentEventTypeResponseCompleted:
			completed = platformChatOutputText(ev.PlatformChatStreamResponseCompletedServerSentEvent.Data.Response.Output)
		case components.PlatformChatStreamEventServerSentEventTypeResponseFailed:
			chatErr := ev.PlatformChatStreamResponseFailedServerSentEvent.Data.Response.Error
			if chatErr.Code != nil && *chatErr.Code != "" {
				return "", fmt.Errorf("chat failed (%s): %s", *chatErr.Code, chatErr.Message)
			}
			return "", fmt.Errorf("chat failed: %s", chatErr.Message)
		default:
			// RESPONSE_CREATED, RESPONSE_PROGRESS and RESPONSE_OUTPUT_TEXT_DONE
			// carry nothing the final answer needs.
		}
	}
	if err := events.Err(); err != nil {
		return "", fmt.Errorf("reading chat stream: %w", err)
	}
	if completed != "" {
		return completed, nil
	}
	return deltas.String(), nil
}

// platformChatOutputText joins the text of every output message.
func platformChatOutputText(messages []components.PlatformChatOutputMessage) string {
	var sb strings.Builder
	for _, msg := range messages {
		for _, content := range msg.Content {
			sb.WriteString(content.Text)
		}
	}
	return sb.String()
}

// runLegacyChat sends a classic ChatRequest and returns the user-visible
// text. Only CONTENT messages are kept; UPDATE/CONTROL/DEBUG (internal
// reasoning) are filtered.
func runLegacyChat(ctx context.Context, sdk *glean.Glean, chatReq components.ChatRequest) (string, error) {
	resp, err := sdk.Client.Chat.CreateStream(ctx, chatReq, nil)
	if err != nil {
		return "", fmt.Errorf("chat request failed: %w", err)
	}
	if resp.ChatRequestStream == nil {
		return "", nil
	}
	return contentOnly(*resp.ChatRequestStream)
}

// withSpinner runs fn with a spinner showing until it returns.
func withSpinner(fn func() (string, error)) (string, error) {
	spin := spinner.New(spinner.CharSets[14], 100*time.Millisecond)
	spin.Prefix = "  "
	spin.Start()
	defer spin.Stop()
	return fn()
}

// writeChatText writes the answer to cmd.OutOrStdout(). The full answer is
// collected before printing so agents get a clean, complete string without
// per-token newlines.
func writeChatText(cmd *cobra.Command, text string) error {
	if text == "" {
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), strings.TrimSpace(text))
	return nil
}
