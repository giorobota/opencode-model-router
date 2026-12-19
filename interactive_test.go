package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInteractiveRunAllUsesSelectedRunner(t *testing.T) {
	ctx := context.Background()
	project, store := t.TempDir(), t.TempDir()
	fake := fakeOpenCode(t, `test "$6" = batch-model
cat
printf '\n'
`)
	dir := filepath.Dir(fake)
	if err := os.Rename(fake, filepath.Join(dir, "codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	plan := taskPlan{Steps: []planStep{
		{ID: "first", Wave: 1, Prompt: "First task."},
		{ID: "second", Wave: 2, DependsOn: []string{"first"}, Prompt: "Second task."},
	}}
	path := filepath.Join(store, "plan-example.json")
	if err := createTracker(ctx, path, project, nil, plan); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	if err := interactive(ctx, project, store, strings.NewReader("/run-all codex batch-model\n/exit\n"), &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "First task.\nSecond task.\n") || !strings.Contains(diagnostics.String(), "All tasks are done.") {
		t.Fatalf("unexpected console output: %q, diagnostics: %q", out.String(), diagnostics.String())
	}
	state, err := readTracker(path)
	if err != nil || state.status().Done != 2 || state.step("second").Runner != "codex/batch-model" {
		t.Fatalf("unexpected tracker: %+v, %v", state, err)
	}
}

func TestInteractiveBuildImplementsAndVerifiesDespiteDocsReview(t *testing.T) {
	ctx := context.Background()
	project, store := t.TempDir(), t.TempDir()
	fake := fakeOpenCode(t, `if [ "$1" = models ]; then
	printf '%s\n' 'fixture/builder' '{"limit":{"context":64000,"output":8192},"capabilities":{"toolcall":true},"cost":{"input":0,"output":0}}'
	printf '%s\n' 'fixture/verifier' '{"limit":{"context":64000,"output":8192},"capabilities":{"toolcall":true},"cost":{"input":1,"output":1}}'
	exit 0
fi
prompt="$(cat)"
if [ "$4" = --pure ]; then
	printf '%s\n' '{"type":"text","part":{"text":"{\"category\":\"docs\",\"summary\":\"Review the app documentation.\",\"assessment\":\"Check the startup instructions.\"}"}}'
	exit 0
fi
case "$prompt" in
  *'Assigned step: Implement the requested behavior'*)
    printf '%s' 'runnable app' > app-fixture
    ;;
  *'Assigned step: Independently verify'*)
    test "$3" = fixture/verifier
    test "$(cat app-fixture)" = 'runnable app'
    printf '%s\n' '{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed","metadata":{"exit":0}}}}'
    printf '%s\n' '{"type":"text","part":{"text":"OPTIMUS_VERDICT: PASS | Verified the app fixture."}}'
    ;;
  *) exit 1 ;;
esac
`)
	t.Setenv("PATH", filepath.Dir(fake)+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, diagnostics bytes.Buffer
	input := strings.NewReader("/providers fixture\n/build Create an app and document how to start it\n/exit\n")
	if err := interactive(ctx, project, store, input, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Verified the app fixture.") || !strings.Contains(diagnostics.String(), "All tasks are done.") {
		t.Fatalf("unexpected build output: %q, diagnostics: %q", out.String(), diagnostics.String())
	}
	path, err := latestTracker(project, store)
	if err != nil {
		t.Fatal(err)
	}
	state, err := readTracker(path)
	if err != nil || len(state.Steps) != 2 || state.Steps[0].ID != "implement" || state.Steps[1].ID != "verify" || state.status().Done != 2 {
		t.Fatalf("unexpected build tracker: %+v, %v", state, err)
	}
}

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

func TestInteractiveQuestionsToggleDefaultsOff(t *testing.T) {
	input := strings.NewReader("/questions\n/questions on\n/questions\n/questions off\n/exit\n")
	var out, diagnostics bytes.Buffer
	if err := interactive(context.Background(), t.TempDir(), t.TempDir(), input, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if diagnostics.Len() != 0 ||
		strings.Count(out.String(), "Follow-up questions are off for new plans.") != 2 ||
		strings.Count(out.String(), "Follow-up questions are on for new plans.") != 2 {
		t.Fatalf("unexpected toggle output: %q, diagnostics: %q", out.String(), diagnostics.String())
	}
}
