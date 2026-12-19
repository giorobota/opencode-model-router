package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompanionHistoryIncludesTerminalAndAppTasksForWorkspace(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bridge := &companionBridge{
		workspace: workspace, store: t.TempDir(), terminal: t.TempDir(),
		host: "127.0.0.1:8765", token: "test-token", logger: log.New(io.Discard, "", 0),
	}
	ctx := context.Background()
	create := func(path, directory, objective string, executed bool) {
		t.Helper()
		plan := taskPlan{Objective: objective, Steps: []planStep{{ID: "review", Wave: 1, Task: "Review", Prompt: "private wrapped text"}}}
		if err := createTracker(ctx, path, directory, nil, plan); err != nil {
			t.Fatal(err)
		}
		if executed {
			if err := changeTracker(ctx, path, func(t *tracker) error {
				step := &t.Steps[0]
				if err := startTracked(t, step); err != nil {
					return err
				}
				return finishTracked(step, done, "private runner note")
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	create(filepath.Join(bridge.store, "plan-app.json"), workspace, "App plan", false)
	create(filepath.Join(bridge.terminal, "plan-terminal.json"), workspace, "Terminal plan", true)
	create(filepath.Join(workspace, defaultTracker), workspace, "Default tracker", true)
	create(filepath.Join(bridge.terminal, "plan-foreign.json"), t.TempDir(), "Foreign workspace", true)

	handler := bridge.handler()
	req := httptest.NewRequest(http.MethodGet, "http://"+bridge.host+"/v1/history", nil)
	noAuth := httptest.NewRecorder()
	handler.ServeHTTP(noAuth, req)
	if noAuth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", noAuth.Code)
	}
	req.Header.Set("Authorization", "Bearer "+bridge.token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body)
	}
	for _, private := range []string{"private wrapped text", "private runner note", "Foreign workspace", workspace} {
		if strings.Contains(response.Body.String(), private) {
			t.Fatalf("history exposed %q", private)
		}
	}
	var entries []companionHistoryEntry
	decodeCompanionResponse(t, response, &entries)
	if len(entries) != 3 {
		t.Fatalf("history contains %d plans: %+v", len(entries), entries)
	}
	var app, executed int
	for _, entry := range entries {
		if entry.Source == "app" && entry.Objective == "App plan" {
			app++
		}
		if entry.Source == "terminal" && entry.Status.Steps[0].Attempt == 1 &&
			entry.Status.Steps[0].FinishedAt != nil && time.Since(*entry.Status.Steps[0].FinishedAt) < time.Minute {
			executed++
		}
	}
	if app != 1 || executed != 2 {
		t.Fatalf("missing app or terminal execution history: %+v", entries)
	}
}

func TestCompanionHistoryKeepsSameNamedWorkspacesSeparate(t *testing.T) {
	makeWorkspace := func(objective string, executed bool) *companionBridge {
		t.Helper()
		folder := filepath.Join(t.TempDir(), "Project")
		if err := os.Mkdir(folder, 0700); err != nil {
			t.Fatal(err)
		}
		workspace, err := filepath.EvalSymlinks(folder)
		if err != nil {
			t.Fatal(err)
		}
		bridge := &companionBridge{
			workspace: workspace, store: t.TempDir(), terminal: t.TempDir(),
			host: "127.0.0.1:8765", token: "test-token", logger: log.New(io.Discard, "", 0),
		}
		ctx := context.Background()
		appPath := bridge.trackerPath("20261219T000000.000000000Z-00000000000000000000000000000000")
		for _, path := range []string{appPath, filepath.Join(bridge.terminal, "plan-terminal.json")} {
			plan := taskPlan{Objective: objective, Steps: []planStep{{ID: "review", Wave: 1, Task: "Review"}}}
			if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
				t.Fatal(err)
			}
		}
		if executed {
			if err := changeTracker(ctx, appPath, func(state *tracker) error {
				step := &state.Steps[0]
				if err := startTracked(state, step); err != nil {
					return err
				}
				return finishTracked(step, done, "")
			}); err != nil {
				t.Fatal(err)
			}
		}
		return bridge
	}
	north := makeWorkspace("North project", true)
	south := makeWorkspace("South project", false)
	checkHistory := func(bridge *companionBridge, objective string, executionCount int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://"+bridge.host+"/v1/history", nil)
		req.Header.Set("Authorization", "Bearer "+bridge.token)
		response := httptest.NewRecorder()
		bridge.handler().ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body)
		}
		var entries []companionHistoryEntry
		decodeCompanionResponse(t, response, &entries)
		if len(entries) != 2 {
			t.Fatalf("expected two %s plans, got %+v", objective, entries)
		}
		var executions int
		for _, entry := range entries {
			if entry.Objective != objective {
				t.Fatalf("%s history included %q", objective, entry.Objective)
			}
			for _, step := range entry.Status.Steps {
				if step.Attempt > 0 || step.State != pending {
					executions++
				}
			}
		}
		if executions != executionCount {
			t.Fatalf("%s history shows %d executed tasks, want %d", objective, executions, executionCount)
		}
	}
	checkHistory(north, "North project", 1)
	checkHistory(south, "South project", 0)
	checkHistory(north, "North project", 1)
}

