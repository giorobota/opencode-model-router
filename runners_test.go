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

func TestOpenCodeProviderSelectionPreservesDistinctPricing(t *testing.T) {
	fake := fakeOpenCode(t, `test "$1" = models
test "$2" = --verbose
cat <<'MODELS'
nebius/vendor/same
{"api":{"id":"vendor/same"},"limit":{"context":64000},"capabilities":{"toolcall":true},"cost":{"input":1,"output":2}}
openai/vendor/same
{"api":{"id":"vendor/same"},"limit":{"context":64000},"capabilities":{"toolcall":true},"cost":{"input":3,"output":4}}
opencode/excluded
{"limit":{"context":64000},"cost":{"input":0,"output":0}}
MODELS
`)
	catalogPath := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalogPath, []byte(`{"fetched_at":"2026-12-18T00:00:00Z","models":{"vendor/same":{"input_usd_per_million":0.3,"output_usd_per_million":0.8}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	models, err := loadModels(context.Background(), modelOptions{
		Executable: fake, Providers: "nebius,openai,anthropic", Catalog: catalogPath,
	}, &diagnostics)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || *models[0].Prices.Input != 0.3 || *models[1].Prices.Input != 3 ||
		!strings.Contains(diagnostics.String(), "No models available from anthropic") {
		t.Fatalf("models = %+v; diagnostics = %s", models, diagnostics.String())
	}
}

func TestCodexRunnerUsesConfiguredModelAndTrackedContext(t *testing.T) {
	fake := fakeOpenCode(t, `test "$1" = exec
test "$2" = --sandbox
test "$3" = read-only
test "$4" = --skip-git-repo-check
test "$5" = --model
test "$6" = test-codex
test "$7" = -
prompt="$(cat)"
printf '%s' "$prompt" | grep -q 'Review the checkout flow'
printf '%s' "$prompt" | grep -q 'The API contract must stay stable.'
printf '%s\n' 'Codex finished.'
`)
	dir := filepath.Dir(fake)
	if err := os.Rename(fake, filepath.Join(dir, "codex")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := filepath.Join(t.TempDir(), "plan.json")
	plan := taskPlan{
		Steps:     []planStep{{ID: "review", Wave: 1, Task: "Review", Prompt: "Review the checkout flow", ReadOnly: true}},
		Questions: []planQuestion{{ID: "compatibility", Ask: "What must remain compatible?", Answer: "The API contract must stay stable."}},
	}
	ctx := context.Background()
	if err := createTracker(ctx, path, dir, nil, plan); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runTaskWith(ctx, path, "review", "", 2*time.Second, false, &output, io.Discard, runnerSelection{"codex", "test-codex"}); err != nil {
		t.Fatal(err)
	}
	state, err := readTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Steps[0].State != done || state.Steps[0].Runner != "codex/test-codex" ||
		strings.TrimSpace(output.String()) != "Codex finished." {
		t.Fatalf("state = %+v; output = %q", state.Steps[0], output.String())
	}
}

func TestClaudeRunnerBuildsReadOnlyModelCommand(t *testing.T) {
	fake := fakeOpenCode(t, `exit 0`)
	dir := filepath.Dir(fake)
	if err := os.Rename(fake, filepath.Join(dir, "claude")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	command, err := prepareClaude(context.Background(), runnerRequest{
		Directory: dir, Model: "sonnet", Prompt: "Inspect docs.", ReadOnly: true, JSON: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "--print --permission-mode plan --model sonnet --output-format stream-json --verbose"
	if got := strings.Join(command.Command.Args[1:], " "); got != want {
		t.Fatalf("Claude arguments = %q, want %q", got, want)
	}
}

func TestHandoffExportsObjectiveDependenciesAndReferences(t *testing.T) {
	root := t.TempDir()
	tracked := filepath.Join(root, "plan.json")
	result := filepath.Join(root, "handoff.md")
	plan := taskPlan{
		Objective: "Refactor checkout.",
		Project:   &projectInfo{Included: []string{"AGENTS.md", "docs/adr/001.md"}},
		Steps: []planStep{
			{ID: "inspect", Wave: 1, Task: "Inspect checkout."},
			{ID: "implement", Wave: 2, DependsOn: []string{"inspect"}, Task: "Change pricing.", Deliver: "Report tests.", Prompt: "Embedded private document."},
		},
	}
	ctx := context.Background()
	if err := createTracker(ctx, tracked, root, nil, plan); err != nil {
		t.Fatal(err)
	}
	if err := changeTracker(ctx, tracked, func(state *tracker) error {
		step := state.step("inspect")
		if err := startTracked(state, step); err != nil {
			return err
		}
		return finishTracked(step, done, "Preserve tax rounding.")
	}); err != nil {
		t.Fatal(err)
	}
	args := []string{"--track", tracked, "--out", result, "implement"}
	if err := handoffCommand(args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Refactor checkout.", "Change pricing.", "Report tests.", "docs/adr/001.md", "Preserve tax rounding."} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("handoff missing %q: %s", want, data)
		}
	}
	if strings.Contains(string(data), "Embedded private document.") {
		t.Fatal("brief included the full saved prompt without an explicit request")
	}
	if err := handoffCommand(args, io.Discard, io.Discard); err == nil {
		t.Fatal("existing handoff was overwritten")
	}
}
