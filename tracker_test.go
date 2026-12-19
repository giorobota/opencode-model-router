package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTrackedPlanSurfacesQuestionsAndUpdatesHandoffs(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "plans", "refactor.json")
	ctx := context.Background()
	invoke := func(args ...string) (string, error) {
		t.Helper()
		var output bytes.Buffer
		err := dispatch(ctx, args, strings.NewReader(""), &output, io.Discard)
		return output.String(), err
	}
	must := func(args ...string) string {
		t.Helper()
		result, err := invoke(args...)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	plan := must("plan", "--dir", root, "--inventory", "examples/inventory.json", "--track", path,
		"--questions", "--answer", "scope=Checkout only", "--json", "Refactor the checkout flow")
	var initial taskPlan
	if err := json.Unmarshal([]byte(plan), &initial); err != nil {
		t.Fatal(err)
	}
	if len(initial.Steps) != 4 || len(initial.Questions) != 3 || initial.Questions[0].Answer != "Checkout only" ||
		initial.Steps[0].Prompt != "" {
		t.Fatalf("unexpected plan: %+v", initial)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("tracker is missing or is not private: %v", err)
	}
	first := must("status", "--track", path)
	if !strings.Contains(first, "4 pending (2 ready)") || !strings.Contains(first, "Waiting for inspect-decisions, inspect-code") ||
		!strings.Contains(first, "compatibility") || strings.Contains(first, "Checkout only") {
		t.Fatalf("unexpected initial status: %s", first)
	}

	if _, err := invoke("task", "--track", path, "start", "implement"); err == nil {
		t.Fatal("a dependent task started before its prerequisites")
	}
	must("answer", "--track", path, "compatibility", "Keep the public handler stable.")
	must("task", "--track", path, "start", "inspect-decisions")
	must("task", "--track", path, "start", "inspect-code")
	middle := must("status", "--track", path)
	if !strings.Contains(middle, "2 in progress") || strings.Contains(middle, "compatibility:") {
		t.Fatalf("unexpected intermediate status: %s", middle)
	}
	must("task", "--track", path, "--note", "Follow the catalog ADR.", "done", "inspect-decisions")
	must("task", "--track", path, "done", "inspect-code")

	fake := fakeOpenCode(t, `test "$1" = run
test "$4" = --format
test "$5" = json
prompt="$(cat)"
printf '%s' "$prompt" | grep -q 'Checkout only'
printf '%s' "$prompt" | grep -q 'Keep the public handler stable.'
printf '%s' "$prompt" | grep -q 'Follow the catalog ADR.'
printf '%s\n' '{"type":"text","part":{"text":"Implemented."}}'
`)
	result := must("task", "--track", path, "--opencode", fake, "run", "implement")
	if strings.TrimSpace(result) != "Implemented." {
		t.Fatalf("unexpected subprocess output: %s", result)
	}
	finish := must("status", "--track", path)
	if !strings.Contains(finish, "3 done · 0 in progress · 1 pending (1 ready)") {
		t.Fatalf("unexpected final status: %s", finish)
	}
	if _, err := invoke("plan", "--dir", root, "--inventory", "examples/inventory.json", "--track", path,
		"Refactor another part"); err == nil {
		t.Fatal("an existing tracker was overwritten")
	}
}

func TestTrackedFailureCanRetryAndDuplicateStartsAreRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	ctx := context.Background()
	plan := taskPlan{Steps: []planStep{{
		ID: "edit", Wave: 1, Task: "Make an edit", Prompt: "Make an edit",
		Route: decision{Model: &candidate{Model: "nebius/demo/economy"}},
	}}}
	if err := createTracker(ctx, path, ".", nil, plan); err != nil {
		t.Fatal(err)
	}
	fake := fakeOpenCode(t, `cat >/dev/null
printf '%s\n' '{"type":"error","error":{"name":"FixtureError"}}'
`)
	if err := runTaskWith(ctx, path, "edit", fake, time.Second, false, io.Discard, io.Discard, runnerSelection{Name: "opencode"}); err == nil {
		t.Fatal("tracked run should fail on an OpenCode error event")
	}
	state, err := readTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Steps[0].State != failed || state.Steps[0].Attempt != 1 {
		t.Fatalf("unexpected failed task: %+v", state.Steps[0])
	}

	var workers sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			results <- changeTracker(ctx, path, func(current *tracker) error {
				return startTracked(current, current.step("edit"))
			})
		}()
	}
	workers.Wait()
	close(results)
	started := 0
	for result := range results {
		if result == nil {
			started++
		}
	}
	state, err = readTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	if started != 1 || state.Steps[0].State != running || state.Steps[0].Attempt != 2 {
		t.Fatalf("duplicate claim or invalid transition: %d starts, %+v", started, state.Steps[0])
	}
}

