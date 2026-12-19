package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanPromptReview(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "opencode")
	capture := filepath.Join(dir, "prompt")
	t.Setenv("REVIEW_CAPTURE", capture)
	script := `#!/bin/sh
set -eu
test "$1 $2 $3 $4 $5 $6" = 'run --model nebius/demo/economy --pure --format json'
test "$OPENCODE_PERMISSION" = '{"*":"deny","external_directory":"deny"}'
cat > "$REVIEW_CAPTURE"
if [ "${REVIEW_BAD_RESPONSE:-}" = 1 ]; then
  printf '%s\n' '{"type":"text","part":{"text":"Not a review"}}'
else
  printf '%s\n' '{"type":"text","part":{"text":"{\"category\":\"docs\",\"summary\":\"Explain checkout.\",\"assessment\":\"Trace a successful purchase.\",\"questions\":{\"scope\":{\"question\":\"Which checkout flow?\",\"why\":\"Flows differ by client.\"}}}"}}'
fi
`
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	run := func(flags ...string) (taskPlan, string) {
		t.Helper()
		args := append([]string{"plan", "--inventory", "examples/inventory.json", "--opencode", fake, "--json", "--show-prompt"}, flags...)
		var output, diagnostics bytes.Buffer
		if err := dispatch(context.Background(), append(args, "Map checkout"), strings.NewReader(""), &output, &diagnostics); err != nil {
			t.Fatalf("plan: %v, diagnostics: %s", err, &diagnostics)
		}
		var plan taskPlan
		if err := json.Unmarshal(output.Bytes(), &plan); err != nil {
			t.Fatal(err)
		}
		return plan, diagnostics.String()
	}

	plan, _ := run("--review", "--dry-run")
	if _, err := os.Stat(capture); !os.IsNotExist(err) || plan.Review != nil {
		t.Fatalf("dry run invoked reviewer: %+v (%v)", plan.Review, err)
	}

	plan, diagnostics := run("--review")
	if plan.Review == nil || plan.Review.Model != "nebius/demo/economy" || plan.Steps[0].Category != "docs" || len(plan.Questions) != 0 {
		t.Fatalf("unexpected plan: %+v, diagnostics: %s", plan, diagnostics)
	}
	payload, err := os.ReadFile(capture)
	if err != nil || !strings.Contains(string(payload), `"prompt":"Map checkout"`) || !strings.Contains(string(payload), `"follow_ups":false`) {
		t.Fatalf("unexpected review payload: %q (%v)", payload, err)
	}

	plan, _ = run("--review", "--questions", "--category", "code")
	if plan.Steps[0].Category != "code" || len(plan.Questions) != 1 || plan.Questions[0].Ask != "Which checkout flow?" {
		t.Fatalf("unexpected plan with questions and explicit category: %+v", plan)
	}
	plan, _ = run("--review", "--questions", "--answer", "scope=Mobile checkout")
	if len(plan.Questions) != 1 || plan.Questions[0].Answer != "Mobile checkout" || !strings.Contains(plan.Steps[0].Prompt, "Mobile checkout") {
		t.Fatalf("explicit answer lost after review: %+v", plan)
	}

	t.Setenv("REVIEW_BAD_RESPONSE", "1")
	plan, diagnostics = run("--review", "--questions")
	if plan.Review != nil || plan.Steps[0].Category != "code" || len(plan.Questions) == 0 || !strings.Contains(diagnostics, "using local planning") {
		t.Fatalf("unexpected fallback: %+v, diagnostics: %s", plan, diagnostics)
	}
}

func TestPlanExecutionPreferenceUsesCheapPlannerAndEligibleAssignments(t *testing.T) {
	dir := t.TempDir()
	var models []model
	if err := readJSON("examples/inventory.json", &models); err != nil {
		t.Fatal(err)
	}
	models[2].ID = preferredExecutionModel
	inventory := filepath.Join(dir, "inventory.json")
	if err := saveJSON(inventory, models); err != nil {
		t.Fatal(err)
	}
	fake := fakeOpenCode(t, `test "$3" = nebius/demo/economy
prompt="$(cat)"
printf '%s' "$prompt" | grep -Fq '"routing"'
if printf '%s' "$prompt" | grep -Fq '"preference":"balanced"'; then
  printf '%s' "$prompt" | grep -Fq 'OptimusAI model routing'
fi
printf '%s\n' '{"type":"text","part":{"text":"{\"category\":\"code\",\"summary\":\"Update the app.\",\"assessment\":\"Run the tests.\",\"assignments\":{\"inspect-code\":\"`+preferredExecutionModel+`\",\"implement\":\"nebius/demo/balanced\",\"verify\":\"unlisted/model\"}}"}}'
`)
	for _, tc := range []struct {
		preference executionPreference
		implement  string
		verify     string
	}{
		{economyExecution, "nebius/demo/economy", "nebius/demo/balanced"},
		{balancedExecution, "nebius/demo/balanced", "nebius/demo/economy"},
		{performanceExecution, preferredExecutionModel, "nebius/demo/economy"},
	} {
		t.Run(string(tc.preference), func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			tracker := filepath.Join(dir, string(tc.preference)+".json")
			args := []string{"plan", "--execution-preference", string(tc.preference), "--inventory", inventory,
				"--opencode", fake, "--dir", dir, "--track", tracker, "--json", "--implementation", "Update the app"}
			if err := dispatch(context.Background(), args, strings.NewReader(""), &output, &diagnostics); err != nil {
				t.Fatalf("plan: %v\n%s", err, &diagnostics)
			}
			var plan taskPlan
			if err := json.Unmarshal(output.Bytes(), &plan); err != nil || plan.Review == nil ||
				plan.Review.Model != "nebius/demo/economy" {
				t.Fatalf("unexpected planning model: %+v (%v)\n%s", plan.Review, err, &diagnostics)
			}
			state, err := readTracker(tracker)
			if err != nil || state.step("implement").Model != tc.implement || state.step("verify").Model != tc.verify {
				t.Fatalf("unexpected saved execution models: %+v (%v)", state.Steps, err)
			}
		})
	}
}
