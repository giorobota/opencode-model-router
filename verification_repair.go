package main

import (
	"context"
	"errors"
	"slices"
	"strings"
)

const verificationRepairID = "repair-verification"

func reopenVerification(ctx context.Context, path, model, repair, guidance string) error {
	return changeTracker(ctx, path, func(state *tracker) error {
		step := state.step("verify")
		if step == nil || state.implementationModels(step) == nil || (step.State != done && step.State != failed) {
			return errors.New("reverify requires a finished implementation verification step")
		}
		for _, task := range state.Steps {
			if task.State == running {
				return errors.New("wait for the active task before reopening verification")
			}
		}
		if model != "" {
			if conflictsWithImplementation(state.implementationModels(step), model) {
				return errIndependentModel
			}
			step.Model = model
		}
		step.RepairModel = repair
		step.RepairDiagnostics = guidance
		step.State, step.StartedAt, step.FinishedAt, step.Note = pending, nil, nil, ""
		return nil
	})
}

func scheduleVerificationRepair(ctx context.Context, path string) (string, error) {
	if ctx.Err() != nil {
		return "", nil
	}
	state, err := readTracker(path)
	if err != nil {
		return "", err
	}
	step, err := state.nextBatchTask()
	if err != nil || step.State != failed || state.implementationModels(step) == nil || state.step(verificationRepairID) != nil {
		return "", nil
	}
	var chosen string
	err = changeTracker(ctx, path, func(current *tracker) error {
		verify, err := current.nextBatchTask()
		if err != nil || verify.ID != step.ID || verify.State != failed || verify.Attempt != step.Attempt || current.step(verificationRepairID) != nil {
			return nil
		}
		executor := current.verificationExecutor(verify.DependsOn)
		if executor == nil {
			return nil
		}
		chosen = verify.RepairModel
		if chosen == "" {
			chosen = executor.Model
			if runner, actual, ok := strings.Cut(executor.Runner, "/"); ok && runner == "opencode" {
				chosen = actual
			} else if nativeModel(runner) {
				chosen = runner
			}
		}
		if chosen == "" || !validRoleModel(chosen) {
			chosen = ""
			return nil
		}
		repairWave := verify.Wave
		for i := range current.Steps {
			if current.Steps[i].Wave >= repairWave {
				current.Steps[i].Wave++
			}
		}
		repair := trackedStep{
			ID: verificationRepairID, Wave: repairWave, DependsOn: verify.DependsOn,
			Task: "Fix the defects found by independent verification.", Model: chosen,
			Prompt: executor.Prompt, State: pending, ExpectChanges: true, RepairDiagnostics: strings.TrimSpace(verify.RepairDiagnostics + "\n\n" + verify.Note),
		}
		verify.DependsOn = []string{repair.ID}
		position := slices.IndexFunc(current.Steps, func(step trackedStep) bool { return step.ID == verify.ID })
		current.Steps = slices.Insert(current.Steps, position, repair)
		return nil
	})
	return chosen, err
}

func (state *tracker) verificationExecutor(ids []string) *trackedStep {
	var latest *trackedStep
	for _, id := range ids {
		step := state.step(id)
		candidate := state.verificationExecutor(step.DependsOn)
		if step.State == done && implementationStep(step.ID, step.ExpectChanges) {
			candidate = step
		}
		if candidate != nil && (latest == nil || candidate.Wave > latest.Wave) {
			latest = candidate
		}
	}
	return latest
}
