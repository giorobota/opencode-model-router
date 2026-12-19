package main

import (
	"context"
	"encoding/json"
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

func TestCompanionPlanAndRunLifecycle(t *testing.T) {
	workspace, store := t.TempDir(), t.TempDir()
	fake := fakeOpenCode(t, `test "$1" = run
test "$2" = --model
test "$4" = --format
test "$5" = json
cat > captured-prompt
if [ ! -f release ]; then
  touch started
  while [ ! -f release ]; do sleep 0.01; done
  exit 1
fi
if grep -q 'Independent verification gate' captured-prompt; then
  test "$3" = nebius/demo/balanced
  printf '%s\n' '{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed","metadata":{"exit":0}}}}'
  printf '%s\n' '{"type":"text","part":{"text":"OPTIMUS_VERDICT: PASS | test observed the fixture"}}'
  exit 0
fi
printf '%s\n' '{"type":"text","part":{"text":"PRIVATE RUNNER OUTPUT"}}'
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge := &companionBridge{
		ctx: ctx, workspace: workspace, store: store, host: "127.0.0.1:8765",
		token: "test-token", models: modelOptions{Executable: fake, Inventory: "examples/inventory.json"},
		runner: runnerSelection{Name: "opencode"}, timeout: 5 * time.Second,
		logger: log.New(io.Discard, "", 0), runErrors: make(map[string]string),
	}
	defer func() {
		cancel()
		bridge.runs.Wait()
	}()
	handler := bridge.handler()
	send := func(method, url, host, token, body string, expected int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+host+url, strings.NewReader(body))
		requestCtx, cancelRequest := context.WithCancel(req.Context())
		defer cancelRequest()
		req = req.WithContext(requestCtx)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != expected {
			t.Fatalf("%s %s: got %d, want %d. Body: %s", method, url, response.Code, expected, response.Body)
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("response is cacheable")
		}
		return response
	}
	call := func(method, url, body string, expected int) *httptest.ResponseRecorder {
		t.Helper()
		return send(method, url, bridge.host, bridge.token, body, expected)
	}
	send("GET", "/v1/plans", bridge.host, "", "", http.StatusUnauthorized)
	send("POST", "/v1/plans", bridge.host, "wrong", `{"brief":"Never saved"}`, http.StatusUnauthorized)
	send("GET", "/v1/plans?token=test-token", bridge.host, "", "", http.StatusUnauthorized)
	send("GET", "/v1/plans", "example.invalid", bridge.token, "", http.StatusBadRequest)
	call("GET", "/v1/plans", "", http.StatusOK)
	call("POST", "/v1/plans", `{"brief":" "}`, http.StatusBadRequest)
	call("POST", "/v1/plans", `{"brief":"hello","directory":"/tmp"}`, http.StatusBadRequest)
	call("POST", "/v1/plans", `{"brief":"hello"} {}`, http.StatusBadRequest)
	call("POST", "/v1/plans", `{"brief":"Build the example","implementation":true,"execution_model":"nebius/demo/economy","verification_model":"nebius/demo/economy"}`, http.StatusBadRequest)
	call("POST", "/v1/plans", `{"brief":"`+strings.Repeat("x", companionBriefLimit+1)+`"}`, http.StatusBadRequest)
	call("POST", "/v1/plans/not-a-plan/run-all", "", http.StatusNotFound)
	call("GET", "/v1/plans/%2e%2e%2foutside", "", http.StatusNotFound)

	unusableInventory := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(unusableInventory, []byte(`[{"id":"fixture/short","context_tokens":1}]`), 0600); err != nil {
		t.Fatal(err)
	}
	inventory := bridge.models.Inventory
	bridge.models.Inventory = unusableInventory
	call("POST", "/v1/plans", `{"brief":"A plan without an eligible model"}`, http.StatusInternalServerError)
	bridge.models.Inventory = inventory
	if entries, err := os.ReadDir(store); err != nil || len(entries) != 0 {
		t.Fatalf("failed plan left tracker files behind: %v, %v", entries, err)
	}

	create := func(brief string) companionPlanStatus {
		t.Helper()
		body, err := json.Marshal(map[string]string{"brief": brief})
		if err != nil {
			t.Fatal(err)
		}
		response := call("POST", "/v1/plans", string(body), http.StatusCreated)
		var result companionPlanStatus
		decodeCompanionResponse(t, response, &result)
		if result.Objective != brief || result.Status.Ready == 0 || !companionID.MatchString(result.ID) ||
			response.Header().Get("Location") != "/v1/plans/"+result.ID {
			t.Fatalf("unexpected plan: %+v", result)
		}
		info, err := os.Stat(bridge.trackerPath(result.ID))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("tracker mode = %o", info.Mode().Perm())
		}
		return result
	}
	first := create("--wrap=false Refactor the workspace $(touch injected)")
	second := create("Explain this workspace")
	var list companionPlanList
	decodeCompanionResponse(t, call("GET", "/v1/plans", "", http.StatusOK), &list)
	if list.Workspace != filepath.Base(workspace) || len(list.Plans) != 2 ||
		list.Plans[0].ID != second.ID || list.Plans[1].ID != first.ID {
		t.Fatalf("unexpected plan list: %+v", list)
	}
	url := "/v1/plans/" + first.ID
	status := func(path string) companionPlanStatus {
		t.Helper()
		var result companionPlanStatus
		response := call("GET", path, "", http.StatusOK)
		for _, private := range []string{workspace + string(filepath.Separator), store, "\"prompt\"", "PRIVATE RUNNER OUTPUT", "\"note\""} {
			if strings.Contains(response.Body.String(), private) {
				t.Fatalf("status includes private data %q: %s", private, response.Body)
			}
		}
		decodeCompanionResponse(t, response, &result)
		return result
	}

	send("POST", url+"/run-all", bridge.host, "", "", http.StatusUnauthorized)
	if state := status(url); state.ID != first.ID || state.ActivePlanID != "" || state.Status.InProgress != 0 {
		t.Fatalf("unauthorized request altered the plan: %+v", state)
	}
	call("POST", url+"/run-all", "", http.StatusAccepted)
	waitCompanion(t, func() bool {
		_, err := os.Stat(filepath.Join(workspace, "started"))
		return err == nil
	})
	active := status(url)
	if active.ActivePlanID != first.ID || active.Status.InProgress != 1 || active.Status.Done != 0 {
		t.Fatalf("expected a live batch: %+v", active)
	}
	if other := status("/v1/plans/" + second.ID); other.ActivePlanID != first.ID || other.Status.InProgress != 0 {
		t.Fatalf("unexpected status for the other plan: %+v", other)
	}
	call("POST", url+"/run-all", "", http.StatusConflict)
	call("POST", "/v1/plans/"+second.ID+"/run-all", "", http.StatusConflict)
	captured, err := os.ReadFile(filepath.Join(workspace, "captured-prompt"))
	if err != nil || !strings.Contains(string(captured), first.Objective) {
		t.Fatalf("runner did not receive the literal brief over stdin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "injected")); !os.IsNotExist(err) {
		t.Fatalf("unexpected shell expansion: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitCompanion(t, func() bool { return status(url).ActivePlanID == "" })
	failure := status(url)
	if failure.Status.Failed != 1 || failure.RunError == "" || failure.Status.Pending == 0 {
		t.Fatalf("failed run did not preserve remaining work: %+v", failure)
	}

	call("POST", url+"/run-all", "", http.StatusAccepted)
	waitCompanion(t, func() bool { return status(url).ActivePlanID == "" })
	finished := status(url)
	if finished.Status.Done != len(finished.Status.Steps) || finished.RunError != "" {
		t.Fatalf("retry did not finish the plan: %+v", finished)
	}
	for _, step := range finished.Status.Steps {
		attempt := 1
		if step.ID == active.Status.Steps[0].ID {
			attempt = 2
		}
		if step.Attempt != attempt {
			t.Fatalf("task %s took %d attempts, wanted %d", step.ID, step.Attempt, attempt)
		}
	}
	call("POST", url+"/run-all", "", http.StatusConflict)
}

func TestCompanionDoesNotReadOtherWorkspacesOrSymlinks(t *testing.T) {
	bridge := &companionBridge{workspace: t.TempDir(), store: t.TempDir()}
	foreign := t.TempDir()
	id := "20261218T000000.000000000Z-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	path := bridge.trackerPath(id)
	plan := taskPlan{Steps: []planStep{{ID: "work", Wave: 1, Prompt: "test"}}}
	if err := createTracker(context.Background(), path, foreign, nil, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.readPlan(id); !os.IsNotExist(err) {
		t.Fatalf("read tracker for foreign workspace: %v", err)
	}
	otherPath := filepath.Join(foreign, "plan.json")
	if err := createTracker(context.Background(), otherPath, bridge.workspace, nil, plan); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherPath, path); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.readPlan(id); !os.IsNotExist(err) {
		t.Fatalf("read symlinked tracker: %v", err)
	}
}

func decodeCompanionResponse(t *testing.T, response *httptest.ResponseRecorder, value any) {
	t.Helper()
	if err := json.Unmarshal(response.Body.Bytes(), value); err != nil {
		t.Fatal(err)
	}
}

func waitCompanion(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the companion batch")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
