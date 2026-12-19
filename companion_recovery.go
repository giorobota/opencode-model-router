package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
)

func (bridge *companionBridge) runWithRecovery(path string, output io.Writer) error {
	recovered := map[string]bool{}
	for {
		err := runAllTasks(bridge.ctx, path, bridge.models.Executable, bridge.timeout, false, output, output, bridge.runner)
		if err == nil || bridge.ctx.Err() != nil || bridge.runner.Name != "opencode" || bridge.recoveryModel == "" {
			return err
		}
		state, readErr := bridge.readHistoryTracker(path)
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		step, nextErr := state.nextBatchTask()
		if nextErr != nil || recovered[step.ID] {
			return err
		}
		missingVerifier := errors.Is(err, errIndependentModel)
		if step.State != failed && !missingVerifier {
			return err
		}
		implementers := state.implementationModels(step)
		if implementers != nil && step.State == failed && state.step(verificationRepairID) != nil {
			return err
		}
		if implementers == nil && step.Model == bridge.recoveryModel {
			return err
		}
		models, modelsErr := bridge.taskModels(bridge.ctx)
		if modelsErr != nil {
			return errors.Join(err, modelsErr)
		}
		retryModel := bridge.recoveryModel
		if implementers != nil {
			candidates := append([]string{bridge.recoveryModel}, step.VerificationModels...)
			if missingVerifier {
				candidates = append(candidates, models...)
			}
			retryModel = ""
			for _, model := range candidates {
				if modelIdentity(model) != modelIdentity(step.Model) && !conflictsWithImplementation(implementers, model) && slices.Contains(models, model) {
					retryModel = model
					break
				}
			}
		}
		if !slices.Contains(models, retryModel) {
			fmt.Fprintln(output, "[RECOVERY] No eligible recovery model is available. Choose another model to retry.")
			return err
		}
		if updateErr := changeTracker(bridge.ctx, path, func(current *tracker) error {
			task, nextErr := current.nextBatchTask()
			if nextErr != nil || task.ID != step.ID || task.Attempt != step.Attempt || task.State != step.State {
				return errors.New("task changed before automatic recovery")
			}
			task.Model = retryModel
			if task.ID == "verify" && implementers == nil {
				task.RepairOnRetry = requestsEdits(current.Objective) || slices.ContainsFunc(current.Steps, func(s trackedStep) bool {
					return !s.ReadOnly && s.ExpectChanges
				})
			}
			return nil
		}); updateErr != nil {
			return errors.Join(err, updateErr)
		}
		recovered[step.ID] = true
		if missingVerifier {
			fmt.Fprintf(output, "[RECOVERY] Running independent verification with %s.\n", retryModel)
		} else {
			fmt.Fprintf(output, "[RECOVERY] %s failed on %s. Passing diagnostics to %s.\n", step.ID, step.Model, retryModel)
		}
	}
}
