package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const companionBriefLimit = 64 << 10
const companionPlanTime = "20060102T150405.000000000Z"
const defaultRecoveryModel = "nebius/openai/gpt-oss-120b"

var companionID = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}\.[0-9]{9}Z-[a-f0-9]{32}$`)

type companionBridge struct {
	ctx           context.Context
	workspace     string
	store         string
	terminal      string
	token         string
	host          string
	models        modelOptions
	timeout       time.Duration
	runner        runnerSelection
	recoveryModel string
	logger        *log.Logger

	mu           sync.Mutex
	activePlanID string
	runErrors    map[string]string
	output       *companionOutput
	runs         sync.WaitGroup
}

type companionPlanSummary struct {
	ID        string `json:"id"`
	Objective string `json:"objective"`
}

type companionPlanList struct {
	Workspace    string                 `json:"workspace"`
	ActivePlanID string                 `json:"active_plan_id,omitempty"`
	Plans        []companionPlanSummary `json:"plans"`
}

type companionPlanStatus struct {
	companionPlanSummary
	ActivePlanID string        `json:"active_plan_id,omitempty"`
	RunError     string        `json:"run_error,omitempty"`
	Status       trackerStatus `json:"status"`
}

func serveCommand(ctx context.Context, args []string, input io.Reader, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var models modelOptions
	var runner runnerSelection
	addModelFlags(flags, &models)
	port := flags.Int("port", 8765, "IPv4 loopback port (0 chooses an available port)")
	closeWithInput := flags.Bool("close-with-stdin", false, "stop the bridge when stdin closes")
	recoveryModel := flags.String("recovery-model", defaultRecoveryModel, "OpenCode model for one automatic retry per failed task (off disables recovery)")
	timeout := flags.Duration("timeout", 10*time.Minute, "timeout per planning request or task")
	flags.StringVar(&runner.Name, "via", "opencode", "task runner: opencode, codex, or claude")
	flags.StringVar(&runner.Model, "native-model", "", "model override for a native Codex or Claude Code run")
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: opencode-router serve [flags]")
		fmt.Fprintln(diagnostics, "Serve one workspace on 127.0.0.1 for OptimusAI.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *port < 0 || *port > 65535 || *timeout <= 0 {
		return errors.New("serve takes flags only, with a valid port and a positive timeout")
	}
	if _, err := runner.adapter(); err != nil {
		return err
	}
	if *recoveryModel == "off" {
		*recoveryModel = ""
	}
	if *recoveryModel != "" && !validModelID(*recoveryModel) {
		return errors.New("recovery-model must be an OpenCode model ID or off")
	}
	workspace, err := filepath.Abs(models.Directory)
	if err != nil {
		return err
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return err
	}
	info, err := os.Stat(workspace)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("--dir must name a project directory")
	}
	models.Directory = workspace

	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	key := sha256.Sum256([]byte(workspace))
	store := filepath.Join(config, "opencode-router", "companion", fmt.Sprintf("%x", key))
	if err := os.MkdirAll(store, 0700); err != nil {
		return err
	}
	info, err = os.Lstat(store)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("companion storage must be a private directory with mode 0700")
	}

	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	bridge := &companionBridge{
		workspace: workspace, store: store, token: hex.EncodeToString(secret[:]),
		terminal: filepath.Join(config, "opencode-router", "projects", fmt.Sprintf("%x", key)),
		models:   models, runner: runner, timeout: *timeout, logger: log.New(diagnostics, "companion: ", 0),
		runErrors:     make(map[string]string),
		recoveryModel: *recoveryModel,
	}
	// Keep the workspace reserved across bridge processes, even on different ports.
	return withCompanionReservation(ctx, store, func() error {
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
		if err != nil {
			return err
		}
		defer listener.Close()
		serveCtx := ctx
		if *closeWithInput {
			var cancel context.CancelFunc
			serveCtx, cancel = context.WithCancel(ctx)
			defer cancel()
			go func() {
				_, _ = io.Copy(io.Discard, input)
				cancel()
			}()
		}
		return bridge.serve(serveCtx, listener, output)
	})
}

func (bridge *companionBridge) serve(ctx context.Context, listener net.Listener, output io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bridge.ctx = ctx
	bridge.host = listener.Addr().String()
	if _, err := fmt.Fprintf(output, "OptimusAI bridge: http://%s\nAccess token: %s\n", bridge.host, bridge.token); err != nil {
		return err
	}
	server := &http.Server{
		Handler:           bridge.handler(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          bridge.logger,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	var serveErr error
	select {
	case serveErr = <-served:
	case <-ctx.Done():
	}
	cancel()
	shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	shutdownErr := server.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		_ = server.Close()
	}
	// Synchronize with any handler that passed its cancellation check before cancel.
	bridge.mu.Lock()
	bridge.mu.Unlock()
	bridge.runs.Wait()
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr)
}

func (bridge *companionBridge) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/plans", bridge.listPlans)
	mux.HandleFunc("POST /v1/plans", bridge.createPlan)
	mux.HandleFunc("GET /v1/plans/{id}", bridge.planStatus)
	mux.HandleFunc("POST /v1/plans/{id}/run-all", bridge.startRun)
	mux.HandleFunc("GET /v1/history", bridge.history)
	mux.HandleFunc("GET /v1/output", bridge.latestOutput)
	mux.HandleFunc("POST /v1/history/{id}/run-all", bridge.startHistoryRun)
	mux.HandleFunc("GET /v1/models", bridge.listTaskModels)
	mux.HandleFunc("PATCH /v1/history/{id}/tasks/{task}/model", bridge.chooseTaskModel)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Host != bridge.host {
			companionError(w, http.StatusBadRequest, "Use the bridge loopback URL")
			return
		}
		authorization := r.Header.Values("Authorization")
		if len(authorization) != 1 || subtle.ConstantTimeCompare([]byte(authorization[0]), []byte("Bearer "+bridge.token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			companionError(w, http.StatusUnauthorized, "A valid bridge access token is required")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func companionJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = writeJSON(w, value)
}

func companionError(w http.ResponseWriter, code int, message string) {
	companionJSON(w, code, map[string]string{"error": message})
}

func (bridge *companionBridge) trackerPath(id string) string {
	return filepath.Join(bridge.store, "plan-"+id+".json")
}

func (bridge *companionBridge) readPlan(id string) (tracker, error) {
	if !companionID.MatchString(id) {
		return tracker{}, os.ErrNotExist
	}
	path := bridge.trackerPath(id)
	info, err := os.Lstat(path)
	if err != nil {
		return tracker{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return tracker{}, os.ErrNotExist
	}
	state, err := readTracker(path)
	if err != nil {
		return tracker{}, err
	}
	if state.Directory != bridge.workspace {
		return tracker{}, os.ErrNotExist
	}
	return state, nil
}

func (bridge *companionBridge) listPlans(w http.ResponseWriter, _ *http.Request) {
	entries, err := os.ReadDir(bridge.store)
	if err != nil {
		bridge.logger.Print(err)
		companionError(w, http.StatusInternalServerError, "Could not list plans")
		return
	}
	bridge.mu.Lock()
	active := bridge.activePlanID
	bridge.mu.Unlock()
	result := companionPlanList{Workspace: filepath.Base(bridge.workspace), ActivePlanID: active, Plans: []companionPlanSummary{}}
	slices.Reverse(entries)
	for _, entry := range entries {
		id, hasPrefix := strings.CutPrefix(entry.Name(), "plan-")
		id, hasSuffix := strings.CutSuffix(id, ".json")
		if !hasPrefix || !hasSuffix {
			continue
		}
		state, err := bridge.readPlan(id)
		if err == nil {
			result.Plans = append(result.Plans, companionPlanSummary{ID: id, Objective: state.Objective})
		} else if !errors.Is(err, os.ErrNotExist) {
			bridge.logger.Print(err)
		}
	}
	companionJSON(w, http.StatusOK, result)
}

func (bridge *companionBridge) createPlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Brief               string              `json:"brief"`
		Implementation      bool                `json:"implementation"`
		ExecutionPreference executionPreference `json:"execution_preference"`
		roleModels
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 6*companionBriefLimit+1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || decoder.Decode(new(any)) != io.EOF {
		companionError(w, http.StatusBadRequest, "Send one JSON object with a brief and optional planning settings")
		return
	}
	if strings.TrimSpace(request.Brief) == "" || len(request.Brief) > companionBriefLimit {
		companionError(w, http.StatusBadRequest, "The brief must contain text and be at most 64 KiB")
		return
	}
	if request.ExecutionPreference != "" && !request.ExecutionPreference.valid() {
		companionError(w, http.StatusBadRequest, "Choose economy, balanced, or performance for task execution")
		return
	}
	for _, id := range []string{request.Planning, request.Execution, request.Verification} {
		if !validRoleModel(id) {
			companionError(w, http.StatusBadRequest, "Choose an OpenCode model, Codex, or Claude for each role")
			return
		}
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		bridge.logger.Print(err)
		companionError(w, http.StatusInternalServerError, "Could not create plan")
		return
	}
	id := time.Now().UTC().Format(companionPlanTime) + "-" + hex.EncodeToString(suffix[:])
	path := bridge.trackerPath(id)
	staged := path + ".staging"
	defer os.Remove(staged)
	options := bridge.models
	args := []string{"--dir", bridge.workspace, "--track", staged,
		"--opencode", options.Executable, "--providers", options.Providers, "--inventory", options.Inventory,
		"--catalog", options.Catalog, "--refresh=" + strconv.FormatBool(options.Refresh),
		"--timeout", bridge.timeout.String(), "--prompt-file", "-"}
	if request.Implementation {
		args = append(args, "--implementation")
	}
	if request.ExecutionPreference != "" {
		args = append(args, "--execution-preference", string(request.ExecutionPreference))
	}
	args = append(args, "--planning-model", request.Planning, "--execution-model", request.Execution, "--verification-model", request.Verification)
	if err := routeCommand(r.Context(), "plan", args, strings.NewReader(request.Brief), io.Discard, io.Discard); err != nil {
		bridge.logger.Print(err)
		if errors.Is(err, errIndependentModel) || errors.Is(err, errRoleModel) {
			companionError(w, http.StatusBadRequest, err.Error())
			return
		}
		companionError(w, http.StatusInternalServerError, "Could not create plan. Check the bridge terminal.")
		return
	}
	if err := os.Rename(staged, path); err != nil {
		bridge.logger.Print(err)
		companionError(w, http.StatusInternalServerError, "Could not save plan. Check the bridge terminal.")
		return
	}
	w.Header().Set("Location", "/v1/plans/"+id)
	bridge.writePlanStatus(w, id, http.StatusCreated)
}

func (bridge *companionBridge) planStatus(w http.ResponseWriter, r *http.Request) {
	bridge.writePlanStatus(w, r.PathValue("id"), http.StatusOK)
}

func (bridge *companionBridge) writePlanStatus(w http.ResponseWriter, id string, code int) {
	// Keep batch bookkeeping consistent with the tracker snapshot.
	bridge.mu.Lock()
	state, err := bridge.readPlan(id)
	active, runError := bridge.activePlanID, bridge.runErrors[id]
	bridge.mu.Unlock()
	if err != nil {
		bridge.planReadError(w, err)
		return
	}
	companionJSON(w, code, companionPlanStatus{
		companionPlanSummary: companionPlanSummary{ID: id, Objective: state.Objective},
		ActivePlanID:         active, RunError: runError, Status: companionStatus(state),
	})
}

func (bridge *companionBridge) planReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, os.ErrNotExist) {
		companionError(w, http.StatusNotFound, "Plan not found")
		return
	}
	bridge.logger.Print(err)
	companionError(w, http.StatusInternalServerError, "Could not read plan")
}

func (bridge *companionBridge) startRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	bridge.runResponse(w, id, bridge.trackerPath(id), func() (tracker, error) {
		return bridge.readPlan(id)
	})
}

func (bridge *companionBridge) runResponse(w http.ResponseWriter, id, path string, read func() (tracker, error)) {
	code, message := bridge.reserveRun(id, path, read)
	if code != http.StatusAccepted {
		companionError(w, code, message)
		return
	}
	companionJSON(w, code, map[string]string{"active_plan_id": id})
}

func (bridge *companionBridge) reserveRun(id, path string, read func() (tracker, error)) (int, string) {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.ctx.Err() != nil {
		return http.StatusServiceUnavailable, "The bridge is stopping"
	}
	state, err := read()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return http.StatusNotFound, "Plan not found"
		}
		bridge.logger.Print(err)
		return http.StatusInternalServerError, "Could not read plan"
	}
	if bridge.activePlanID != "" {
		return http.StatusConflict, "A plan is already running in this workspace"
	}
	if _, err := state.nextBatchTask(); errors.Is(err, errPlanComplete) {
		return http.StatusConflict, "All tasks are already done"
	} else if err != nil {
		return http.StatusConflict, "A task is already in progress in this plan"
	}
	bridge.activePlanID = id
	delete(bridge.runErrors, id)
	bridge.output = &companionOutput{id: id}
	bridge.runs.Add(1)
	go bridge.runPlan(id, path, bridge.output)
	return http.StatusAccepted, ""
}

func (bridge *companionBridge) runPlan(id, path string, output io.Writer) {
	defer bridge.runs.Done()
	err := bridge.runWithRecovery(path, output)
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if err != nil {
		bridge.logger.Printf("plan %s: %v", id, err)
		fmt.Fprintln(output, err)
		bridge.runErrors[id] = "Run all stopped. Check the bridge terminal and retry."
	}
	bridge.activePlanID = ""
}
