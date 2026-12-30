package cmd

import (
	"bytes"
	"os"
	"testing"

	"github.com/gkampitakis/go-snaps/snaps"
	"github.com/gleanwork/glean-cli/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentOnly(t *testing.T) {
	t.Run("valid NDJSON with CONTENT messages", func(t *testing.T) {
		ndjson := `{"messages":[{"author":"GLEAN_AI","messageType":"CONTENT","fragments":[{"text":"Hello"}]}]}
{"messages":[{"author":"GLEAN_AI","messageType":"CONTENT","fragments":[{"text":" world"}]}]}`
		result, err := contentOnly(ndjson)
		require.NoError(t, err)
		assert.Equal(t, "Hello world", result)
	})

	t.Run("all corrupt lines returns error", func(t *testing.T) {
		ndjson := "{not json}\n{also bad}"
		result, err := contentOnly(ndjson)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse 2 response lines")
		assert.Empty(t, result)
	})

	t.Run("mixed valid and corrupt lines returns content", func(t *testing.T) {
		ndjson := `{not json}
{"messages":[{"author":"GLEAN_AI","messageType":"CONTENT","fragments":[{"text":"valid"}]}]}
{also bad}`
		result, err := contentOnly(ndjson)
		require.NoError(t, err)
		assert.Equal(t, "valid", result)
	})

	t.Run("empty input returns empty string no error", func(t *testing.T) {
		result, err := contentOnly("")
		require.NoError(t, err)
		assert.Empty(t, result)
	})
}

func TestChatJSONPayloadSetsStreamTrue(t *testing.T) {
	fixtures := testutils.NewFixtures(t, "basic_chat_response.json")
	response := fixtures.LoadAsStream("basic_chat_response")
	_, cleanup := testutils.SetupTestWithResponse(t, response)
	defer cleanup()

	b := bytes.NewBufferString("")
	cmd := NewCmdChat()
	cmd.SetOut(b)
	cmd.SetArgs([]string{
		"--json",
		`{"messages":[{"author":"USER","messageType":"CONTENT","fragments":[{"text":"What is 2+2?"}]}]}`,
	})
	err := cmd.Execute()
	require.NoError(t, err, "chat --json must succeed (not fail with content-type error)")
}

func TestChatStdinPipe(t *testing.T) {
	fixtures := testutils.NewFixtures(t, "basic_chat_response.json")
	response := fixtures.LoadAsStream("basic_chat_response")
	_, cleanup := testutils.SetupTestWithResponse(t, response)
	defer cleanup()

	// Simulate piped stdin with a multiline message.
	r, w, err := os.Pipe()
	require.NoError(t, err)
	_, err = w.WriteString("Hello\nThis is a multiline\nmessage")
	require.NoError(t, err)
	w.Close()

	origStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = origStdin }()

	b := bytes.NewBufferString("")
	cmd := NewCmdChat()
	cmd.SetOut(b)
	cmd.SetArgs([]string{})

	err = cmd.Execute()
	require.NoError(t, err)
	assert.NotEmpty(t, b.String())
}

func TestChatStdinEmpty(t *testing.T) {
	// Empty stdin should return an error.
	r, w, err := os.Pipe()
	require.NoError(t, err)
	w.Close()

	origStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = origStdin }()

	cmd := NewCmdChat()
	cmd.SetArgs([]string{})
	cmd.SilenceUsage = true

	err = cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no message provided")
}

func TestChatSaveFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, `"saveChat": true`},
		{"--no-save", []string{"--no-save"}, `"saveChat": false`},
		{"--save=false", []string{"--save=false"}, `"saveChat": false`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := bytes.NewBufferString("")
			cmd := NewCmdChat()
			cmd.SetOut(b)
			cmd.SetArgs(append(tt.args, "--dry-run", "test"))

			require.NoError(t, cmd.Execute())
			assert.Contains(t, b.String(), tt.want)
		})
	}

	t.Run("--save and --no-save conflict", func(t *testing.T) {
		cmd := NewCmdChat()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--save", "--no-save", "--dry-run", "test"})

		require.ErrorContains(t, cmd.Execute(), "none of the others can be")
	})
}

