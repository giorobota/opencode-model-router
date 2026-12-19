package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIndependentVerificationUsesActualImplementerAndRequiresEvidence(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	path := filepath.Join(workspace, "plan.json")
	const impl = "nebius/demo/balanced"
	const verifier = "nebius/demo/economy"
	plan := taskPlan{Steps: []planStep{
		{ID: "implement", Wave: 1, Prompt: "implementation", Route: decision{Model: &candidate{Model: verifier}}},
		{ID: "verify", Wave: 2, Prompt: "verification", DependsOn: []string{"implement"}, Route: decision{
			Model: &candidate{Model: impl}, Candidates: []candidate{{Model: impl}, {Model: verifier}},
		}},
	}}
	if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
		t.Fatal(err)
	}
	if err := changeTracker(ctx, path, func(state *tracker) error {
		step := state.step("implement")
		if err := startTracked(state, step); err != nil {
			return err
		}
		step.Runner = "opencode/" + impl
		return finishTracked(step, done, "")
	}); err != nil {
		t.Fatal(err)
	}
	fake := fakeOpenCode(t, `test "$3" = nebius/demo/economy
grep -q 'Independent verification gate'
if [ "${PASS_CHECK:-}" = 1 ]; then
  printf '%s\n' '{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed","metadata":{"exit":0}}}}'
fi
printf '%s\n' '{"type":"text","part":{"text":"OPTIMUS_VERDICT: PASS | checked the implementation"}}'
`)
	run := func() error {
		return runTaskWith(ctx, path, "verify", fake, time.Second, false, io.Discard, io.Discard, runnerSelection{Name: "opencode"})
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "without a successful final command") {
		t.Fatalf("verification passed without an observed check: %v", err)
	}
	t.Setenv("PASS_CHECK", "1")
	if err := run(); err != nil {
		t.Fatal(err)
	}
	state, err := readTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	if step := state.step("verify"); step.State != done || step.Runner != "opencode/"+verifier || step.Attempt != 2 {
		t.Fatalf("unexpected verification result: %+v", step)
	}
}

func TestExplicitRoleModelsRunIndependentNativeVerification(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	path := filepath.Join(workspace, "plan.json")
	tools := t.TempDir()
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(tools, "codex"), []byte(`#!/bin/sh
set -eu
test "$1 $2 $3" = 'exec --sandbox read-only'
grep -q 'Independent verification gate'
printf '%s\n' '{"type":"item.completed","item":{"type":"command_execution","exit_code":0}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"OPTIMUS_VERDICT: PASS | verified the fixture"}}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	fake := fakeOpenCode(t, `case "$3" in
nebius/demo/advanced)
  cat >/dev/null
  printf '%s\n' '{"type":"text","part":{"text":"{\"category\":\"code\",\"summary\":\"Build the fixture.\",\"assessment\":\"Check that it exists.\"}"}}' ;;
nebius/demo/balanced)
  grep -q 'Apply the implementation'
  touch app-fixture ;;
*) exit 1 ;;
esac
`)
	args := []string{"plan", "--implementation", "--dir", workspace, "--track", path, "--inventory", "examples/inventory.json",
		"--opencode", fake, "--planning-model", "nebius/demo/advanced", "--execution-model", "nebius/demo/balanced", "--verification-model", "codex"}
	var diagnostics bytes.Buffer
	if err := dispatch(ctx, append(args, "Build a fixture"), strings.NewReader(""), io.Discard, &diagnostics); err != nil {
		t.Fatalf("plan failed: %v\n%s", err, &diagnostics)
	}
	if err := runAllTasks(ctx, path, fake, 5*time.Second, false, io.Discard, &diagnostics, runnerSelection{Name: "opencode"}); err != nil {
		t.Fatalf("run failed: %v\n%s", err, &diagnostics)
	}
	state, err := readTracker(path)
	if err != nil || state.step("verify").Runner != "codex" || state.status().Done != 2 {
		t.Fatalf("unexpected roles or result: %+v (%v)\n%s", state, err, &diagnostics)
	}
}

func TestExplicitVerifierRejectsTheImplementationModel(t *testing.T) {
	model := &candidate{Model: "nebius/deepseek-ai/DeepSeek-V4-Pro-0813"}
	plan := taskPlan{Steps: []planStep{
		{ID: "implement", Route: decision{Model: model}},
		{ID: "verify", Route: decision{Model: &candidate{Model: "other/DeepSeek-V4-Pro-0813"}}},
	}}
	if err := assignIndependentVerifier(&plan, true); err == nil {
		t.Fatal("accepted the implementation model under a second provider alias")
	}
}

func TestClaudeVerificationRequiresSuccessfulToolResult(t *testing.T) {
	for _, tc := range []struct {
		toolError string
		pass      bool
	}{{"false", true}, {"true", false}} {
		events := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"check"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"check","is_error":` + tc.toolError + `}]}}
{"type":"result","result":"OPTIMUS_VERDICT: PASS | checked the fixture"}`
		verdict, observed, err := readNativeVerification(strings.NewReader(events), io.Discard, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := verificationResult(verdict, observed); (err == nil) != tc.pass {
			t.Fatalf("unexpected verdict for tool error=%s: %v", tc.toolError, err)
		}
	}
}
