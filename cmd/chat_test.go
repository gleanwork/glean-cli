package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/gkampitakis/go-snaps/snaps"
	"github.com/gleanwork/glean-cli/internal/auth/authtest"
	"github.com/gleanwork/glean-cli/internal/platform"
	"github.com/gleanwork/glean-cli/internal/schema"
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
	// The fixtures are classic NDJSON chat responses.
	t.Setenv(platform.EnvLegacy, "1")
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
	// The fixtures are classic NDJSON chat responses.
	t.Setenv(platform.EnvLegacy, "1")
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

func TestChatCommand(t *testing.T) {
	// The fixtures are classic NDJSON chat responses.
	t.Setenv(platform.EnvLegacy, "1")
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

const (
	platformChatPath = "/api/chat"
	legacyChatPath   = "/rest/api/v1/chat"
)

// sseEvent formats one server-sent event the way the platform Chat API
// streams it: an event name line and a JSON data line.
func sseEvent(event, data string) string {
	return "event: " + event + "\ndata: " + data + "\n\n"
}

// platformChatStream builds a platform chat stream that sends the answer as
// text deltas and then completes with the full answer.
func platformChatStream(deltas ...string) []byte {
	var sb strings.Builder
	sb.WriteString(sseEvent("RESPONSE_CREATED", `{"type":"RESPONSE_CREATED","response_id":"resp_1"}`))
	sb.WriteString(sseEvent("RESPONSE_PROGRESS", `{"type":"RESPONSE_PROGRESS","response_id":"resp_1","text":"Searching company knowledge"}`))
	for _, d := range deltas {
		b, _ := json.Marshal(map[string]any{"type": "RESPONSE_OUTPUT_TEXT_DELTA", "response_id": "resp_1", "delta": d})
		sb.WriteString(sseEvent("RESPONSE_OUTPUT_TEXT_DELTA", string(b)))
	}
	full := strings.Join(deltas, "")
	completed, _ := json.Marshal(map[string]any{
		"type":        "RESPONSE_COMPLETED",
		"response_id": "resp_1",
		"response": map[string]any{
			"id":              "resp_1",
			"object":          "RESPONSE",
			"created_at":      "2026-01-01T00:00:00Z",
			"status":          "COMPLETED",
			"output":          []any{map[string]any{"type": "MESSAGE", "role": "ASSISTANT", "content": []any{map[string]any{"type": "OUTPUT_TEXT", "text": full}}}},
			"store":           true,
			"conversation_id": "conv_1",
			"request_id":      "req_1",
		},
	})
	sb.WriteString(sseEvent("RESPONSE_COMPLETED", string(completed)))
	return []byte(sb.String())
}

// legacyChatStream is a classic NDJSON chat response with one CONTENT message.
func legacyChatStream(text string) []byte {
	b, _ := json.Marshal(map[string]any{
		"messages": []any{map[string]any{
			"author":      "GLEAN_AI",
			"messageType": "CONTENT",
			"fragments":   []any{map[string]any{"text": text}},
		}},
	})
	return b
}

// requestBody returns the JSON body the SDK sent for req.
func requestBody(t *testing.T, req *http.Request) map[string]any {
	t.Helper()
	require.NotNil(t, req.GetBody, "request body must be replayable")
	rc, err := req.GetBody()
	require.NoError(t, err)
	raw, err := io.ReadAll(rc)
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body), "request body: %s", raw)
	return body
}

func runChat(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := NewCmdRoot()
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetArgs(append([]string{"chat"}, args...))
	err = root.Execute()
	return out.String(), errOut.String(), err
}

func TestChatCommand_UsesPlatformAPI(t *testing.T) {
	usePlatformAPIs(t)
	mock, cleanup := testutils.SetupTestWithResponse(t, platformChatStream("Hello", " world"))
	defer cleanup()

	out, _, err := runChat(t, "What can you do?")
	require.NoError(t, err)
	assert.Equal(t, "Hello world\n", out)

	require.Len(t, mock.Requests, 1)
	assert.Equal(t, platformChatPath, mock.Requests[0].URL.Path)
	assert.Equal(t, "text/event-stream", mock.Requests[0].Header.Get("Accept"))
	body := requestBody(t, mock.Requests[0])
	assert.Equal(t, "What can you do?", body["input"])
	assert.Equal(t, true, body["stream"])
	assert.Equal(t, true, body["store"])
}

func TestChatCommand_SaveFalseSetsStoreFalse(t *testing.T) {
	usePlatformAPIs(t)
	mock, cleanup := testutils.SetupTestWithResponse(t, platformChatStream("ok"))
	defer cleanup()

	_, _, err := runChat(t, "--save=false", "hi")
	require.NoError(t, err)
	require.Len(t, mock.Requests, 1)
	assert.Equal(t, false, requestBody(t, mock.Requests[0])["store"])
}

func TestChatCommand_PlatformDeltasWithoutCompletion(t *testing.T) {
	usePlatformAPIs(t)
	stream := sseEvent("RESPONSE_OUTPUT_TEXT_DELTA", `{"type":"RESPONSE_OUTPUT_TEXT_DELTA","response_id":"resp_1","delta":"partial"}`)
	_, cleanup := testutils.SetupTestWithResponse(t, []byte(stream))
	defer cleanup()

	out, _, err := runChat(t, "hi")
	require.NoError(t, err)
	assert.Equal(t, "partial\n", out)
}