func TestRunAllFollowsWavesAndResumesAfterFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	ctx := context.Background()
	route := decision{Model: &candidate{Model: "nebius/demo/economy"}}
	plan := taskPlan{Steps: []planStep{
		{ID: "verify", Wave: 3, DependsOn: []string{"edit"}, Prompt: "verify", Route: route},
		{ID: "review", Wave: 1, Prompt: "review", Route: route},
		{ID: "edit", Wave: 2, DependsOn: []string{"review"}, Prompt: "edit", Route: route},
	}}
	if err := createTracker(ctx, path, t.TempDir(), nil, plan); err != nil {
		t.Fatal(err)
	}
	fake := fakeOpenCode(t, `task="$(sed -n '1p')"
if [ "$task" = edit ] && [ "${FAIL_EDIT:-}" = 1 ]; then
	printf '%s\n' '{"type":"error"}'
	exit 0
fi
printf '{"type":"text","part":{"text":"%s"}}\n' "$task"
`)
	run := func() (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := dispatch(ctx, []string{"task", "--track", path, "--opencode", fake, "run-all"}, strings.NewReader(""), &out, io.Discard)
		return out.String(), err
	}

	if err := changeTracker(ctx, path, func(state *tracker) error {
		return startTracked(state, state.step("review"))
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err == nil || !strings.Contains(err.Error(), "review is already in progress") || out != "" {
		t.Fatalf("expected batch to stop for active work, got %q and %v", out, err)
	}
	if err := changeTracker(ctx, path, func(state *tracker) error {
		return finishTracked(state.step("review"), failed, "Interrupted elsewhere")
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAIL_EDIT", "1")
	if out, err := run(); err == nil || !strings.Contains(err.Error(), "task edit") || out != "review\n" {
		t.Fatalf("expected review then edit failure, got %q and %v", out, err)
	}
	state, err := readTracker(path)
	if err != nil || state.step("edit").State != failed || state.step("verify").State != pending {
		t.Fatalf("failure did not preserve pending work: %+v, %v", state, err)
	}

	t.Setenv("FAIL_EDIT", "")
	if out, err := run(); err != nil || out != "edit\nverify\n" {
		t.Fatalf("expected resume to skip review, got %q and %v", out, err)
	}
	state, err = readTracker(path)
	if err != nil || state.status().Done != 3 || state.step("review").Attempt != 2 || state.step("edit").Attempt != 2 {
		t.Fatalf("unexpected final tracker: %+v, %v", state, err)
	}
	if out, err := run(); err != nil || out != "" {
		t.Fatalf("expected a completed tracker to do no work, got %q and %v", out, err)
	}
}

func TestEvaluationEmitsPendingAndRunningCounts(t *testing.T) {
	progress := &bytes.Buffer{}
	fake := fakeOpenCode(t, `cat >/dev/null
printf '%s\n' '{"type":"text","part":{"text":"yes"}}'
`)
	yes := "yes"
	jobs := []evalJob{
		{Task: evalCase{ID: "one", Prompt: "Say yes", Checks: []check{{Equals: &yes}}}, Model: pricedModel("test", 1, 1)},
		{Task: evalCase{ID: "two", Prompt: "Say yes", Checks: []check{{Equals: &yes}}}, Model: pricedModel("test", 1, 1)},
	}
	results := evaluate(context.Background(), jobs, evalOptions{fake, ".", time.Second, 2}, progress)
	for _, result := range results {
		if !result.Passed {
			t.Fatalf("unexpected eval result: %+v", result)
		}
	}
	for _, sample := range []string{"Eval started: ", "1 pending, 1 in progress", "0 pending, 0 in progress, 2 passed, 0 failed"} {
		if !strings.Contains(progress.String(), sample) {
			t.Fatalf("missing %q in progress output %q", sample, progress.String())
		}
	}
}

func TestPlanQuestionsRequireOptInAndRetainExplicitAnswers(t *testing.T) {
	invoke := func(flags ...string) taskPlan {
		t.Helper()
		args := append([]string{"plan", "--inventory", "examples/inventory.json", "--show-prompt", "--json"}, flags...)
		args = append(args, "Refactor checkout")
		var output, diagnostics bytes.Buffer
		if err := dispatch(context.Background(), args, strings.NewReader(""), &output, &diagnostics); err != nil {
			t.Fatalf("plan: %v, diagnostics: %s", err, &diagnostics)
		}
		var result taskPlan
		if err := json.Unmarshal(output.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if plan := invoke(); len(plan.Steps) == 0 || len(plan.Questions) != 0 {
		t.Fatalf("default plan: %+v", plan)
	}
	if plan := invoke("--questions"); len(plan.Questions) == 0 {
		t.Fatal("missing opt-in questions")
	}
	plan := invoke("--answer", "scope=Checkout only")
	if len(plan.Questions) != 1 || plan.Questions[0].Answer != "Checkout only" ||
		!strings.Contains(plan.Steps[0].Prompt, "Checkout only") {
		t.Fatalf("explicit answer was not preserved by itself: %+v", plan)
	}
}
