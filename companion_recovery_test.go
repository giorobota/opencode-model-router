package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutomaticRecoveryPassesErrorsOnceToConfiguredModel(t *testing.T) {
	for _, wantFailure := range []bool{false, true} {
		workspace, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "plan.json")
		ctx := context.Background()
		plan := taskPlan{Steps: []planStep{{
			ID: "implement", Wave: 1, Prompt: "Implement fixture",
			Route: decision{Model: &candidate{Model: "nebius/demo/economy"}},
		}}}
		if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FIXTURE_RECOVERY_FAILS", map[bool]string{true: "1", false: "0"}[wantFailure])
		fake := fakeOpenCode(t, `prompt="$(cat)"
if [ "$3" = nebius/demo/economy ]; then
  printf '%s\n' '{"type":"error","error":{"data":{"message":"Fixture tool failure"}}}'
else
  test "$3" = nebius/demo/balanced
  printf '%s' "$prompt" | grep -q 'Fixture tool failure'
  if [ "$FIXTURE_RECOVERY_FAILS" = 1 ]; then
    printf '%s\n' '{"type":"error","error":{"message":"Recovery failed too"}}'
  else
    printf '%s\n' '{"type":"text","part":{"text":"Recovered using the failure handoff"}}'
  fi
fi
`)
		bridge := &companionBridge{
			ctx: ctx, workspace: workspace, timeout: 5 * time.Second,
			models: modelOptions{Inventory: "examples/inventory.json", Executable: fake},
			runner: runnerSelection{Name: "opencode"}, recoveryModel: "nebius/demo/balanced",
			logger: log.New(io.Discard, "", 0),
		}
		var output bytes.Buffer
		runErr := bridge.runWithRecovery(path, &output)
		state, readErr := readTracker(path)
		if (runErr != nil) != wantFailure || readErr != nil || state.Steps[0].Attempt != 2 ||
			state.Steps[0].Model != "nebius/demo/balanced" ||
			strings.Count(output.String(), "[RECOVERY]") != 1 {
			t.Fatalf("unexpected recovery: %v, tracker %+v (%v)\n%s", runErr, state, readErr, &output)
		}
	}
}

func TestToolErrorsTriggerRecoveryForTrackedTasks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		attempt int
		message string
	}{
		{
			name: "unresolved tool error despite successful exit", attempt: 2,
			body:    `printf '%s\n' '{"type":"text","part":{"text":"Inspection complete"}}'`,
			message: "finished with unresolved tool errors",
		},
		{
			name: "repeated tool errors stop the model", attempt: 2,
			body:    `printf '%s\n' "$tool_error" "$tool_error"; exec sleep 60`,
			message: "stopped after three consecutive tool errors",
		},
		{
			name: "successful retry of the same tool", attempt: 1,
			body: `printf '%s\n' '{"type":"tool_use","part":{"tool":"read","state":{"status":"completed"}}}'`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(workspace, defaultTracker)
			ctx := context.Background()
			plan := taskPlan{Steps: []planStep{{
				ID: "inspect-code", Wave: 1, Prompt: "Inspect the fixture", ReadOnly: true,
				Route: decision{Model: &candidate{Model: "nebius/demo/economy"}},
			}}}
			if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FIXTURE_FAILURE_REASON", tc.message)
			fake := fakeOpenCode(t, `prompt="$(cat)"
if [ "$3" = nebius/demo/economy ]; then
  tool_error='{"type":"tool_use","part":{"tool":"read","state":{"status":"error","error":"SchemaError(Missing key at [filePath])"}}}'
  printf '%s\n' "$tool_error"
  `+tc.body+`
else
  test "$3" = nebius/demo/balanced
  printf '%s' "$prompt" | grep -Fq 'SchemaError(Missing key at [filePath])'
  printf '%s' "$prompt" | grep -Fq "$FIXTURE_FAILURE_REASON"
  printf '%s\n' '{"type":"tool_use","part":{"tool":"read","state":{"status":"completed"}}}'
fi
`)
			bridge := &companionBridge{
				ctx: ctx, workspace: workspace, timeout: 5 * time.Second,
				models: modelOptions{Inventory: "examples/inventory.json", Executable: fake},
				runner: runnerSelection{Name: "opencode"}, recoveryModel: "nebius/demo/balanced",
				logger: log.New(io.Discard, "", 0),
			}
			var output bytes.Buffer
			if err := bridge.runWithRecovery(path, &output); err != nil {
				t.Fatalf("run failed: %v\n%s", err, &output)
			}
			state, err := readTracker(path)
			if err != nil || state.Steps[0].State != done || state.Steps[0].Attempt != tc.attempt ||
				strings.Count(output.String(), "[RECOVERY]") != tc.attempt-1 {
				t.Fatalf("unexpected tracker %+v (%v)\n%s", state, err, &output)
			}
		})
	}
}
