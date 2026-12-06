package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"

	gh "github.com/google/go-github/v62/github"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// EnvToken is the environment variable read when Config.Token is empty.
const EnvToken = "GITHUB_TOKEN" //nolint:gosec

// Config configures the optional GitHub PR toolset.
type Config struct {
	Token               string
	BaseURL             string
	HTTPClient          *http.Client
	RequireConfirmation bool
}

// DefaultConfig reads GITHUB_TOKEN from the environment and enables confirmation
// for side-effecting operations (submitting reviews, checking out branches).
func DefaultConfig() Config {
	return Config{
		Token:               os.Getenv(EnvToken),
		RequireConfirmation: true,
	}
}

// Register adds all GitHub PR tools to reg.
func Register(reg *tool.Registry, cfg Config) {
	if reg == nil {
		return
	}

	client := buildClient(cfg)

	reg.Register(newPRDetailsTool(client))
	reg.Register(newPRDiffTool(client))
	reg.Register(newPRCommentsTool(client))
	reg.Register(newPRReviewTool(client, cfg.RequireConfirmation))
	reg.Register(newCheckoutPRTool(cfg.RequireConfirmation))
}

func buildClient(cfg Config) *gh.Client {
	client := gh.NewClient(cfg.HTTPClient)
	if cfg.Token != "" {
		client = client.WithAuthToken(cfg.Token)
	}
	if cfg.BaseURL != "" {
		base := strings.TrimRight(cfg.BaseURL, "/") + "/"
		if parsed, err := url.Parse(base); err == nil {
			client.BaseURL = parsed
		}
	}

	return client
}

func newPRDetailsTool(client *gh.Client) tool.Tool {
	type args struct {
		Owner    string `json:"owner"`
		Repo     string `json:"repo"`
		PRNumber int    `json:"pr_number"`
	}

	schema := prNumberSchema()

	return tool.NewTypedTool[args](
		"github_pr_details",
		"Fetch metadata, description, branch info, and changed file list for a GitHub pull request.",
		schema,
		func(ctx context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			pr, _, err := client.PullRequests.Get(ctx, in.Owner, in.Repo, in.PRNumber)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to get PR: %v", err), IsError: true}, nil
			}

			files, _, _ := client.PullRequests.ListFiles(ctx, in.Owner, in.Repo, in.PRNumber, &gh.ListOptions{PerPage: 100})
			changed := make([]map[string]any, 0, len(files))
			for _, f := range files {
				changed = append(changed, map[string]any{
					"filename":  f.GetFilename(),
					"status":    f.GetStatus(),
					"additions": f.GetAdditions(),
					"deletions": f.GetDeletions(),
				})
			}

			payload := map[string]any{
				"number":    pr.GetNumber(),
				"title":     pr.GetTitle(),
				"state":     pr.GetState(),
				"author":    pr.GetUser().GetLogin(),
				"base":      pr.GetBase().GetRef(),
				"head":      pr.GetHead().GetRef(),
				"body":      pr.GetBody(),
				"html_url":  pr.GetHTMLURL(),
				"additions": pr.GetAdditions(),
				"deletions": pr.GetDeletions(),
				"files":     changed,
			}

			return jsonResult(payload), nil
		},
	)
}

func newPRDiffTool(client *gh.Client) tool.Tool {
	type args struct {
		Owner    string `json:"owner"`
		Repo     string `json:"repo"`
		PRNumber int    `json:"pr_number"`
	}

	return tool.NewTypedTool[args](
		"github_pr_diff",
		"Fetch the unified git diff for a GitHub pull request.",
		prNumberSchema(),
		func(ctx context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			diff, _, err := client.PullRequests.GetRaw(
				ctx,
				in.Owner,
				in.Repo,
				in.PRNumber,
				gh.RawOptions{Type: gh.Diff},
			)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to get PR diff: %v", err), IsError: true}, nil
			}

			return core.ToolResult{Content: diff}, nil
		},
	)
}

