package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestInteractiveReopensTrackerAndHandlesQuestions(t *testing.T) {
	ctx := context.Background()
	project, store := t.TempDir(), t.TempDir()
	path := filepath.Join(store, "plan-example.json")
	plan := taskPlan{
		Steps:     []planStep{{ID: "review", Wave: 1, Task: "Review checkout", Prompt: "Review checkout"}},
		Questions: []planQuestion{{ID: "scope", Ask: "Which packages should change?"}},
	}
	if err := createTracker(ctx, path, project, nil, plan); err != nil {
		t.Fatal(err)
	}
	input := strings.NewReader("/status\n/answer scope\tCheckout only\n/status\n/exit\n")
	var out, diagnostics bytes.Buffer
	if err := interactive(ctx, project, store, input, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if diagnostics.Len() != 0 || strings.Count(out.String(), "Which packages should change?") != 1 ||
		!strings.Contains(out.String(), "Active tracker: "+path) ||
		!strings.Contains(out.String(), "Saved answer to scope") {
		t.Fatalf("unexpected session output: %q\ndiagnostics: %q", out.String(), diagnostics.String())
	}
	state, err := readTracker(path)
	if err != nil || state.Questions[0].Answer != "Checkout only" {
		t.Fatalf("answer was not saved: %+v, %v", state, err)
	}
}
