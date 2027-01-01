// Package apitest checks answers against api/openapi.yaml.
package apitest

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

// Where the description keeps the forms of the answers.
const (
	Person     = "/components/schemas/Person"
	Repository = "/components/schemas/Repository"
	Following  = "/components/schemas/Following"
	Changes    = "/paths/~1api~1v1~1repos~1{id}~1changes/get/responses/200/content/application~1json/schema"
	Error      = "/components/schemas/Error"
	Agent      = "/components/schemas/Agent"
	Agents     = "/paths/~1api~1v1~1agents/get/responses/200/content/application~1json/schema"
	AgentsIn   = "/paths/~1api~1v1~1repos~1{id}~1agents/get/responses/200/content/application~1json/schema"
	Access     = "/components/schemas/AgentAccess"
	Key        = "/components/schemas/Key"
	Lease      = "/components/schemas/Lease"
	Task       = "/components/schemas/Task"
	Tasks      = "/paths/~1api~1v1~1tasks/get/responses/200/content/application~1json/schema"
	Proposal   = "/components/schemas/Proposal"
	List       = "/paths/~1api~1v1~1repos/get/responses/200/content/application~1json/schema"
)

// Spec is the API's description.
type Spec struct {
	Paths    []string
	compiler *jsonschema.Compiler
}

// Load reads the description.
func Load(t *testing.T) *Spec {
	t.Helper()
	_, self, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(self), "../../api/openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]any `yaml:"paths" json:"paths"`
		Components map[string]any `yaml:"components" json:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	asJSON, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	resource, err := jsonschema.UnmarshalJSON(bytes.NewReader(asJSON))
	if err != nil {
		t.Fatal(err)
	}
	s := &Spec{Paths: slices.Sorted(maps.Keys(doc.Paths)), compiler: jsonschema.NewCompiler()}
	s.compiler.AssertFormat()
	if err := s.compiler.AddResource("openapi.json", resource); err != nil {
		t.Fatal(err)
	}
	return s
}

// Check reports an answer that doesn't have the given form.
func (s *Spec) Check(t *testing.T, form, body string) {
	t.Helper()
	schema, err := s.compiler.Compile("openapi.json#" + form)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(body))
	if err == nil {
		err = schema.Validate(value)
	}
	if err != nil {
		t.Errorf("%v: %s", err, body)
	}
}