func newPRCommentsTool(client *gh.Client) tool.Tool {
	type args struct {
		Owner    string `json:"owner"`
		Repo     string `json:"repo"`
		PRNumber int    `json:"pr_number"`
	}

	return tool.NewTypedTool[args](
		"github_pr_comments",
		"Fetch issue comments and inline review comments on a GitHub pull request.",
		prNumberSchema(),
		func(ctx context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			issueComments, _, err := client.Issues.ListComments(ctx, in.Owner, in.Repo, in.PRNumber, &gh.IssueListCommentsOptions{
				ListOptions: gh.ListOptions{PerPage: 100},
			})
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to list PR issue comments: %v", err), IsError: true}, nil
			}

			reviewComments, _, err := client.PullRequests.ListComments(ctx, in.Owner, in.Repo, in.PRNumber, &gh.PullRequestListCommentsOptions{
				ListOptions: gh.ListOptions{PerPage: 100},
			})
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to list PR review comments: %v", err), IsError: true}, nil
			}

			general := make([]map[string]any, 0, len(issueComments))
			for _, c := range issueComments {
				general = append(general, map[string]any{
					"author": c.GetUser().GetLogin(),
					"body":   c.GetBody(),
				})
			}

			inline := make([]map[string]any, 0, len(reviewComments))
			for _, c := range reviewComments {
				inline = append(inline, map[string]any{
					"author": c.GetUser().GetLogin(),
					"path":   c.GetPath(),
					"line":   c.GetLine(),
					"body":   c.GetBody(),
				})
			}

			return jsonResult(map[string]any{
				"issue_comments":  general,
				"review_comments": inline,
			}), nil
		},
	)
}

