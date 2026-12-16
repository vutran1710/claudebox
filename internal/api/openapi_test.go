package api

// The published document holds only if it is true, so it is checked against the routing table both ways: a
// described endpoint that does not exist and a served one nobody described fail in opposite ways. And the
// command spec served beside it, read and written over HTTP.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestOpenAPIMatchesTheRoutes(t *testing.T) {
	doc, err := OpenAPIDocument()
	if err != nil {
		t.Fatalf("the shipped openapi.yaml does not parse: %v", err)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatal("the document has no paths")
	}
	described := map[string]bool{}
	for path, item := range paths {
		methods, _ := item.(map[string]any)
		for method := range methods {
			if m := strings.ToUpper(method); slices.Contains([]string{"GET", "POST", "PUT", "DELETE", "PATCH"}, m) {
				described[m+" "+path] = true
			}
		}
	}
	served := map[string]bool{}
	for _, r := range (&Server{}).routes() {
		// Go's trailing wildcard is a plain parameter in OpenAPI.
		pattern := strings.ReplaceAll(r.Pattern, "...}", "}")
		served[pattern] = true
		if !described[pattern] {
			t.Errorf("route %q is not in openapi.yaml", r.Pattern)
		}
		// Even the document needs the key: through a tunnel it would tell the internet what is listening.
		if r.Public && r.Pattern != "GET /healthz" {
			t.Errorf("%q is public", r.Pattern)
		}
	}
	for pattern := range described {
		if !served[pattern] {
			t.Errorf("openapi.yaml describes %q, which the server does not serve", pattern)
		}
	}
}

func TestDocumentAndCommandEndpoints(t *testing.T) {
	h := answering(t, answers("uuid-q", "ok"))
	h.headlessSession("q", "uuid-q", 1)
	for _, e := range []exchange{
		{"GET", "/openapi.yaml", nil, 200, "ClaudeBox API"},
		{"GET", "/openapi.json", nil, 200, "ClaudeBox API"},
		{"GET", "/commands", nil, 200, `"path":"` + h.ConfigPath + `"`},
		{"GET", "/commands", nil, 200, `"name":"/clear"`},
		// snake_case like every other endpoint, not Go's field names.
		{"GET", "/commands", nil, 200, `"effect":"`},
		{"GET", "/commands", nil, 200, `!"Name"`},
		{"GET", "/commands", nil, 200, `!"Effect"`},
		{"GET", "/commands", nil, 200, `!"RequiresArgs"`},
		// JSON is YAML, so one parser reads both.
		{"PUT", "/commands", `{"version":1,"commands":[{"name":"/compact","effect":"forward"}]}`, 200, ""},
		// Read per request rather than cached, so the change applies to the next one.
		{"PUT", "/commands", "version: 1\ncommands:\n  - name: /context\n    effect: forward\n", 200, ""},
		{"POST", "/sessions/q/command", map[string]any{"command": "/context", "respond_within": "5s"}, 200, ""},
		{"POST", "/sessions/q/command", map[string]any{"command": "/clear"}, 400, ""},
	} {
		h.expect(t, e)
	}
}

// What GET returns must go back in through PUT. It did not while Command carried only YAML tags, and no test
// noticed because each direction was only ever exercised alone.
func TestTheCommandSpecRoundTripsAndRefusesAMalformedOne(t *testing.T) {
	h := answering(t, answers("s", "hi"))
	before := h.json(h.do("GET", "/commands", nil))
	raw, _ := json.Marshal(map[string]any{"version": before["version"], "commands": before["commands"]})
	for _, e := range []exchange{
		{"PUT", "/commands", "commands: [broken: [", 400, ""},
		{"PUT", "/commands", "version: 1\ncommands:\n  - name: /x\n    effect: teleport\n", 400, ""},
		{"PUT", "/commands", string(raw), 200, ""},
	} {
		h.expect(t, e)
	}
	if after := h.json(h.do("GET", "/commands", nil)); fmt.Sprint(after["commands"]) != fmt.Sprint(before["commands"]) {
		t.Errorf("the spec changed:\n before %v\n after  %v", before["commands"], after["commands"])
	}
}
