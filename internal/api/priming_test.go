package api

// Priming invokes a session's skills at creation. A skill costs a real turn, measured at twenty seconds of
// API time, so priming is slow by nature; the ways it can quietly not happen are what these cover.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/vutran1710/claudebox/internal/store"
)

func TestPriming(t *testing.T) {
	if !ValidSkillRef("my-plugin:some-skill") {
		t.Error("a plugin skill reference was rejected")
	}
	cases := []struct {
		installed, skills []string
		status            string
		err               string
		prompts, invoked  string
	}{
		// The next query must resume the conversation priming made, not recreate it.
		{[]string{"inline", "testing"}, []string{"inline", "testing"}, store.Done, "", "/inline,/testing", "[inline testing]"},
		// Caught before a turn is spent: no Claude Code version marks an unknown command as an error.
		{nil, []string{"nope"}, store.Failed, "not installed", "", "<nil>"},
		// Half of what was asked for is worse than saying which half failed.
		{[]string{"one", "three"}, []string{"one", "missing", "three"}, store.Failed, "not installed", "/one", "[one]"},
	}
	for _, c := range cases {
		var calls claudeCalls
		h := answering(t, calls.echo("loaded"))
		h.install(c.installed...)
		w := h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "primed", "skills": c.skills, "respond_within": "30s"}, 201, ""})

		priming, _ := h.json(w)["priming"].(map[string]any)
		var prompts []string
		for _, argv := range calls.argv {
			prompts = append(prompts, argv[len(argv)-1])
		}
		got, _ := h.Store.Get("primed")
		if priming["status"] != c.status || !strings.Contains(fmt.Sprint(priming["error"]), c.err) ||
			strings.Join(prompts, ",") != c.prompts || fmt.Sprint(priming["invoked"]) != c.invoked || got == nil || c.status == store.Done && got.Turns != len(c.skills) {
			t.Errorf("skills %v of %v: priming %v, invoked %q, session %+v", c.skills, c.installed, priming, prompts, got)
		}
		// Priming failing is not creation failing: the session exists, and its slot is free.
		h.expect(t, exchange{"POST", "/sessions/primed/query", ask, 200, ""})
	}
}

// Priming holds the session's one query slot, so the session exists before it is usable, by design.
func TestPrimingThatOutrunsTheWindowHoldsTheSession(t *testing.T) {
	h, _ := stalled(t, "later")
	h.install("inline")
	w := h.expect(t, exchange{"POST", "/sessions", map[string]any{"name": "slow", "skills": []string{"inline"}, "respond_within": "100ms"}, 201, ""})

	if priming, _ := h.json(w)["priming"].(map[string]any); priming["status"] != store.Running || priming["poll"] == nil || priming["job"] == nil {
		t.Fatalf("priming = %v, want running with a job to poll", priming)
	}
	h.expect(t, exchange{"POST", "/sessions/slow/query", map[string]any{"prompt": "hi", "respond_within": "1s"}, 409, "already has a query running"})
}
