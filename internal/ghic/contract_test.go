package ghic

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

const contract = "../../protocol/ghic/v1alpha1"

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(contract, path))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func compile(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	s, err := jsonschema.NewCompiler().Compile(filepath.Join(contract, "schemas", name+".schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The lock lists every file of the contract, so that both repositories can show they hold the same one.
func TestLock(t *testing.T) {
	want := map[string]string{}
	b, err := os.ReadFile(filepath.Join(contract, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		sum, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok {
			t.Fatalf("bad line %q", line)
		}
		want[name] = sum
	}
	err = fs.WalkDir(os.DirFS(contract), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == "SHA256SUMS" {
			return err
		}
		b, err := os.ReadFile(filepath.Join(contract, p))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		if want[p] != hex.EncodeToString(sum[:]) {
			t.Errorf("%s does not match the lock; run `make ghic-lock` if the change is intended", p)
		}
		delete(want, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for p := range want {
		t.Errorf("%s is in the lock but not in the folder", p)
	}
}

// The owner approved exactly one version. `make ghic-lock` alone must not be enough to change it.
func TestApproved(t *testing.T) {
	lock, err := os.ReadFile(filepath.Join(contract, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	approved, err := os.ReadFile(filepath.Join(contract, "..", "APPROVED"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(lock)
	if want := hex.EncodeToString(sum[:]) + "  v1alpha1/SHA256SUMS\n"; string(approved) != want {
		t.Errorf("this contract is not the approved one.\nhere:     %sapproved: %s", want, approved)
	}
}

func TestSchemaVectors(t *testing.T) {
	schemas, err := filepath.Glob(filepath.Join(contract, "schemas", "*.schema.json"))
	if err != nil || len(schemas) == 0 {
		t.Fatal("no schemas", err)
	}
	for _, path := range schemas {
		name := strings.TrimSuffix(filepath.Base(path), ".schema.json")
		if name == "common" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			var v struct {
				Valid, Invalid []struct {
					Name  string
					Value any
				}
			}
			readJSON(t, "vectors/"+name+".json", &v)
			if len(v.Valid) == 0 || len(v.Invalid) == 0 {
				t.Fatal("a schema needs messages it accepts and messages it refuses")
			}
			s := compile(t, name)
			for _, c := range v.Valid {
				if err := s.Validate(c.Value); err != nil {
					t.Errorf("refused %q: %v", c.Name, err)
				}
			}
			for _, c := range v.Invalid {
				if err := s.Validate(c.Value); err == nil {
					t.Errorf("accepted %q", c.Name)
				}
			}
		})
	}
}

// Only one message may carry a credential.
func TestNoCredentialFields(t *testing.T) {
	var walk func(file string, v any)
	walk = func(file string, v any) {
		switch v := v.(type) {
		case map[string]any:
			if props, ok := v["properties"].(map[string]any); ok {
				for name := range props {
					for _, bad := range []string{"password", "token", "secret", "credential", "authorization", "private_key", "api_key"} {
						if strings.Contains(strings.ToLower(name), bad) && name != "secret_refs" && file != "source-git-credential.schema.json" {
							t.Errorf("%s has a field %q", file, name)
						}
					}
				}
			}
			for _, child := range v {
				walk(file, child)
			}
		case []any:
			for _, child := range v {
				walk(file, child)
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(contract, "schemas", "*.json"))
	for _, f := range files {
		var doc any
		readJSON(t, "schemas/"+filepath.Base(f), &doc)
		walk(filepath.Base(f), doc)
	}
}

// states.json and the schemas must name the same states, and every state must lead to an end.
func TestStates(t *testing.T) {
	var states map[string]json.RawMessage
	readJSON(t, "states.json", &states)
	var common struct {
		Defs map[string]struct{ Enum []string } `json:"$defs"`
	}
	b, _ := os.ReadFile(filepath.Join(contract, "schemas/common.schema.json"))
	// Other definitions have enums of the same type, or none.
	if err := json.Unmarshal(b, &common); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"build", "preview", "deployment"} {
		var moves map[string][]string
		if err := json.Unmarshal(states[kind], &moves); err != nil {
			t.Fatal(err)
		}
		enum := common.Defs[kind+"_state"].Enum
		if len(enum) == 0 || len(enum) != len(moves) {
			t.Errorf("%s: the schema has %d states, states.json %d", kind, len(enum), len(moves))
		}
		for _, s := range enum {
			if _, ok := moves[s]; !ok {
				t.Errorf("%s: %q is missing in states.json", kind, s)
			}
		}
		var ends func(s string, seen []string) bool
		ends = func(s string, seen []string) bool {
			if len(moves[s]) == 0 {
				return true
			}
			return slices.ContainsFunc(moves[s], func(n string) bool { return !slices.Contains(seen, n) && ends(n, append(seen, n)) })
		}
		for s, next := range moves {
			if !ends(s, []string{s}) {
				t.Errorf("%s: %q never ends", kind, s)
			}
			for _, n := range next {
				if _, ok := moves[n]; !ok {
					t.Errorf("%s: %q leads to the unknown state %q", kind, s, n)
				}
			}
		}
	}
}

// Every operation is authenticated with a scope that exists, every change is idempotent, and every
// reference resolves.
func TestOpenAPI(t *testing.T) {
	var token struct {
		Properties struct{ Scope struct{ Pattern string } }
	}
	readJSON(t, "schemas/service-token.schema.json", &token)
	for _, file := range []string{"hostile.yaml", "giteon.yaml"} {
		b, err := os.ReadFile(filepath.Join(contract, "openapi", file))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		var refs func(v any)
		refs = func(v any) {
			switch v := v.(type) {
			case map[string]any:
				if r, ok := v["$ref"].(string); ok {
					if err := resolve(doc, r); err != nil {
						t.Errorf("%s: %s: %v", file, r, err)
					}
				}
				for _, c := range v {
					refs(c)
				}
			case []any:
				for _, c := range v {
					refs(c)
				}
			}
		}
		refs(doc)
		ids := map[string]bool{}
		for path, item := range doc["paths"].(map[string]any) {
			for method, op := range item.(map[string]any) {
				op := op.(map[string]any)
				where := file + " " + strings.ToUpper(method) + " " + path
				id, _ := op["operationId"].(string)
				if id == "" || ids[id] {
					t.Errorf("%s: missing or repeated operationId", where)
				}
				ids[id] = true
				if scope, _ := op["x-ghic-scope"].(string); scope == "" || !strings.Contains(token.Properties.Scope.Pattern, scope) {
					t.Errorf("%s: scope %q cannot be granted", where, scope)
				}
				if _, public := op["security"]; public {
					t.Errorf("%s overrides the authentication", where)
				}
				params := fmt.Sprint(op["parameters"])
				if method == "post" && !strings.Contains(params, "IdempotencyKey") && !strings.Contains(params, "webhook-id") {
					t.Errorf("%s is not idempotent", where)
				}
				if _, ok := op["responses"].(map[string]any)["default"]; !ok {
					t.Errorf("%s has no error response", where)
				}
			}
		}
	}
}

func resolve(doc map[string]any, ref string) error {
	file, pointer, _ := strings.Cut(ref, "#")
	var node any = doc
	if file != "" {
		b, err := os.ReadFile(filepath.Join(contract, "openapi", file))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &node); err != nil {
			return err
		}
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(pointer, "/"), "/") {
		if part == "" {
			continue
		}
		m, ok := node.(map[string]any)
		if node, ok = m[part]; !ok {
			return fmt.Errorf("no %q", part)
		}
	}
	return nil
}

func TestEventSignatures(t *testing.T) {
	var v struct {
		Phrase   string
		Previous string `json:"previous_phrase"`
		Cases    []struct {
			Name, ID, Timestamp, Body, Signature string
			Now                                  int64
			Accept                               bool
		}
	}
	readJSON(t, "vectors/checks/event-signature.json", &v)
	for _, c := range v.Cases {
		err := VerifyEvent([][]byte{[]byte(v.Phrase)}, c.ID, c.Timestamp, c.Signature, []byte(c.Body), time.Unix(c.Now, 0))
		if (err == nil) != c.Accept {
			t.Errorf("%s: %v, want accept = %v", c.Name, err, c.Accept)
		}
		if c.Name == "previous key after the change" {
			if err := VerifyEvent([][]byte{[]byte(v.Phrase), []byte(v.Previous)}, c.ID, c.Timestamp, c.Signature, []byte(c.Body), time.Unix(c.Now, 0)); err != nil {
				t.Errorf("the previous key does not work during a change: %v", err)
			}
		}
	}
	if err := VerifyEvent([][]byte{{}}, "x", "1", "v1,AAAA", nil, time.Unix(1, 0)); err == nil {
		t.Error("an empty secret was accepted")
	}
	if err := VerifyEvent(nil, "x", "1", "", nil, time.Unix(1, 0)); err == nil {
		t.Error("a connection without a secret accepted an event")
	}
}

func TestTokenClaims(t *testing.T) {
	var v struct {
		Expect struct {
			Claims
			Now int64
		}
		Cases []struct {
			Name   string
			Claims Claims
			Accept bool
		}
	}
	readJSON(t, "vectors/checks/token.json", &v)
	peer := Peer{v.Expect.Issuer, v.Expect.Subject, v.Expect.Audience, v.Expect.ConnectionID}
	for _, c := range v.Cases {
		if err := c.Claims.Check(peer, v.Expect.Claims.Scope, time.Unix(v.Expect.Now, 0)); (err == nil) != c.Accept {
			t.Errorf("%s: %v, want accept = %v", c.Name, err, c.Accept)
		}
	}
}

func TestReceipts(t *testing.T) {
	var v struct {
		PublicKey []byte `json:"public_key_base64"`
		KeyID     string
		Expect    Expected
		Cases     []struct {
			Name     string
			Envelope Envelope
			Accept   bool
		}
	}
	readJSON(t, "vectors/checks/receipt.json", &v)
	envelope, payload := compile(t, "receipt-envelope"), compile(t, "receipt-statement")
	for _, c := range v.Cases {
		ref, err := VerifyReceipt(c.Envelope, map[string]ed25519.PublicKey{v.KeyID: v.PublicKey}, v.Expect)
		if (err == nil) != c.Accept {
			t.Errorf("%s: %v, want accept = %v", c.Name, err, c.Accept)
		}
		// Every case is well formed, so it is the check that refuses it, not the schema.
		b, _ := json.Marshal(c.Envelope)
		if err := envelope.Validate(decode(t, b)); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
		raw, _ := base64.StdEncoding.DecodeString(c.Envelope.Payload)
		if err := payload.Validate(decode(t, raw)); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
		if c.Accept {
			var events struct {
				Valid []struct {
					Value struct {
						ReceiptRef string `json:"receipt_ref"`
					}
				}
			}
			readJSON(t, "vectors/event.json", &events)
			if ref != events.Valid[0].Value.ReceiptRef {
				t.Errorf("receipt_ref = %s, the event says %s", ref, events.Valid[0].Value.ReceiptRef)
			}
		}
	}
}

func decode(t *testing.T, b []byte) any {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type mapping struct {
	ConnectionID string `json:"connection_id"`
	InstanceID   string `json:"instance_id"`
	RepoID       string `json:"repo_id"`
	ProjectID    string `json:"project_id"`
	Environments []string
	Profiles     []string
}

// fakeHostile answers POST /v1/builds as the contract demands, without Hostile. It is a stand-in for
// tests of Giteon's client.
type fakeHostile struct {
	t       *testing.T
	mapping mapping
	request *jsonschema.Schema
	mu      sync.Mutex
	stored  map[string]struct {
		body  [32]byte
		build json.RawMessage
	}
}

func (f *fakeHostile) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":"refused","correlation_id":"00000012-0000-4000-8000-000000000012"}}`, code)
	}
	body := new(bytes.Buffer)
	if _, err := body.ReadFrom(http.MaxBytesReader(w, r.Body, 64<<10)); err != nil {
		reply(http.StatusRequestEntityTooLarge, "request_too_large")
		return
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(body.Bytes()))
	var req struct {
		ConnectionID string `json:"connection_id"`
		RequestID    string `json:"request_id"`
		Giteon       struct {
			InstanceID string          `json:"instance_id"`
			RepoID     string          `json:"repo_id"`
			Source     json.RawMessage `json:"source"`
		} `json:"giteon"`
		Hostile struct {
			ProjectID   string `json:"project_id"`
			Environment string `json:"environment"`
			Profile     string `json:"profile"`
		} `json:"hostile"`
		Limits json.RawMessage `json:"limits"`
	}
	if err != nil || f.request.Validate(doc) != nil || json.Unmarshal(body.Bytes(), &req) != nil || r.Header.Get("Idempotency-Key") != req.RequestID {
		reply(http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	m := f.mapping
	if req.ConnectionID != m.ConnectionID || req.Giteon.InstanceID != m.InstanceID || req.Giteon.RepoID != m.RepoID || req.Hostile.ProjectID != m.ProjectID ||
		!slices.Contains(m.Environments, req.Hostile.Environment) || !slices.Contains(m.Profiles, req.Hostile.Profile) {
		reply(http.StatusForbidden, "forbidden")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	known, ok := f.stored[req.RequestID]
	if ok && known.body != sha256.Sum256(body.Bytes()) {
		reply(http.StatusConflict, "idempotency_conflict")
		return
	}
	if !ok {
		known.body = sha256.Sum256(body.Bytes())
		id := fmt.Sprintf("%08x-0000-4000-8000-000000000000", 0xb0000+len(f.stored))
		known.build = fmt.Appendf(nil, `{"contract":"ghic/v1alpha1","build_id":%q,"request_id":%q,"connection_id":%q,"state":"admitted","revision":1,"status_path":"/v1/builds/%s","source":%s,"limits":%s,"created_at":"2026-12-30T12:00:00Z","updated_at":"2026-12-30T12:00:00Z"}`,
			id, req.RequestID, req.ConnectionID, id, req.Giteon.Source, req.Limits)
		f.stored[req.RequestID] = known
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(known.build)
}

func TestBuildSequence(t *testing.T) {
	var v struct {
		Mapping mapping
		Steps   []struct {
			Name           string
			Body           json.RawMessage
			Status         int
			Build, Code    string
			IdempotencyKey string `json:"idempotency_key"`
		}
	}
	readJSON(t, "vectors/checks/build-sequence.json", &v)
	fake := &fakeHostile{t: t, mapping: v.Mapping, request: compile(t, "build-request"), stored: map[string]struct {
		body  [32]byte
		build json.RawMessage
	}{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	build, failure := compile(t, "build"), compile(t, "error")
	ids := map[string]string{}
	for _, s := range v.Steps {
		key := s.IdempotencyKey
		if key == "" {
			var b struct {
				RequestID string `json:"request_id"`
			}
			_ = json.Unmarshal(s.Body, &b)
			key = b.RequestID
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/builds", bytes.NewReader(s.Body))
		req.Header.Set("Idempotency-Key", key)
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		out := new(bytes.Buffer)
		_, _ = out.ReadFrom(res.Body)
		res.Body.Close()
		if res.StatusCode != s.Status {
			t.Errorf("%s: status %d, want %d: %s", s.Name, res.StatusCode, s.Status, out)
			continue
		}
		schema := failure
		if s.Status == http.StatusAccepted {
			schema = build
		}
		if err := schema.Validate(decode(t, out.Bytes())); err != nil {
			t.Errorf("%s: the answer breaks the contract: %v", s.Name, err)
		}
		var got struct {
			BuildID string `json:"build_id"`
			Error   struct{ Code string }
		}
		_ = json.Unmarshal(out.Bytes(), &got)
		if got.Error.Code != s.Code {
			t.Errorf("%s: code %q, want %q", s.Name, got.Error.Code, s.Code)
		}
		if s.Build != "" {
			if first, ok := ids[s.Build]; ok && first != got.BuildID {
				t.Errorf("%s: a repeated request started another build", s.Name)
			}
			for label, id := range ids {
				if label != s.Build && id == got.BuildID {
					t.Errorf("%s: two different requests share a build", s.Name)
				}
			}
			ids[s.Build] = got.BuildID
		}
	}
}