func TestHistoryRunUsesTheSelectedTaskModel(t *testing.T) {
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := fakeOpenCode(t, `test "$3" = nebius/demo/balanced
cat >/dev/null
printf '%s\n' '{"type":"text","part":{"text":"Executed using the new model"}}'
`)
	bridge := &companionBridge{
		ctx: ctx, workspace: workspace, store: t.TempDir(), terminal: t.TempDir(),
		host: "127.0.0.1:8765", token: "test-token", logger: log.New(io.Discard, "", 0),
		models: modelOptions{Inventory: "examples/inventory.json", Executable: fake},
		runner: runnerSelection{Name: "opencode"}, timeout: 5 * time.Second, runErrors: make(map[string]string),
	}
	path := filepath.Join(bridge.terminal, "plan-terminal.json")
	plan := taskPlan{Steps: []planStep{{
		ID: "review", Wave: 1, Task: "Review", Prompt: "Review the fixture",
		Route: decision{Model: &candidate{Model: "nebius/demo/economy"}},
	}}}
	if err := createTracker(ctx, path, workspace, nil, plan); err != nil {
		t.Fatal(err)
	}
	handler := bridge.handler()
	send := func(method, endpoint, body string, expected int) {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+bridge.host+endpoint, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bridge.token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != expected {
			t.Fatalf("%s %s: got %d, want %d (%s)", method, endpoint, response.Code, expected, response.Body)
		}
	}
	endpoint := "/v1/history/" + historyPlanID(path, "terminal")
	modelPath := endpoint + "/tasks/review/model"
	send(http.MethodGet, "/v1/models", "", http.StatusOK)
	send(http.MethodPatch, modelPath, `{"model":"unknown/fictional"}`, http.StatusBadRequest)
	send(http.MethodPatch, modelPath, `{"model":"nebius/demo/balanced"}`, http.StatusOK)
	send(http.MethodPost, endpoint+"/run-all", "", http.StatusAccepted)
	bridge.runs.Wait()
	state, err := readTracker(path)
	if err != nil || state.Steps[0].State != done || state.Steps[0].Model != "nebius/demo/balanced" {
		t.Fatalf("execution did not use the overridden model: %+v, %v", state, err)
	}
	outReq := httptest.NewRequest(http.MethodGet, "http://"+bridge.host+"/v1/output", nil)
	outReq.Header.Set("Authorization", "Bearer "+bridge.token)
	outResponse := httptest.NewRecorder()
	handler.ServeHTTP(outResponse, outReq)
	var output companionOutputSnapshot
	decodeCompanionResponse(t, outResponse, &output)
	if outResponse.Code != http.StatusOK || output.Active || output.PlanID != historyPlanID(path, "terminal") ||
		!strings.Contains(output.Text, "Executed using the new model") {
		t.Fatalf("output did not retain the finished run: %+v", output)
	}
	send(http.MethodPatch, modelPath, `{"model":"nebius/demo/economy"}`, http.StatusConflict)
	send(http.MethodPost, endpoint+"/run-all", "", http.StatusConflict)
}

func TestCompanionOutputRetainsTheTail(t *testing.T) {
	var output companionOutput
	first := strings.Repeat("x", companionOutputLimit+100)
	if n, err := output.Write([]byte(first)); err != nil || n != len(first) {
		t.Fatalf("write = %d, %v", n, err)
	}
	tail := "\nlast complete line\n"
	if n, err := output.Write([]byte(tail)); err != nil || n != len(tail) {
		t.Fatalf("write = %d, %v", n, err)
	}
	if len(output.data) != companionOutputLimit || !strings.HasSuffix(string(output.data), tail) {
		t.Fatal("output failed to keep the most recent data within its limit")
	}
}
