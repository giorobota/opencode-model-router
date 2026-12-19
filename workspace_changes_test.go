package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestImplementationRequiresAnActualProjectChange(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	workspace := t.TempDir()
	init := exec.Command("git", "init", "-q", workspace)
	if output, err := init.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	source := filepath.Join(workspace, "app.txt")
	if err := os.WriteFile(source, []byte("starting contents"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(workspace, defaultTracker)
	ctx := context.Background()
	plan := taskPlan{Objective: "Update the application", Steps: []planStep{{
		ID: "implement", Wave: 1, Prompt: "Update the application",
		ExpectChanges: true, Route: decision{Model: &candidate{Model: "nebius/demo/economy"}},
	}}}
	if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	run := func(fake string) error {
		return runTaskWith(ctx, path, "implement", fake, 5*time.Second, false, io.Discard, &diagnostics,
			runnerSelection{Name: "opencode"})
	}
	if err := run(fakeOpenCode(t, `cat >/dev/null
printf '%s\n' '{"type":"tool_use","part":{"tool":"edit","state":{"status":"error","error":"Could not find oldString"}}}'
printf '%s\n' '{"type":"text","part":{"text":"Here is the implementation plan."}}'
`)); err == nil || !strings.Contains(err.Error(), "without changing project files") ||
		!strings.Contains(diagnostics.String(), "[ERROR] edit tool: Could not find oldString") {
		t.Fatalf("expected a no-change failure, got %v", err)
	}
	if err := run(fakeOpenCode(t, `test "$6" = --agent
test "$7" = build
prompt="$(cat)"
printf '%s' "$prompt" | grep -q 'Previous attempt diagnostics'
printf '%s' "$prompt" | grep -q 'edit tool: Could not find oldString'
printf '%s' 'updated contents' > app.txt
printf '%s\n' '{"type":"text","part":{"text":"Updated app.txt."}}'
`)); err != nil {
		t.Fatal(err)
	}
	state, err := readTracker(path)
	if err != nil || state.Steps[0].State != done || state.Steps[0].Attempt != 2 {
		t.Fatalf("expected a successful implementation retry, got %+v, %v", state, err)
	}
}