func TestChatCommand_PlatformResponseFailed(t *testing.T) {
	usePlatformAPIs(t)
	stream := sseEvent("RESPONSE_OUTPUT_TEXT_DELTA", `{"type":"RESPONSE_OUTPUT_TEXT_DELTA","response_id":"resp_1","delta":"Half an"}`) +
		sseEvent("RESPONSE_FAILED", `{"type":"RESPONSE_FAILED","response_id":"resp_1","response":{"id":"resp_1","object":"RESPONSE","created_at":"2026-01-01T00:00:00Z","status":"FAILED","output":[],"store":true,"request_id":"req_1","error":{"code":"spend_limit_exceeded","message":"You have reached your spend limit."}}}`)
	_, cleanup := testutils.SetupTestWithResponse(t, []byte(stream))
	defer cleanup()

	out, _, err := runChat(t, "hi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "You have reached your spend limit.")
	assert.Contains(t, err.Error(), "spend_limit_exceeded")
	assert.Empty(t, out)
}

func TestChatCommand_GateClosedFallsBackToLegacy(t *testing.T) {
	usePlatformAPIs(t)
	platform.ResetWarnings()
	t.Cleanup(platform.ResetWarnings)
	mock, cleanup := testutils.SetupTestWithResponse(t, nil)
	defer cleanup()
	mock.Routes = map[string]testutils.MockResponse{
		platformChatPath: gateClosedResponse(),
		legacyChatPath:   {Body: legacyChatStream("Legacy answer")},
	}

	out, errOut, err := runChat(t, "hi")
	require.NoError(t, err)
	assert.Equal(t, "Legacy answer\n", out)
	assert.Contains(t, errOut, "falling back to the legacy API")

	require.Len(t, mock.Requests, 2, "platform attempt then legacy fallback")
	assert.Equal(t, platformChatPath, mock.Requests[0].URL.Path)
	assert.Equal(t, legacyChatPath, mock.Requests[1].URL.Path)
}

func TestChatCommand_LegacyEnvSkipsPlatform(t *testing.T) {
	t.Setenv(platform.EnvLegacy, "1")
	mock, cleanup := testutils.SetupTestWithResponse(t, legacyChatStream("Legacy answer"))
	defer cleanup()

	out, errOut, err := runChat(t, "hi")
	require.NoError(t, err)
	assert.Equal(t, "Legacy answer\n", out)
	assert.NotContains(t, errOut, "Warning")
	require.Len(t, mock.Requests, 1)
	assert.Equal(t, legacyChatPath, mock.Requests[0].URL.Path)
}

func TestChatCommand_DryRun(t *testing.T) {
	usePlatformAPIs(t)
	out, _, err := runChat(t, "--dry-run", "test question")
	require.NoError(t, err)

	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &req), "dry-run output must be valid JSON")
	assert.Equal(t, map[string]any{"input": "test question", "stream": true, "store": true}, req,
		"dry-run shows the platform request shape")
}

func TestChatCommand_DryRun_LegacyEnv(t *testing.T) {
	t.Setenv(platform.EnvLegacy, "1")
	out, _, err := runChat(t, "--dry-run", "--save=false", "test question")
	require.NoError(t, err)

	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &req))
	assert.Contains(t, req, "messages", "legacy dry-run shows the classic shape")
	assert.Equal(t, false, req["saveChat"])
}

func TestChatCommand_JSONPayload_Platform(t *testing.T) {
	usePlatformAPIs(t)
	mock, cleanup := testutils.SetupTestWithResponse(t, platformChatStream("4"))
	defer cleanup()

	out, _, err := runChat(t, "--json", `{"input":"What is 2+2?","store":false}`)
	require.NoError(t, err)
	assert.Equal(t, "4\n", out)
	require.Len(t, mock.Requests, 1)
	assert.Equal(t, platformChatPath, mock.Requests[0].URL.Path)
	body := requestBody(t, mock.Requests[0])
	assert.Equal(t, "What is 2+2?", body["input"])
	assert.Equal(t, false, body["store"])
	assert.Equal(t, true, body["stream"])
}

func TestChatCommand_JSONPayload_DryRun(t *testing.T) {
	usePlatformAPIs(t)
	out, _, err := runChat(t, "--dry-run", "--json", `{"input":"What is Glean?","conversation_id":"conv_1"}`)
	require.NoError(t, err)
	var req map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &req))
	assert.Equal(t, "What is Glean?", req["input"])
	assert.Equal(t, "conv_1", req["conversation_id"])
	assert.Equal(t, true, req["stream"])
}

func TestChatCommand_JSONPayload_MissingInput(t *testing.T) {
	usePlatformAPIs(t)
	_, _, err := runChat(t, "--dry-run", "--json", `{"store":false}`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "input")
}

func TestChatCommand_AgentHelpShowsPlatformSurface(t *testing.T) {
	authtest.IsolateAuthState(t)
	root := NewCmdRoot()
	buf := &bytes.Buffer{}
	root.SetOut(buf)
	root.SetArgs([]string{"agent-help", "chat", "--json"})
	require.NoError(t, root.Execute())

	var envelope struct {
		Command struct {
			Surface string `json:"surface"`
		} `json:"command"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	assert.Equal(t, schema.SurfacePlatform, envelope.Command.Surface)
}

func TestChatCommand_JSONPayload_GateClosedErrors(t *testing.T) {
	usePlatformAPIs(t)
	mock, cleanup := testutils.SetupTestWithResponse(t, nil)
	defer cleanup()
	mock.Routes = map[string]testutils.MockResponse{
		platformChatPath: gateClosedResponse(),
	}

	_, _, err := runChat(t, "--json", `{"input":"hi"}`)
	require.Error(t, err, "user-authored payloads must not silently fall back")
	assert.Contains(t, err.Error(), platform.EnvLegacy)
	require.Len(t, mock.Requests, 1, "no legacy retry for --json payloads")
}
