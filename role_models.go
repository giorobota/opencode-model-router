package main

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
)

var errRoleModel = errors.New("role model unavailable")

type roleModels struct {
	Planning     string `json:"planning_model,omitempty"`
	Execution    string `json:"execution_model,omitempty"`
	Verification string `json:"verification_model,omitempty"`
}

func nativeModel(id string) bool { return id == "codex" || id == "claude" }

func validRoleModel(id string) bool { return id == "" || nativeModel(id) || validModelID(id) }

func (choices roleModels) validateInventory(models []model) error {
	for _, id := range []string{choices.Planning, choices.Execution, choices.Verification} {
		switch {
		case id == "":
		case nativeModel(id):
			if _, err := exec.LookPath(id); err != nil {
				return fmt.Errorf("%w: the %s CLI was not found", errRoleModel, id)
			}
		case !slices.ContainsFunc(models, func(m model) bool { return m.ID == id }):
			return fmt.Errorf("%w: %s was not found in OpenCode", errRoleModel, id)
		}
	}
	return nil
}

func (choices roleModels) apply(plan *taskPlan) error {
	for i := range plan.Steps {
		step := &plan.Steps[i]
		id := choices.Execution
		if step.ID == "verify" {
			id = choices.Verification
		}
		if id == "" {
			continue
		}
		if nativeModel(id) {
			step.Route.Model = &candidate{Model: id}
		} else if index := slices.IndexFunc(step.Route.Candidates, func(c candidate) bool { return c.Model == id }); index >= 0 {
			step.Route.Model = &step.Route.Candidates[index]
		} else {
			return fmt.Errorf("%w: %s is not eligible for %s", errRoleModel, id, step.ID)
		}
		step.Route.Reason = "user-selected role model"
		step.Error = ""
	}
	return nil
}
