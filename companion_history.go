package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type companionHistoryEntry struct {
	companionPlanSummary
	Source    string        `json:"source"`
	UpdatedAt time.Time     `json:"updated_at"`
	Status    trackerStatus `json:"status"`
	Active    bool          `json:"active"`
	RunError  string        `json:"run_error,omitempty"`
}

type historyGroup struct {
	source string
	paths  []string
}

func companionStatus(state tracker) trackerStatus {
	status := state.status()
	for i := range status.Steps {
		status.Steps[i].Note = ""
	}
	return status
}

func (bridge *companionBridge) historyGroups() ([]historyGroup, error) {
	appPaths, err := savedTrackerPaths(bridge.store)
	if err != nil {
		return nil, err
	}
	terminalPaths := []string{filepath.Join(bridge.workspace, defaultTracker)}
	if bridge.terminal != "" {
		paths, err := savedTrackerPaths(bridge.terminal)
		if err != nil {
			return nil, err
		}
		terminalPaths = append(terminalPaths, paths...)
	}
	return []historyGroup{{"app", appPaths}, {"terminal", terminalPaths}}, nil
}

func (bridge *companionBridge) history(w http.ResponseWriter, r *http.Request) {
	groups, err := bridge.historyGroups()
	if err != nil {
		bridge.logger.Print(err)
		companionError(w, http.StatusInternalServerError, "Could not read plan history")
		return
	}
	entries := []companionHistoryEntry{}
	for _, group := range groups {
		for _, path := range group.paths {
			if r.Context().Err() != nil {
				return
			}
			bridge.mu.Lock()
			entry, err := bridge.historyEntry(path, group.source)
			if err == nil {
				entry.Active = bridge.activePlanID == entry.ID
				entry.RunError = bridge.runErrors[entry.ID]
			}
			bridge.mu.Unlock()
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					bridge.logger.Print(err)
				}
				continue
			}
			entries = append(entries, entry)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].UpdatedAt.After(entries[j].UpdatedAt)
	})
	companionJSON(w, http.StatusOK, entries)
}

func (bridge *companionBridge) historyEntry(path, source string) (companionHistoryEntry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return companionHistoryEntry{}, err
	}
	if !info.Mode().IsRegular() {
		return companionHistoryEntry{}, os.ErrNotExist
	}
	state, err := bridge.readHistoryTracker(path)
	if err != nil {
		return companionHistoryEntry{}, err
	}
	return companionHistoryEntry{
		companionPlanSummary: companionPlanSummary{
			ID: historyPlanID(path, source), Objective: state.Objective,
		},
		Source: source, UpdatedAt: info.ModTime(), Status: companionStatus(state),
	}, nil
}

func historyPlanID(path, source string) string {
	id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "plan-"), ".json")
	if source == "app" && companionID.MatchString(id) {
		return id
	}
	return fmt.Sprintf("history-%x", sha256.Sum256([]byte(path)))
}

func (bridge *companionBridge) readHistoryTracker(path string) (tracker, error) {
	state, err := readTracker(path)
	if err != nil {
		return tracker{}, err
	}
	workspace, err := filepath.EvalSymlinks(state.Directory)
	if err != nil || workspace != bridge.workspace {
		return tracker{}, os.ErrNotExist
	}
	return state, nil
}

func (bridge *companionBridge) historyPath(id string) (string, error) {
	if companionID.MatchString(id) {
		return bridge.trackerPath(id), nil
	}
	if !strings.HasPrefix(id, "history-") || len(id) != len("history-")+64 {
		return "", os.ErrNotExist
	}
	groups, err := bridge.historyGroups()
	if err != nil {
		return "", err
	}
	for _, group := range groups {
		for _, path := range group.paths {
			if historyPlanID(path, group.source) == id {
				return path, nil
			}
		}
	}
	return "", os.ErrNotExist
}

func (bridge *companionBridge) startHistoryRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if companionID.MatchString(id) {
		bridge.startRun(w, r)
		return
	}
	path, err := bridge.historyPath(id)
	if err != nil {
		bridge.planReadError(w, err)
		return
	}
	bridge.runResponse(w, id, path, func() (tracker, error) {
		return bridge.readHistoryTracker(path)
	})
}
