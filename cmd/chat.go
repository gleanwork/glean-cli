package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/briandowns/spinner"
	"github.com/gleanwork/api-client-go/models/components"
	gleanClient "github.com/gleanwork/glean-cli/internal/client"
	"github.com/gleanwork/glean-cli/internal/output"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// contentOnly extracts the user-visible text from a chat NDJSON stream.
// It skips UPDATE/CONTROL/DEBUG messages (internal reasoning/progress)
// and only collects CONTENT message fragments, stripping stage preamble lines.
// An ERROR message means the server could not finish the answer: contentOnly
// returns an error carrying its text, with any answer text that came before it.
func contentOnly(ndjson string) (string, error) {
	var sb strings.Builder
	var chatErr error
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
			if err := gleanClient.ChatMessageError(msg); err != nil && chatErr == nil {
				chatErr = err
			}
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
	if chatErr != nil {
		return result, chatErr
	}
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

When called without arguments, reads a message from stdin (type your message
and press Ctrl+D to send). This enables multiline input and piping.

Example:
  glean chat "What are the company holidays?"
  glean chat --no-save "What is the headcount?"
  glean chat --json '{"messages":[{"author":"USER","messageType":"CONTENT","fragments":[{"text":"What is Glean?"}]}]}'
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
			if jsonPayload != "" {
				var chatReq components.ChatRequest
				if err := json.Unmarshal([]byte(jsonPayload), &chatReq); err != nil {
					return fmt.Errorf("invalid --json payload: %w", err)
				}
				stream := true
				chatReq.Stream = &stream
				if dryRun {
					return output.WriteJSON(cmd.OutOrStdout(), chatReq)
				}
				return executeChat(cmd, chatReq, false)
			}
			if dryRun {
				q := args[0]
				save := saveChat
				stream := true
				agentDefault := components.AgentEnumDefault
				modeDefault := components.ModeDefault
				authorUser := components.AuthorUser
				chatReq := components.ChatRequest{
					Messages: []components.ChatMessage{{
						Author:      authorUser.ToPointer(),
						MessageType: components.MessageTypeContent.ToPointer(),
						Fragments:   []components.ChatMessageFragment{{Text: &q}},
					}},
					AgentConfig: &components.AgentConfig{Agent: agentDefault.ToPointer(), Mode: modeDefault.ToPointer()},
					SaveChat:    &save,
					Stream:      &stream,
				}
				return output.WriteJSON(cmd.OutOrStdout(), chatReq)
			}
			return executeChatMessage(cmd, args[0], saveChat)
		},
	}

	cmd.Flags().StringVar(&jsonPayload, "json", "", "Complete JSON chat request body (overrides all other flags)")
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

// executeChatMessage builds a ChatRequest from a plain message string and calls executeChat.
func executeChatMessage(cmd *cobra.Command, question string, saveChat bool) error {
	agentDefault := components.AgentEnumDefault
	modeDefault := components.ModeDefault
	authorUser := components.AuthorUser
	save := saveChat
	stream := true

	chatReq := components.ChatRequest{
		Messages: []components.ChatMessage{
			{
				Author:      authorUser.ToPointer(),
				MessageType: components.MessageTypeContent.ToPointer(),
				Fragments:   []components.ChatMessageFragment{{Text: &question}},
			},
		},
		AgentConfig: &components.AgentConfig{
			Agent: agentDefault.ToPointer(),
			Mode:  modeDefault.ToPointer(),
		},
		SaveChat: &save,
		Stream:   &stream,
	}
	return executeChat(cmd, chatReq, true)
}

// executeChat sends a ChatRequest and writes the response to cmd.OutOrStdout().
// Only CONTENT messages are shown — UPDATE/CONTROL/DEBUG (internal reasoning)
// are filtered. The full response is collected before printing so agents get
// a clean, complete string without per-token newlines.
func executeChat(cmd *cobra.Command, chatReq components.ChatRequest, showSpinner bool) error {
	ctx := cmd.Context()

	sdk, err := gleanClient.NewFromConfig()
	if err != nil {
		return err
	}

	spin := spinner.New(spinner.CharSets[14], 100*time.Millisecond)
	spin.Prefix = "  "
	if showSpinner {
		spin.Start()
		defer spin.Stop()
	}

	resp, err := sdk.Client.Chat.CreateStream(ctx, chatReq, nil)
	if err != nil {
		return fmt.Errorf("chat request failed: %w", err)
	}
	spin.Stop()

	if resp.ChatRequestStream == nil {
		return nil
	}

	// On an error, text holds the part of the answer that arrived before it.
	text, err := contentOnly(*resp.ChatRequestStream)
	if text != "" {
		fmt.Fprintln(cmd.OutOrStdout(), strings.TrimSpace(text))
	}
	return err
}