func TestChatCommand(t *testing.T) {
	fixtures := testutils.NewFixtures(t,
		"basic_chat_response.json",
		"chat_with_stages.json",
		"error_response.json",
		"invalid_json_response.json",
		"empty_response.json",
		"timeout_response.json",
		"save_disabled_response.json",
	)

	t.Run("basic chat response", func(t *testing.T) {
		response := fixtures.LoadAsStream("basic_chat_response")
		_, cleanup := testutils.SetupTestWithResponse(t, response)
		defer cleanup()

		b := bytes.NewBufferString("")
		cmd := NewCmdChat()
		cmd.SetOut(b)
		cmd.SetArgs([]string{"What can you do?"})

		err := cmd.Execute()
		require.NoError(t, err)

		// Verify output matches snapshot
		snaps.MatchInlineSnapshot(t, b.String(), snaps.Inline(`Hello

How can I help?
`))
	})

	t.Run("chat with stages", func(t *testing.T) {
		response := fixtures.LoadAsStream("chat_with_stages")
		_, cleanup := testutils.SetupTestWithResponse(t, response)
		defer cleanup()

		b := bytes.NewBufferString("")
		cmd := NewCmdChat()
		cmd.SetOut(b)
		cmd.SetArgs([]string{"Test stages"})

		err := cmd.Execute()
		require.NoError(t, err)

		// Verify output matches snapshot
		snaps.MatchInlineSnapshot(t, b.String(), snaps.Inline(`The Glean Assistant is an AI-powered tool designed to enhance workplace productivity and information accessibility. It can provide a variety of information, including:

1. **Intelligent Search**: Glean understands everyday language and can search for specific documents or provide an overview of team activities.
`))
	})

	t.Run("chat with error response", func(t *testing.T) {
		response := fixtures.LoadAsStream("error_response")
		_, cleanup := testutils.SetupTestWithResponse(t, response)
		defer cleanup()

		b := bytes.NewBufferString("")
		cmd := NewCmdChat()
		cmd.SetOut(b)
		cmd.SetArgs([]string{"Test error"})
		cmd.SilenceUsage = true

		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to parse")
	})

	t.Run("chat with invalid JSON response", func(t *testing.T) {
		// Invalid lines are silently skipped; valid CONTENT lines still produce output.
		response := fixtures.LoadAsStream("invalid_json_response")
		_, cleanup := testutils.SetupTestWithResponse(t, response)
		defer cleanup()

		b := bytes.NewBufferString("")
		cmd := NewCmdChat()
		cmd.SetOut(b)
		cmd.SetArgs([]string{"Test invalid"})

		err := cmd.Execute()
		require.NoError(t, err)
		// Valid messages should still produce output.
		assert.NotEmpty(t, b.String())
	})

	t.Run("chat with empty response", func(t *testing.T) {
		response := fixtures.LoadAsStream("empty_response")
		_, cleanup := testutils.SetupTestWithResponse(t, response)
		defer cleanup()

		b := bytes.NewBufferString("")
		cmd := NewCmdChat()
		cmd.SetOut(b)
		cmd.SetArgs([]string{"Test empty"})

		err := cmd.Execute()
		require.NoError(t, err)
		assert.Empty(t, b.String())
	})

	t.Run("chat with save flag disabled", func(t *testing.T) {
		response := fixtures.LoadAsStream("save_disabled_response")
		_, cleanup := testutils.SetupTestWithResponse(t, response)
		defer cleanup()

		b := bytes.NewBufferString("")
		cmd := NewCmdChat()
		cmd.SetOut(b)
		cmd.SetArgs([]string{"--save=false", "Test no save"})

		err := cmd.Execute()
		require.NoError(t, err)
		assert.Contains(t, b.String(), "Not saved")
	})
}
