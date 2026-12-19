package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pricedModel(id string, input, output float64) model {
	return model{ID: "nebius/test/" + id, Context: 100000, MaxOutput: 10000, Tools: true,
		Prices: prices{Input: &input, Output: &output}, Source: "test"}
}

func TestChoosePoliciesAndCapabilityFilters(t *testing.T) {
	cheap := pricedModel("cheap", 0.1, 0.2)
	balanced := pricedModel("balanced", 0.3, 0.4)
	advanced := pricedModel("advanced", 0.9, 1.8)
	noTools := pricedModel("no-tools", 0.01, 0.02)
	noTools.Tools = false
	short := pricedModel("short", 0.01, 0.02)
	short.Context = 2000
	unknown := pricedModel("unpriced", 0.01, 0.02)
	unknown.Prices.Output = nil
	models := []model{noTools, short, unknown, cheap, balanced, advanced}
	task := request{Category: "code", Input: 2000, Output: 100, Steps: 3, Tools: true}
	card := scorecard{Source: "live", Scores: []score{
		{cheap.ID, "code", 1, 3},
		{balanced.ID, "code", 3, 4},
		{advanced.ID, "code", 4, 4},
	}}
	for _, tc := range []struct {
		name string
		card scorecard
		cap  float64
		want string
	}{
		{"economy", card, 0, balanced.ID},
		{"quality", card, 0, advanced.ID},
		{"quality", card, estimate(balanced, task), balanced.ID},
		{"economy", scorecard{}, 0, cheap.ID},
	} {
		t.Run(fmt.Sprintf("%s-%s-%g", tc.name, tc.want, tc.cap), func(t *testing.T) {
			result, err := choose(models, tc.card, task, policy{tc.name, tc.cap, 2.0 / 3, 3})
			if err != nil || result.Model.Model != tc.want {
				t.Fatalf("choose: selected %+v, error %v", result.Model, err)
			}
			if len(result.Excluded) < 3 {
				t.Fatalf("missing capability exclusions: %+v", result.Excluded)
			}
		})
	}
	result, err := choose(models, scorecard{}, task, policy{"quality", 0, 0.5, 3})
	if err == nil || result.Model != nil {
		t.Fatalf("quality used an unscored model: %+v", result)
	}
}

func TestCatalogPreservesZeroPricesAndIgnoresDeprecatedModels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"status":"active","flavors":[
		{"model_id":"test/free","input_price_per_million_tokens":0,"output_price_per_million_tokens":0},
		{"model_id":"test/unknown","input_price_per_million_tokens":0},
		{"model_id":"test/old","deprecated":true,"input_price_per_million_tokens":1,"output_price_per_million_tokens":2}
		]}]`)
	}))
	defer server.Close()
	got, err := fetchCatalog(context.Background(), server.URL, server.Client())
	if err != nil || len(got.Models) != 1 || !got.Models["test/free"].valid() || *got.Models["test/free"].Output != 0 {
		t.Fatalf("unexpected catalog: %+v, error %v", got, err)
	}
}

func TestParseInventorySkipsModelsWithoutOutputAndIncludesLastModel(t *testing.T) {
	data := []byte(`nebius/test/first
{
  "api": {"id":"test/first"},
  "limit":{"context":1000,"output":100},
  "capabilities":{"toolcall":true},
  "cost":{"input":0.2,"output":0.4}
}
nebius/test/embedding
{
  "limit":{"context":1000,"output":0},
  "cost":{"input":0.1,"output":0}
}
nebius/test/last
{
  "api": {"id":"test/last"},
  "limit":{"context":2000},
  "capabilities":{"input":{"image":true}},
  "cost":{"input":0.1,"output":0.2}
}
`)
	models, err := parseInventory(data)
	if err != nil || len(models) != 2 || !models[0].Tools || !models[1].Image || models[1].ID != "nebius/test/last" {
		t.Fatalf("inventory: %+v, error %v", models, err)
	}
}

func TestSessionHistoryUsesLastStepAndFlagsImages(t *testing.T) {
	data := []byte(`{"messages":[
        {"info":{"tokens":{"input":10,"cache":{"read":400}}}},
        {"parts":[{"type":"file","mime":"image/png"}]},
        {"info":{"tokens":{"input":20}}, "parts":[
          {"type":"step-finish","tokens":{"input":5,"output":20,"cache":{"read":800}}},
          {"type":"step-finish","tokens":{"input":30,"output":15,"cache":{"read":1000}}}
        ]}
    ]}`)
	tokens, images, err := readSessionUsage(data)
	if err != nil || tokens != 1045 || !images {
		t.Fatalf("history: %d tokens, images %t, error %v", tokens, images, err)
	}
}

func fakeOpenCode(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunContinuesSessionWithSelectedModel(t *testing.T) {
	fake := fakeOpenCode(t, `if [ "$1" = export ]; then
  test "$2" = ses_demo
  test "$3" = --sanitize
  printf '%s\n' '{"messages":[{"info":{"tokens":{"input":50000}}}]}'
  exit
