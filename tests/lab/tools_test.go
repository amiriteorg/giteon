//go:build lab

package lab

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/amiriteorg/giteon/internal/apitest"
)

// uses has the agent's program call a tool, and returns what the model gets to read.
func (r *trial) uses(path, name string, arguments any) string {
	r.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": arguments,
		"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": struct{}{}}}})
	if err != nil {
		r.Fatal(err)
	}
	req, err := http.NewRequestWithContext(r.Context(), "POST", env.url(env.giteonHost)+path, bytes.NewReader(body))
	if err != nil {
		r.Fatal(err)
	}
	for name, value := range map[string]string{"Authorization": "Bearer " + r.agent.key, "Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": name} {
		req.Header.Set(name, value)
	}
	res, err := env.client().Do(req)
	if err != nil {
		r.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		r.Fatal(err)
	}
	var got struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err := json.Unmarshal(raw, &got); err != nil || res.StatusCode != http.StatusOK || len(got.Result.Content) != 1 || got.Result.IsError {
		r.Fatalf("%s %v = %d %s", name, arguments, res.StatusCode, raw)
	}
	return got.Result.Content[0].Text
}

// GIT-042: an agent does a whole task with nothing but its key, the tools, and Git as the guide sets it up. A person merges.
func TestToolsFromIssueToMerge(t *testing.T) {
	r := newTrial(t, nil)
	spec := apitest.Load(t)
	var list struct{ Tasks []struct{ ID string } }
	var task struct {
		ID, Base, Branches, Title string
		Address                   string `json:"clone_url"`
	}
	for what, one := range map[string]struct {
		text, form string
		into       any
	}{
		"list": {r.uses("/mcp", "list_tasks", struct{}{}), apitest.Tasks, &list},
		"task": {r.uses("/mcp", "read_task", map[string]string{"task": r.task}), apitest.Task, &task},
	} {
		if spec.Check(t, one.form, one.text); json.Unmarshal([]byte(one.text), one.into) != nil {
			t.Fatalf("%s: %s", what, one.text)
		}
	}
	if len(list.Tasks) != 1 || list.Tasks[0].ID != task.ID || task.Title != "Count the waves" {
		t.Errorf("the list: %v, the task: %+v", list, task)
	}

	guide, err := os.ReadFile("../../docs/agents.md")
	if err != nil {
		t.Fatal(err)
	}
	setup := regexp.MustCompile("(?s)```sh\n(.*?)```").FindSubmatch(guide)[1]
	home := t.TempDir()
	vars := append(env.gitEnv(t, nil), "GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"), "CURL_CA_BUNDLE="+env.caFile, "GITEON_URL="+env.url(env.giteonHost), "GITEON_KEY="+r.agent.key,
		"ADDRESS="+task.Address, "BASE="+task.Base, "BRANCH="+task.Branches+"by-tool")
	commit := r.shell(home, vars, string(setup)+`
		git clone -q "$ADDRESS" work; cd work
		git switch -q -c "$BRANCH" "$BASE"
		`+counts+`
		git push -q origin HEAD
		git rev-parse HEAD`)
	if at := strings.LastIndex(commit, "\n"); at >= 0 {
		commit = commit[at+1:]
	}
	// Neither Git's settings nor the repository's have the key or a lease.
	if found := r.shell(home, vars, `grep -rlE 'giteon_(agent|lease)_[a-z2-7]' . || true`); found != "" {
		t.Errorf("there is a secret in %s", found)
	}
	proposed := r.uses("/mcp/write", "propose", map[string]string{"task": task.ID, "branch": task.Branches + "by-tool", "commit": commit, "title": "Count them", "summary": "With tools."})
	spec.Check(t, apitest.Proposal, proposed)

	var seen, text string
	waitFor(t, "a form", func() bool { seen, text = r.form("merge"); return seen != "" })
	if !strings.Contains(text, "A Count them by the agent "+r.agent.name+", at "+commit[:10]) {
		t.Errorf("the page: %s", text)
	}
	waitFor(t, "the merge", func() bool { status, _ := r.merges(seen); return status == http.StatusSeeOther })
	env.mustGit(t, r.alice, r.dir, "fetch", "-q", "origin", "main")
	env.mustGit(t, r.alice, r.dir, "merge-base", "--is-ancestor", commit, "FETCH_HEAD")
	waitFor(t, "the end of the issue", func() bool {
		var issue struct{ State string }
		env.api(t, r.alice, "GET", "/repos/"+r.repo+"/issues/1", nil, http.StatusOK, &issue)
		return issue.State == "closed"
	})
}
