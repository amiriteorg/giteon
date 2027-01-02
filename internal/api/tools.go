package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/tasks"
)

// Programs that speak the Model Context Protocol offer a model tools. Giteon has some for agents. Each does the same as a
// request to the API, with the same checks, and the agent's key opens both. There are no sessions: every request stands by itself.

const protocol = "2026-07-28"

// Programs of these versions begin with a handshake. Nothing depends on it.
var older = []string{"2025-11-25", "2025-06-18"}

// tool is one that a model can use.
type tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Input       json.RawMessage `json:"inputSchema"`
	Annotations struct {
		ReadOnly    bool `json:"readOnlyHint"`
		Destructive bool `json:"destructiveHint"`
		Idempotent  bool `json:"idempotentHint"`
		OpenWorld   bool `json:"openWorldHint"`
	} `json:"annotations"`
	do func(a *api, r *http.Request, arguments json.RawMessage) (any, error)
}

func makeTool(name, title, description, input string, reads bool, do func(a *api, r *http.Request, arguments json.RawMessage) (any, error)) tool {
	t := tool{Name: name, Title: title, Description: description, Input: json.RawMessage(input), do: do}
	t.Annotations.ReadOnly, t.Annotations.Idempotent = reads, true
	return t
}

var reading = []tool{
	makeTool("list_tasks", "List tasks",
		"The tasks that people have given to you, the last first and 100 at most. Each is an issue. read_task has the text of one, and says if it has ended or is gone. "+
			"If it says skipped, you may have tasks in that many other repositories, which are not in the list.",
		`{"type":"object","additionalProperties":false}`, true,
		func(a *api, r *http.Request, arguments json.RawMessage) (any, error) {
			if err := strict(arguments, &struct{}{}); err != nil {
				return nil, err
			}
			return a.tasksOf(r)
		}),
	makeTool("read_task", "Read a task",
		"One task: what the issue says, the address to clone, the commit at which your work has to begin, and what the names of your branches have to begin with.",
		`{"type":"object","properties":{"task":{"type":"string","pattern":"^[1-9][0-9]{0,18}$","description":"Its id, from list_tasks"}},"required":["task"],"additionalProperties":false}`, true,
		func(a *api, r *http.Request, arguments json.RawMessage) (any, error) {
			var of struct{ Task string }
			if err := strict(arguments, &of); err != nil {
				return nil, err
			}
			return a.task(r, of.Task)
		}),
}

var writing = append(slices.Clone(reading), makeTool("propose", "Propose a commit",
	"Propose the last commit of a branch that you have pushed. It opens a pull request. A person compares what the agents propose and merges one; you can't. "+
		"For a better version, push to the same branch and propose the new commit.",
	`{"type":"object","properties":{
		"task":{"type":"string","pattern":"^[1-9][0-9]{0,18}$","description":"Its id, from list_tasks"},
		"branch":{"type":"string","pattern":"^agents/[0-9A-Za-z._/-]+$","maxLength":250,"description":"Without refs/heads/"},
		"commit":{"type":"string","pattern":"^([0-9a-f]{40}|[0-9a-f]{64})$"},
		"title":{"type":"string","minLength":1,"maxLength":120,"description":"One line of printable characters, without spaces around it, and without numbers of issues, names of people or addresses, such as #1, @name or https://"},
		"summary":{"type":"string","maxLength":8000,"description":"What the agent did and how it checked that. People see it as plain text. It has to be shorter if many characters are long in JSON, as < and emoji are."}
	},"required":["task","branch","commit","title"],"additionalProperties":false}`, false,
	func(a *api, r *http.Request, arguments json.RawMessage) (any, error) {
		var of struct{ Task, Branch, Commit, Title, Summary string }
		if err := strict(arguments, &of); err != nil {
			return nil, err
		}
		n, _ := id(of.Task)
		made, _, err := a.tasks.Propose(r.Context(), bearer(r), n, tasks.Offer{Branch: of.Branch, Commit: of.Commit, Title: of.Title, Summary: of.Summary})
		return describeProposal(made), err
	}))

const (
	howTo = "Giteon hosts Git repositories, and people give you issues from there as tasks. list_tasks has them, and read_task says what to do. " +
		"Clone the address with Git, make a branch at the task's base, commit what you change, and push. "
	toPropose = "Then propose the branch's last commit."
	toRead    = "This address only reads. To propose what you have pushed, your owner has to give you the address that ends in /mcp/write."
)

func (a *api) registerTools(mux *http.ServeMux) {
	mux.HandleFunc("/mcp", a.serveTools(reading, howTo+toRead))
	mux.HandleFunc("/mcp/write", a.serveTools(writing, howTo+toPropose))
}

