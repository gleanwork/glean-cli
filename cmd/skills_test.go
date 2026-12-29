package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/gleanwork/glean-cli/internal/auth/authtest"
	"github.com/gleanwork/glean-cli/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runSkills(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out := bytes.NewBufferString("")
	cmd := NewCmdSkills()
	cmd.SetOut(out)
	cmd.SetErr(bytes.NewBufferString(""))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func assertRequestID(t *testing.T, out string) {
	t.Helper()
	var resp map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &resp), "output must be JSON: %s", out)
	assert.Equal(t, "r1", resp["request_id"])
}

func TestSkillsHelpListsSubcommands(t *testing.T) {
	out, err := runSkills(t, "--help")
	require.NoError(t, err)
	for _, sub := range []string{"list", "get", "versions", "validate", "create", "preview", "import", "sync"} {
		assert.Contains(t, out, sub)
	}
}

func TestSkillsRequestsReachPlatformRoutes(t *testing.T) {
	tests := []struct {
		name, method, path, query, body string
		status                          int
		args                            []string
	}{
		{name: "list", method: "GET", path: "/api/skills", query: "page_size=5",
			args: []string{"list", "--json", `{"pageSize":5}`}},
		{name: "get", method: "GET", path: "/api/skills/skill-1",
			args: []string{"get", "--json", `{"skill_id":"skill-1"}`}},
		{name: "versions", method: "GET", path: "/api/skills/skill-1/versions", query: "page_size=20",
			args: []string{"versions", "--json", `{"skillId":"skill-1"}`}},
		{name: "preview", method: "POST", path: "/api/skills/sources/preview",
			body: `{"source_url":"https://github.com/acme/skills","stream":false}`,
			args: []string{"preview", "--json", `{"source_url":"https://github.com/acme/skills"}`}},
		{name: "import", method: "POST", path: "/api/skills/import", status: 201,
			body: `{"source_urls":["https://github.com/acme/skills/tree/main/notes"]}`,
			args: []string{"import", "--json", `{"source_urls":["https://github.com/acme/skills/tree/main/notes"]}`}},
		{name: "sync", method: "POST", path: "/api/skills/skill-1/sync",
			args: []string{"sync", "--json", `{"skill_id":"skill-1"}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authtest.IsolateAuthState(t)
			mock, cleanup := testutils.SetupTestWithResponse(t, []byte(`{"request_id":"r1"}`))
			defer cleanup()
			mock.StatusCode = tt.status

			out, err := runSkills(t, tt.args...)
			require.NoError(t, err)
			assertRequestID(t, out)

			require.Len(t, mock.Requests, 1)
			req := mock.Requests[0]
			assert.Equal(t, tt.method, req.Method)
			assert.Equal(t, tt.path, req.URL.Path)
			assert.Equal(t, tt.query, req.URL.RawQuery)
			if tt.body != "" {
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				assert.JSONEq(t, tt.body, string(body))
			}
		})
	}
}

func TestSkillsValidateUploadsFile(t *testing.T) {
	authtest.IsolateAuthState(t)
	skill := []byte("---\nname: notes\ndescription: Synthetic test skill\n---\nSummarize notes.\n")
	path := filepath.Join(t.TempDir(), "SKILL.md")
	require.NoError(t, os.WriteFile(path, skill, 0o600))
	payload, err := json.Marshal(map[string]string{"file": path})
	require.NoError(t, err)

	for _, tt := range []struct {
		sub, route string
		status     int
	}{
		{"validate", "/api/skills/validation", 200},
		{"create", "/api/skills", 201},
	} {
		t.Run(tt.sub, func(t *testing.T) {
			mock, cleanup := testutils.SetupTestWithResponse(t, []byte(`{"request_id":"r1"}`))
			defer cleanup()
			mock.StatusCode = tt.status

			out, err := runSkills(t, tt.sub, "--json", string(payload))
			require.NoError(t, err)
			assertRequestID(t, out)

			require.Len(t, mock.Requests, 1)
			req := mock.Requests[0]
			assert.Equal(t, "POST", req.Method)
			assert.Equal(t, tt.route, req.URL.Path)
			require.NoError(t, req.ParseMultipartForm(1<<20))
			files := req.MultipartForm.File["file"]
			require.Len(t, files, 1)
			assert.Equal(t, "SKILL.md", files[0].Filename)
			f, err := files[0].Open()
			require.NoError(t, err)
			defer f.Close()
			got, err := io.ReadAll(f)
			require.NoError(t, err)
			assert.Equal(t, skill, got)
		})
	}
}

func TestSkillsInvalidInputSendsNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.md")
	missingJSON, err := json.Marshal(map[string]string{"file": missing})
	require.NoError(t, err)
	tests := []struct {
		name, want string
		args       []string
	}{
		{"get without id", "skill_id is required", []string{"get", "--json", `{}`}},
		{"sync without id", "skill_id is required", []string{"sync", "--json", `{}`}},
		{"versions without id", "skill_id is required", []string{"versions", "--json", `{}`}},
		{"validate without file", "file is required", []string{"validate", "--json", `{}`}},
		{"create with missing file", "reading skill file", []string{"create", "--json", string(missingJSON)}},
		{"preview without url", "source_url is required", []string{"preview", "--json", `{}`}},
		{"import without urls", "source_urls is required", []string{"import", "--json", `{}`}},
		{"get without json", "--json is required", []string{"get"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authtest.IsolateAuthState(t)
			mock, cleanup := testutils.SetupTestWithResponse(t, []byte(`{}`))
			defer cleanup()

			_, err := runSkills(t, tt.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.Empty(t, mock.Requests)
		})
	}
}

func TestSkillsDryRunDoesNotReadFile(t *testing.T) {
	out, err := runSkills(t, "validate", "--dry-run", "--json", `{"file":"./does-not-exist.md"}`)
	require.NoError(t, err)
	assert.JSONEq(t, `{"file":"./does-not-exist.md"}`, out)
}
