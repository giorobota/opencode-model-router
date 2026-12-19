package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
)

func (bridge *companionBridge) taskModels(ctx context.Context) ([]string, error) {
	ids := []string{}
	for _, name := range []string{"codex", "claude"} {
		if _, err := exec.LookPath(name); err == nil {
			ids = append(ids, name)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, bridge.timeout)
	defer cancel()
	models, err := loadModels(ctx, bridge.models, io.Discard)
	if err != nil && len(ids) == 0 {
		return nil, err
	}
	for _, model := range models {
		if model.Tools {
			ids = append(ids, model.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func (bridge *companionBridge) listTaskModels(w http.ResponseWriter, r *http.Request) {
	ids, err := bridge.taskModels(r.Context())
	if err != nil {
		bridge.logger.Print(err)
		companionError(w, http.StatusServiceUnavailable, "Could not load OpenCode models")
		return
	}
	companionJSON(w, http.StatusOK, ids)
}

func (bridge *companionBridge) chooseTaskModel(w http.ResponseWriter, r *http.Request) {
	if bridge.runner.Name != "opencode" {
		companionError(w, http.StatusConflict, "Per-task models require the OpenCode runner")
		return
	}
	id := r.PathValue("id")
	path, err := bridge.historyPath(id)
	if err != nil {
		bridge.planReadError(w, err)
		return
	}
	if _, err := bridge.readHistoryTracker(path); err != nil {
		bridge.planReadError(w, err)
		return
	}
	var payload struct {
		Model  string `json:"model"`
		Repair bool   `json:"repair,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil || decoder.Decode(new(any)) != io.EOF || payload.Model == "" || !validRoleModel(payload.Model) {
		companionError(w, http.StatusBadRequest, "Choose an OpenCode model, Codex, or Claude")
		return
	}
	ids, err := bridge.taskModels(r.Context())
	if err != nil {
		bridge.logger.Print(err)
		companionError(w, http.StatusServiceUnavailable, "Could not load OpenCode models")
		return
	}
	if !slices.Contains(ids, payload.Model) {
		companionError(w, http.StatusBadRequest, "That model is unavailable for tasks")
		return
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.activePlanID == id {
		companionError(w, http.StatusConflict, "Wait for the active plan to finish")
		return
	}
	errImmutable := errors.New("only pending or failed tasks can change models")
	taskID := r.PathValue("task")
	if err := changeTracker(r.Context(), path, func(state *tracker) error {
		step := state.step(taskID)
		if step == nil {
			return os.ErrNotExist
		}
		if step.State != pending && step.State != failed {
			return errImmutable
		}
		if payload.Repair && step.State != failed {
			return errImmutable
		}
		implementers := state.implementationModels(step)
		if conflictsWithImplementation(implementers, payload.Model) {
			return errIndependentModel
		}
		step.Model = payload.Model
		step.RepairOnRetry = payload.Repair && step.ID == "verify" && implementers == nil
		return nil
	}); err != nil {
		if errors.Is(err, errImmutable) || errors.Is(err, errIndependentModel) {
			companionError(w, http.StatusConflict, err.Error())
		} else {
			bridge.planReadError(w, err)
		}
		return
	}
	companionJSON(w, http.StatusOK, payload)
}