// message is a request in JSON-RPC.
type message struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Meta struct {
			Version      string          `json:"io.modelcontextprotocol/protocolVersion"`
			Capabilities json.RawMessage `json:"io.modelcontextprotocol/clientCapabilities"`
		} `json:"_meta"`
		Version   string          `json:"protocolVersion"` // only in the handshake
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"params"`
}

// mistake is an answer that the protocol has for a request that isn't right.
type mistake struct {
	status  int
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (a *api) serveTools(tools []tool, instructions string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost { // older programs ask for a stream or end a session like this
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "This address only takes POST.", http.StatusMethodNotAllowed)
			return
		}
		if _, _, err := a.agents.Who(r.Context(), bearer(r)); err != nil {
			if errors.Is(err, agents.ErrToken) {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			a.fail(w, r, err)
			return
		}
		var m message
		answer := func(result map[string]any, wrong *mistake) {
			body := map[string]any{"jsonrpc": "2.0"}
			if len(m.ID) > 0 {
				body["id"] = m.ID
			}
			if wrong != nil {
				body["error"] = wrong
				write(w, wrong.status, body)
				return
			}
			body["result"] = result
			write(w, http.StatusOK, body)
		}
		if d := json.NewDecoder(r.Body); d.Decode(&m) != nil || !ended(d) {
			m.ID = nil
			answer(nil, &mistake{http.StatusBadRequest, -32700, "This is not one message in JSON.", nil})
			return
		} else if m.Version != "2.0" || m.Method == "" || len(m.ID) > 0 && !bytes.ContainsAny(m.ID[:1], `"-0123456789`) {
			m.ID = nil
			answer(nil, &mistake{http.StatusBadRequest, -32600, "This is not a request in JSON-RPC 2.0.", nil})
			return
		} else if len(m.ID) == 0 { // a notification. There is none that changes anything here
			w.WriteHeader(http.StatusAccepted)
			return
		}
		before := m.Params.Meta.Version == "" && (m.Method == "initialize" || slices.Contains(older, r.Header.Get("MCP-Protocol-Version")))
		if !before {
			if wrong := m.check(r.Header); wrong != nil {
				answer(nil, wrong)
				return
			}
		}
		result, wrong := a.use(w, r, m, before, tools, instructions)
		if wrong == nil && !before {
			result["resultType"] = "complete"
			result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": server}
		}
		answer(result, wrong)
	}
}

var server = map[string]string{"name": "giteon", "title": "Giteon", "version": "1"}

// check compares the headers with the message. Something between the agent and Giteon may have decided by them.
func (m message) check(h http.Header) *mistake {
	differs := func(name string) *mistake {
		return &mistake{http.StatusBadRequest, -32020, "The header " + name + " is missing, or the message says something else.", nil}
	}
	version, name := h.Get("MCP-Protocol-Version"), h.Get("Mcp-Name")
	if encoded, ok := strings.CutPrefix(name, "=?base64?"); ok {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, "?="))
		if name = string(raw); err != nil || !strings.HasSuffix(encoded, "?=") {
			return differs("Mcp-Name")
		}
	}
	switch {
	case m.Params.Meta.Version == "" || !bytes.HasPrefix(m.Params.Meta.Capabilities, []byte("{")):
		return &mistake{http.StatusBadRequest, -32602, "The message lacks the version of the protocol or the client's capabilities in _meta.", nil}
	case version != m.Params.Meta.Version:
		return differs("MCP-Protocol-Version")
	case version != protocol:
		return &mistake{http.StatusBadRequest, -32022, "Giteon doesn't know this version of the protocol.",
			map[string]any{"supported": append([]string{protocol}, older...), "requested": version}}
	case h.Get("Mcp-Method") != m.Method:
		return differs("Mcp-Method")
	case m.Method == "tools/call" && name != m.Params.Name:
		return differs("Mcp-Name")
	}
	return nil
}

// use does what a message asks for.
func (a *api) use(w http.ResponseWriter, r *http.Request, m message, before bool, tools []tool, instructions string) (map[string]any, *mistake) {
	capabilities := map[string]any{"tools": struct{}{}}
	// What these two answer is the same for every agent, and changes only with Giteon itself.
	lasting := func(result map[string]any) map[string]any {
		if !before {
			result["ttlMs"], result["cacheScope"] = 3_600_000, "public"
		}
		return result
	}
	switch {
	case m.Method == "server/discover" && !before:
		return lasting(map[string]any{"supportedVersions": append([]string{protocol}, older...), "capabilities": capabilities, "instructions": instructions}), nil
	case m.Method == "initialize" && before:
		version := older[0]
		if slices.Contains(older, m.Params.Version) {
			version = m.Params.Version
		}
		return map[string]any{"protocolVersion": version, "capabilities": capabilities, "serverInfo": server, "instructions": instructions}, nil
	case m.Method == "ping" && before:
		return map[string]any{}, nil
	case m.Method == "tools/list":
		return lasting(map[string]any{"tools": tools}), nil
	case m.Method == "tools/call":
		at := slices.IndexFunc(tools, func(t tool) bool { return t.Name == m.Params.Name })
		if at < 0 {
			return nil, &mistake{http.StatusOK, -32602, "There is no such tool at this address.", nil}
		}
		err := a.agents.Pace(r.Context(), bearer(r))
		var made any
		if err == nil {
			made, err = tools[at].do(a, r, m.Params.Arguments)
		}
		if err != nil { // the model can read this, and only the program would see another status
			_, code, text := a.problem(w, r, err)
			return said(code+": "+text, true), nil
		}
		var text strings.Builder
		e := json.NewEncoder(&text)
		e.SetEscapeHTML(false) // a model reads it, and no browser
		if err := e.Encode(made); err != nil {
			return nil, &mistake{http.StatusInternalServerError, -32603, "Something went wrong here. Try again later.", nil}
		}
		return said(strings.TrimSpace(text.String()), false), nil
	}
	status := http.StatusNotFound
	if before {
		status = http.StatusOK // 404 meant that a session was over
	}
	return nil, &mistake{status, -32601, "Giteon doesn't have this method.", nil}
}

// ended says that there is nothing more after a message.
func ended(d *json.Decoder) bool {
	_, err := d.Token()
	return err == io.EOF
}

// said is what a model gets to read.
func said(text string, wrong bool) map[string]any {
	return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": wrong}
}

// strict reads the arguments of a tool. None at all are the same as an empty object.
func strict(arguments json.RawMessage, into any) error {
	if len(arguments) == 0 {
		arguments = json.RawMessage("{}")
	}
	d := json.NewDecoder(bytes.NewReader(arguments))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return errArguments
	}
	return nil
}

var errArguments = errors.New("wrong arguments")