fi
test "$1" = run
test "$2" = --model
test "$3" = nebius/demo/balanced
test "$4" = --session
test "$5" = ses_demo
test "$(cat)" = '--a literal prompt'
printf '%s\n' resumed
`)
	var out, diagnostics bytes.Buffer
	err := dispatch(context.Background(), []string{"run", "--wrap=false", "--inventory", "examples/inventory.json",
		"--opencode", fake, "--session", "ses_demo", "--steps", "1", "--", "--a literal prompt"},
		strings.NewReader(""), &out, &diagnostics)
	if err != nil || out.String() != "resumed\n" || !strings.Contains(diagnostics.String(), "insufficient estimated context window") {
		t.Fatalf("run: %v, stdout %q, diagnostics %q", err, out.String(), diagnostics.String())
	}
}

func TestLiveBenchmarkChecksAnIsolatedFixtureUsingFakeOpenCode(t *testing.T) {
	fake := fakeOpenCode(t, `test "$1" = run
test "$4" = --pure
test "$5" = --format
test "$6" = json
test "$(cat)" = 'Change the fixture.'
test -f math.go
printf '\nfunc Cube(n int) int { return n*n*n }\n' >> math.go
printf '%s\n' '{"type":"text","part":{"text":"Fixture updated."}}'
printf '%s\n' '{"type":"step_finish","part":{"cost":0.001,"tokens":{"input":100,"output":40}}}'
`)
	job := evalJob{Task: evalCase{ID: "cube", Prompt: "Change the fixture.", Workspace: "testdata/fixture",
		Checks: []check{{Path: "math.go", Contains: "func Cube"}}}, Model: pricedModel("cheap", 0.1, 0.2)}
	result := runEvalJob(context.Background(), job, evalOptions{fake, "examples", 3 * time.Second, 1})
	if !result.Passed || result.USD == nil || *result.USD != 0.001 || result.Usage.Input != 100 {
		t.Fatalf("benchmark result: %+v", result)
	}
	original, err := os.ReadFile("examples/testdata/fixture/math.go")
	if err != nil || bytes.Contains(original, []byte("func Cube")) {
		t.Fatalf("benchmark modified its input fixture: %v", err)
	}
}

func TestReplayKeepsHoldoutOutOfScores(t *testing.T) {
	var output, diagnostics bytes.Buffer
	dir := t.TempDir()
	scores := filepath.Join(dir, "scores.json")
	err := dispatch(context.Background(), []string{"eval", "--suite", "examples/suite.json", "--inventory", "examples/inventory.json",
		"--replay", "examples/replay.json", "--scores-out", scores, "--json"}, strings.NewReader(""), &output, &diagnostics)
	if err != nil {
		t.Fatal(err, diagnostics.String())
	}
	var report evalReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Runs) != 36 || len(report.Scores.Scores) != 9 || report.Scores.Source != "replay" {
		t.Fatalf("unexpected replay report: %+v", report)
	}
	for _, s := range report.Scores.Scores {
		if s.Attempts != 3 {
			t.Fatalf("holdout leaked into training score: %+v", s)
		}
	}
	if report.Policies[0].Passed != 3 || report.Policies[2].Passed != 1 {
		t.Fatalf("unexpected benchmark outcomes: %+v", report.Policies)
	}
	if _, err := loadScores(scores); err != nil {
		t.Fatal(err)
	}
}

func TestProjectWrapIncludesScopedInstructionsAndActiveADRs(t *testing.T) {
	root := t.TempDir()
	fixtures := map[string]string{
		"AGENTS.md":                      "Use the root test suite.",
		"README.md":                      "Storefront overview.",
		"engine/AGENTS.md":               "Engine owns writes.",
		"engine/docs/adr/001-storage.md": "## Status\n\nAccepted\n\nKeep storage in the engine.",
		"engine/docs/adr/002-old.md":     "**Status:** Superseded\n\nUse a shared store.",
		"engine/docs/api.md":             "Use the stable API.",
		"engine/checkout.go":             "package engine",
	}
	for name, content := range fixtures {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}

	project, err := loadProjectContext(root, "Refactor engine/checkout.go using engine/docs/api.md", projectOptions{Wrap: true, MaxDocs: 800})
	if err != nil {
		t.Fatal(err)
	}
	wrapped := project.prompt("Preserve checkout behavior.")
	for _, text := range []string{"Preserve checkout behavior.", "Use the root test suite.", "Engine owns writes.", "Keep storage in the engine.", "Use the stable API."} {
		if !strings.Contains(wrapped, text) {
			t.Fatalf("wrapped prompt missing %q: %s", text, wrapped)
		}
	}
	if strings.Contains(wrapped, "Use a shared store.") {
		t.Fatal("superseded ADR included as active guidance")
	}
	if _, err := loadProjectContext(root, "Refactor", projectOptions{Wrap: true, MaxDocs: 800, Docs: stringsFlag{"../outside.md"}}); err == nil {
		t.Fatal("accepted a document outside the project")
	}
}

func TestPlanSuggestsParallelReadOnlyWorkAndPreservesDependencies(t *testing.T) {
	prompt := "Refactor checkout:\n- Update the catalog mapping\n- Add tests for checkout"
	project := projectContext{Enabled: true}
	cheap := pricedModel("cheap", 0.1, 0.2)
	premium := pricedModel("premium", 0.9, 1.8)
	card := scorecard{Source: "live", Scores: []score{
		{cheap.ID, "docs", 3, 3},
		{cheap.ID, "code", 1, 3},
		{premium.ID, "docs", 3, 3},
		{premium.ID, "code", 3, 3},
	}}
	result := buildPlan(prompt, project, []model{cheap, premium}, card,
		request{Category: "refactor", Input: 1024, Output: 512, Tools: true},
		policy{"economy", 0, 2.0 / 3, 3}, 0, true)
	if len(result.Steps) != 5 || result.Steps[0].Wave != result.Steps[1].Wave || !result.Steps[0].ReadOnly || !result.Steps[1].ReadOnly {
		t.Fatalf("incorrect parallel plan: %+v", result)
	}
	implement := result.Steps[2]
	if len(implement.DependsOn) != 2 || implement.Route.Model == nil || implement.Route.Model.Model != premium.ID {
		t.Fatalf("incorrect implementation step: %+v", implement)
	}
	if result.Steps[0].Route.Model == nil || result.Steps[0].Route.Model.Model != cheap.ID {
		t.Fatalf("documentation step selected the wrong model: %+v", result.Steps[0])
	}
	if !strings.Contains(implement.Prompt, "Update the catalog mapping") ||
		!strings.Contains(implement.Prompt, "inspect-decisions, inspect-code") ||
		!strings.Contains(implement.Prompt, "accepted architecture decisions") {
		t.Fatalf("missing task or project context: %s", implement.Prompt)
	}
}

func TestRunSendsWrappedProjectContext(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Always preserve checkout contracts."), 0600); err != nil {
		t.Fatal(err)
	}
	fake := fakeOpenCode(t, `payload="$(cat)"
printf '%s' "$payload" | grep -q 'Always preserve checkout contracts.'
printf '%s' "$payload" | grep -q 'Add a checkout unit test'
printf '%s\n' routed
`)
	var out, diagnostics bytes.Buffer
	err := dispatch(context.Background(), []string{"run", "--inventory", "examples/inventory.json",
		"--dir", root, "--opencode", fake, "Add a checkout unit test"}, strings.NewReader(""), &out, &diagnostics)
	if err != nil || out.String() != "routed\n" {
		t.Fatalf("wrapped run: %v, stdout %q, diagnostics %q", err, out.String(), diagnostics.String())
	}
	if strings.Contains(diagnostics.String(), "Always preserve checkout contracts.") {
		t.Fatal("project content leaked into the default routing diagnostics")
	}
}
