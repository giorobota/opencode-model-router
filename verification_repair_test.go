package main

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunAllCreatesRepairTaskAndReverifies(t *testing.T) {
	for _, shouldPass := range []bool{true, false} {
		t.Run(map[bool]string{true: "passes after repair", false: "stops after one repair"}[shouldPass], func(t *testing.T) {
			workspace := t.TempDir()
			path := filepath.Join(workspace, "plan.json")
			ctx := context.Background()
			plan := taskPlan{Steps: []planStep{
				{ID: "implement", Wave: 1, Prompt: "implement the fixture", Route: decision{Model: &candidate{Model: "fixture/executor"}}},
				{ID: "verify", Wave: 2, Prompt: "verify the fixture", DependsOn: []string{"implement"},
					Route: decision{Model: &candidate{Model: "fixture/verifier"}}},
			}}
			if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REPAIR_PASSES", map[bool]string{true: "1", false: "0"}[shouldPass])
			fake := fakeOpenCode(t, `prompt="$(cat)"
case "$3" in
fixture/executor)
  if printf '%s' "$prompt" | grep -q 'menu item was missing'; then
    printf '%s' 'fixed' > menu
  else
    printf '%s' 'initial' > menu
  fi ;;
fixture/verifier)
  if [ "$REPAIR_PASSES" = 1 ] && [ "$(cat menu)" = fixed ]; then
    printf '%s\n' '{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed","metadata":{"exit":0}}}}'
    printf '%s\n' '{"type":"text","part":{"text":"OPTIMUS_VERDICT: PASS | checked both menu items"}}'
  else
    printf '%s\n' '{"type":"tool_use","part":{"tool":"read","state":{"status":"error","error":"fixture read failed"}}}'
    printf '%s\n' '{"type":"text","part":{"text":"OPTIMUS_VERDICT: FAIL | menu item was missing"}}'
  fi ;;
*) exit 1 ;;
esac
`)
			var diagnostics bytes.Buffer
			err := runAllTasks(ctx, path, fake, 5*time.Second, false, io.Discard, &diagnostics, runnerSelection{Name: "opencode"})
			if (err == nil) != shouldPass || strings.Count(diagnostics.String(), "[REPAIR]") != 1 {
				t.Fatalf("unexpected outcome %v\n%s", err, &diagnostics)
			}
			state, err := readTracker(path)
			if err != nil {
				t.Fatal(err)
			}
			repair, verify := state.step(verificationRepairID), state.step("verify")
			if len(state.Steps) != 3 || repair == nil || repair.State != done || repair.Runner != "opencode/fixture/executor" ||
				verify.Attempt != 2 || verify.Runner != "opencode/fixture/verifier" || (verify.State == done) != shouldPass {
				t.Fatalf("unexpected repair and verification: %+v\n%s", state.Steps, &diagnostics)
			}
		})
	}
}
