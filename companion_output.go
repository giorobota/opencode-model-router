package main

import (
	"net/http"
	"sync"
)

const companionOutputLimit = 24 << 10

type companionOutput struct {
	mu   sync.Mutex
	id   string
	data []byte
}

func (output *companionOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	count := len(data)
	if count >= companionOutputLimit {
		output.data = append(output.data[:0], data[count-companionOutputLimit:]...)
		return count, nil
	}
	if overflow := len(output.data) + count - companionOutputLimit; overflow > 0 {
		copy(output.data, output.data[overflow:])
		output.data = output.data[:len(output.data)-overflow]
	}
	output.data = append(output.data, data...)
	return count, nil
}

type companionOutputSnapshot struct {
	PlanID string `json:"plan_id,omitempty"`
	Active bool   `json:"active"`
	Text   string `json:"text"`
}

func (bridge *companionBridge) latestOutput(w http.ResponseWriter, _ *http.Request) {
	bridge.mu.Lock()
	output, active := bridge.output, bridge.activePlanID != ""
	bridge.mu.Unlock()
	var result companionOutputSnapshot
	if output != nil {
		output.mu.Lock()
		result = companionOutputSnapshot{PlanID: output.id, Active: active, Text: string(output.data)}
		output.mu.Unlock()
	}
	companionJSON(w, http.StatusOK, result)
}
