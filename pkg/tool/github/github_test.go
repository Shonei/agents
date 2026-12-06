package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/tool"
)

func TestGitHubPRTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/pulls/42":
			if r.Header.Get("Accept") == "application/vnd.github.v3.diff" {
				_, _ = w.Write([]byte("diff --git a/a.go b/a.go\n+hello\n"))

				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"number":42,"title":"Add v2","state":"open","user":{"login":"alice"},"base":{"ref":"main"},"head":{"ref":"v2"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/demo/pulls/42/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"filename":"a.go","status":"modified","additions":3,"deletions":1}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/demo/pulls/42/reviews":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":99,"state":"APPROVED","html_url":"https://github.com/acme/demo/pull/42#pullrequestreview-99"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reg := tool.NewRegistry()
	Register(reg, Config{
		BaseURL:             srv.URL,
		RequireConfirmation: true,
	})

	details, ok := reg.Get("github_pr_details")
	require.True(t, ok)
	res, err := details.Execute(context.Background(), tool.Env{}, json.RawMessage(`{"owner":"acme","repo":"demo","pr_number":42}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "Add v2")
	require.Contains(t, res.Content, "a.go")

	diff, ok := reg.Get("github_pr_diff")
	require.True(t, ok)
	res, err = diff.Execute(context.Background(), tool.Env{}, json.RawMessage(`{"owner":"acme","repo":"demo","pr_number":42}`))
	require.NoError(t, err)
	require.Contains(t, res.Content, "+hello")

	// Review denied by ApprovalGate.
	review, ok := reg.Get("github_pr_review")
	require.True(t, ok)
	res, err = review.Execute(
		context.Background(),
		tool.Env{Approval: tool.DenyAllGate{}},
		json.RawMessage(`{"owner":"acme","repo":"demo","pr_number":42,"event":"APPROVE","body":"LGTM"}`),
	)
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Review approved by ApprovalGate.
	res, err = review.Execute(
		context.Background(),
		tool.Env{Approval: tool.AutoApproveGate{}},
		json.RawMessage(`{"owner":"acme","repo":"demo","pr_number":42,"event":"APPROVE","body":"LGTM"}`),
	)
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "APPROVED")
}