func newPRReviewTool(client *gh.Client, requireConfirmation bool) tool.Tool {
	type inlineComment struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Body string `json:"body"`
	}

	type args struct {
		Owner    string          `json:"owner"`
		Repo     string          `json:"repo"`
		PRNumber int             `json:"pr_number"`
		Event    string          `json:"event"`
		Body     string          `json:"body"`
		Comments []inlineComment `json:"comments,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner":     map[string]any{"type": "string", "description": "Repository owner."},
			"repo":      map[string]any{"type": "string", "description": "Repository name."},
			"pr_number": map[string]any{"type": "integer", "description": "Pull request number."},
			"event":     map[string]any{"type": "string", "enum": []string{"APPROVE", "REQUEST_CHANGES", "COMMENT"}},
			"body":      map[string]any{"type": "string", "description": "Summary review body."},
			"comments": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
						"line": map[string]any{"type": "integer"},
						"body": map[string]any{"type": "string"},
					},
					"required": []string{"path", "line", "body"},
				},
			},
		},
		"required": []string{"owner", "repo", "pr_number", "event", "body"},
	}

	return tool.NewTypedTool[args](
		"github_pr_review",
		"Submit a formal pull request review (APPROVE, REQUEST_CHANGES, or COMMENT) with optional inline comments.",
		schema,
		func(ctx context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if requireConfirmation {
				decision, err := env.RequestApproval(ctx, tool.ApprovalRequest{
					ToolName: "github_pr_review",
					Summary:  fmt.Sprintf("Submit %s review on %s/%s#%d (%d inline comments)", in.Event, in.Owner, in.Repo, in.PRNumber, len(in.Comments)),
					Details: map[string]any{
						"owner":     in.Owner,
						"repo":      in.Repo,
						"pr_number": in.PRNumber,
						"event":     in.Event,
					},
				})
				if err != nil {
					return core.ToolResult{}, err
				}
				switch decision {
				case tool.ApprovalDeny:
					return core.ToolResult{Content: "user denied PR review submission", IsError: true}, nil
				case tool.ApprovalAbort:
					return core.ToolResult{}, tool.ErrAborted
				}
			}

			draftComments := make([]*gh.DraftReviewComment, 0, len(in.Comments))
			for _, c := range in.Comments {
				path := c.Path
				line := c.Line
				body := c.Body
				side := "RIGHT"
				draftComments = append(draftComments, &gh.DraftReviewComment{
					Path: &path,
					Line: &line,
					Side: &side,
					Body: &body,
				})
			}

			event := in.Event
			body := in.Body
			req := &gh.PullRequestReviewRequest{
				Body:     &body,
				Event:    &event,
				Comments: draftComments,
			}

			review, _, err := client.PullRequests.CreateReview(ctx, in.Owner, in.Repo, in.PRNumber, req)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to submit PR review: %v", err), IsError: true}, nil
			}

			return jsonResult(map[string]any{
				"id":       review.GetID(),
				"state":    review.GetState(),
				"html_url": review.GetHTMLURL(),
			}), nil
		},
	)
}

func newCheckoutPRTool(requireConfirmation bool) tool.Tool {
	type args struct {
		PRNumber int    `json:"pr_number"`
		Remote   string `json:"remote,omitempty"`
		Branch   string `json:"branch,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pr_number": map[string]any{"type": "integer", "description": "Pull request number to check out."},
			"remote":    map[string]any{"type": "string", "description": "Git remote name (default 'origin')."},
			"branch":    map[string]any{"type": "string", "description": "Local branch name (default 'pr-<number>')."},
		},
		"required": []string{"pr_number"},
	}

	return tool.NewTypedTool[args](
		"git_checkout_pr",
		"Fetch and check out a GitHub pull request locally.",
		schema,
		func(ctx context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if in.PRNumber <= 0 {
				return core.ToolResult{Content: "pr_number must be > 0", IsError: true}, nil
			}

			remote := strings.TrimSpace(in.Remote)
			if remote == "" {
				remote = "origin"
			}
			branch := strings.TrimSpace(in.Branch)
			if branch == "" {
				branch = fmt.Sprintf("pr-%d", in.PRNumber)
			}

			if requireConfirmation {
				decision, err := env.RequestApproval(ctx, tool.ApprovalRequest{
					ToolName: "git_checkout_pr",
					Summary:  fmt.Sprintf("Fetch and checkout PR #%d into branch %s", in.PRNumber, branch),
					Details:  map[string]any{"remote": remote, "pr_number": in.PRNumber, "branch": branch},
				})
				if err != nil {
					return core.ToolResult{}, err
				}
				switch decision {
				case tool.ApprovalDeny:
					return core.ToolResult{Content: "user denied git_checkout_pr", IsError: true}, nil
				case tool.ApprovalAbort:
					return core.ToolResult{}, tool.ErrAborted
				}
			}

			refspec := fmt.Sprintf("pull/%d/head:%s", in.PRNumber, branch)
			fetchCmd := exec.CommandContext(ctx, "git", "fetch", remote, refspec) // #nosec G204 - args are passed directly without shell interpolation
			fetchCmd.Dir = env.WorkDir
			if out, err := fetchCmd.CombinedOutput(); err != nil {
				return core.ToolResult{Content: fmt.Sprintf("git fetch failed: %v\n%s", err, string(out)), IsError: true}, nil
			}

			coCmd := exec.CommandContext(ctx, "git", "checkout", branch) // #nosec G204 - args are passed directly without shell interpolation
			coCmd.Dir = env.WorkDir
			if out, err := coCmd.CombinedOutput(); err != nil {
				return core.ToolResult{Content: fmt.Sprintf("git checkout failed: %v\n%s", err, string(out)), IsError: true}, nil
			}

			return core.ToolResult{Content: fmt.Sprintf("checked out PR #%d on branch %s", in.PRNumber, branch)}, nil
		},
	)
}

func prNumberSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner":     map[string]any{"type": "string", "description": "Repository owner."},
			"repo":      map[string]any{"type": "string", "description": "Repository name."},
			"pr_number": map[string]any{"type": "integer", "description": "Pull request number."},
		},
		"required": []string{"owner", "repo", "pr_number"},
	}
}

func jsonResult(v any) core.ToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return core.ToolResult{Content: fmt.Sprintf("marshal error: %v", err), IsError: true}
	}

	return core.ToolResult{Content: string(b)}
}
