package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	glean "github.com/gleanwork/api-client-go"
	"github.com/gleanwork/api-client-go/models/components"
	"github.com/gleanwork/api-client-go/models/operations"
	"github.com/gleanwork/glean-cli/internal/cmdutil"
	"github.com/spf13/cobra"
)

type skillIDRequest struct {
	SkillID string `json:"skill_id"`
}

type skillsPageRequest struct {
	PageSize *int64  `json:"page_size,omitempty"`
	Cursor   *string `json:"cursor,omitempty"`
}

type skillVersionsRequest struct {
	SkillID  string  `json:"skill_id"`
	PageSize *int64  `json:"page_size,omitempty"`
	Cursor   *string `json:"cursor,omitempty"`
}

// skillFileRequest names a local SKILL.md, .zip, or .skill bundle to upload.
type skillFileRequest struct {
	File string `json:"file"`
}

func NewCmdSkills() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "Manage Glean skills",
		Long: `Manage Glean skills.

Skills are reusable instructions and files that Glean Assistant and agents can
load. These commands use the platform Skills API (/api/skills/...) and return
its snake_case response shape.

create and validate upload a local SKILL.md, .zip, or .skill bundle named by
the "file" key. import takes GitHub skill URLs resolved by preview.

Example:
  glean skills list
  glean skills get --json '{"skill_id":"<id>"}'
  glean skills validate --json '{"file":"./SKILL.md"}'
  glean skills create --json '{"file":"./my-skill.zip"}'
  glean skills preview --json '{"source_url":"https://github.com/<owner>/<repo>"}'
  glean skills import --json '{"source_urls":["https://github.com/<owner>/<repo>/tree/main/skills/<name>"]}'
  glean skills sync --json '{"skill_id":"<id>"}'
  glean skills versions --json '{"skill_id":"<id>"}'`,
	}
	cmd.AddCommand(
		newSkillsListCmd(),
		newSkillsGetCmd(),
		newSkillsVersionsCmd(),
		newSkillsValidateCmd(),
		newSkillsCreateCmd(),
		newSkillsPreviewCmd(),
		newSkillsImportCmd(),
		newSkillsSyncCmd(),
	)
	return cmd
}

func requireSkillID(id string) error {
	if id == "" {
		return fmt.Errorf("skill_id is required in the --json payload")
	}
	return nil
}

// readSkillFile loads the bundle at path for a multipart upload.
func readSkillFile(path string) (string, []byte, error) {
	if path == "" {
		return "", nil, fmt.Errorf("file is required in the --json payload")
	}
	clean := filepath.Clean(path)
	content, err := os.ReadFile(clean) // #nosec G304 -- the user names the file to upload.
	if err != nil {
		return "", nil, fmt.Errorf("reading skill file: %w", err)
	}
	return filepath.Base(clean), content, nil
}

func newSkillsListCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[skillsPageRequest]{
		Use:   "list",
		Short: "List custom skills you can access",
		Run: func(ctx context.Context, sdk *glean.Glean, req skillsPageRequest) (any, error) {
			resp, err := sdk.Skills.List(ctx, req.PageSize, req.Cursor)
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillsListResponse, nil
		},
	})
}

func newSkillsGetCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[skillIDRequest]{
		Use:          "get",
		Short:        "Get a skill by ID",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req skillIDRequest) (any, error) {
			if err := requireSkillID(req.SkillID); err != nil {
				return nil, err
			}
			resp, err := sdk.Skills.Retrieve(ctx, req.SkillID)
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillGetResponse, nil
		},
	})
}

func newSkillsVersionsCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[skillVersionsRequest]{
		Use:          "versions",
		Short:        "List the versions of a skill",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req skillVersionsRequest) (any, error) {
			if err := requireSkillID(req.SkillID); err != nil {
				return nil, err
			}
			resp, err := sdk.Skills.ListVersions(ctx, req.SkillID, req.PageSize, req.Cursor)
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillVersionsListResponse, nil
		},
	})
}

func newSkillsValidateCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[skillFileRequest]{
		Use:          "validate",
		Short:        "Validate a skill bundle without saving it",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req skillFileRequest) (any, error) {
			name, content, err := readSkillFile(req.File)
			if err != nil {
				return nil, err
			}
			resp, err := sdk.Skills.Validate(ctx, components.PlatformSkillValidationRequest{
				File: components.PlatformSkillValidationRequestFile{FileName: name, Content: content},
			})
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillValidationResponse, nil
		},
	})
}

func newSkillsCreateCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[skillFileRequest]{
		Use:          "create",
		Short:        "Create a skill, or add a version to your skill with the same name",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req skillFileRequest) (any, error) {
			name, content, err := readSkillFile(req.File)
			if err != nil {
				return nil, err
			}
			resp, err := sdk.Skills.Create(ctx, components.PlatformSkillCreateRequest{
				File: components.PlatformSkillCreateRequestFile{FileName: name, Content: content},
			})
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillCreateResponse, nil
		},
	})
}

func newSkillsPreviewCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[operations.PlatformSkillsPreviewSourceRequest]{
		Use:          "preview",
		Short:        "List the skills found at a GitHub source URL",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req operations.PlatformSkillsPreviewSourceRequest) (any, error) {
			if req.SourceURL == "" {
				return nil, fmt.Errorf("source_url is required in the --json payload")
			}
			resp, err := sdk.Skills.PreviewSource(ctx, req)
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillSourcePreviewResponse, nil
		},
	})
}

func newSkillsImportCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[components.PlatformSkillImportRequest]{
		Use:          "import",
		Short:        "Import skills from GitHub URLs returned by preview",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req components.PlatformSkillImportRequest) (any, error) {
			if len(req.SourceUrls) == 0 {
				return nil, fmt.Errorf("source_urls is required in the --json payload")
			}
			resp, err := sdk.Skills.Import(ctx, req)
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillImportResponse, nil
		},
	})
}

func newSkillsSyncCmd() *cobra.Command {
	return cmdutil.Build(cmdutil.Spec[skillIDRequest]{
		Use:          "sync",
		Short:        "Sync an imported skill with its GitHub source",
		JSONRequired: true,
		Run: func(ctx context.Context, sdk *glean.Glean, req skillIDRequest) (any, error) {
			if err := requireSkillID(req.SkillID); err != nil {
				return nil, err
			}
			resp, err := sdk.Skills.Sync(ctx, req.SkillID)
			if err != nil {
				return nil, err
			}
			return resp.PlatformSkillSyncResponse, nil
		},
	})
}
