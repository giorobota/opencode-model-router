package main

import (
	"errors"
	"fmt"
	"strings"
)

const verificationInstructions = `

Independent verification gate. Inspect what was actually delivered against the original request. Run the relevant tests or a reproducible acceptance check and inspect the results. Keep project source files intact. If any requested behavior is missing, a check fails, or a prerequisite prevents testing, report the gap and do not pass the gate. End with one line in this format:
OPTIMUS_VERDICT: PASS | <command and observed result>
or
OPTIMUS_VERDICT: FAIL | <missing behavior, failed check, or blocker>`

var errIndependentModel = errors.New("independent verification requires an eligible model different from every implementation model")

func implementationStep(id string, expectChanges bool) bool {
	return expectChanges || id == "implement" || strings.HasPrefix(id, "implement-")
}

func modelIdentity(id string) string {
	return strings.ToLower(id[strings.LastIndex(id, "/")+1:])
}

func conflictsWithImplementation(models map[string]bool, id string) bool {
	identity := modelIdentity(id)
	if models[identity] {
		return true
	}
	for implemented := range models {
		if (nativeModel(identity) || nativeModel(implemented)) && modelFamily(identity) == modelFamily(implemented) {
			return true
		}
	}
	return false
}

func modelFamily(id string) string {
	switch {
	case id == "codex" || strings.Contains(id, "codex") || strings.HasPrefix(id, "gpt-") || strings.HasPrefix(id, "o3") || strings.HasPrefix(id, "o4"):
		return "codex"
	case strings.HasPrefix(id, "claude"):
		return "claude"
	default:
		return id
	}
}

func (state *tracker) implementationModels(step *trackedStep) map[string]bool {
	if step.ID != "verify" {
		return nil
	}
	models, seen := map[string]bool{}, map[string]bool{}
	var visit func([]string)
	visit = func(ids []string) {
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			dependency := state.step(id)
			if implementationStep(id, dependency.ExpectChanges) {
				model := dependency.Model
				if _, actual, ok := strings.Cut(dependency.Runner, "/"); ok {
					model = actual
				} else if nativeModel(dependency.Runner) {
					model = dependency.Runner
				}
				models[modelIdentity(model)] = true
			}
			visit(dependency.DependsOn)
		}
	}
	visit(step.DependsOn)
	if len(models) == 0 {
		return nil
	}
	return models
}

func assignIndependentVerifier(plan *taskPlan, explicit bool) error {
	models := map[string]bool{}
	for _, step := range plan.Steps {
		if implementationStep(step.ID, step.ExpectChanges) && step.Route.Model != nil {
			models[modelIdentity(step.Route.Model.Model)] = true
		}
	}
	for i := range plan.Steps {
		step := &plan.Steps[i]
		if step.ID != "verify" || len(models) == 0 {
			continue
		}
		if step.Route.Model != nil && !conflictsWithImplementation(models, step.Route.Model.Model) {
			continue
		}
		if explicit {
			return fmt.Errorf("%w: choose a different verification model", errIndependentModel)
		}
		step.Route.Model = nil
		step.Route.Reason = "independent verification using a different model from implementation"
		for j := range step.Route.Candidates {
			candidate := &step.Route.Candidates[j]
			if !conflictsWithImplementation(models, candidate.Model) {
				step.Route.Model = candidate
				break
			}
		}
		if step.Route.Model == nil {
			step.Error = errIndependentModel.Error()
		}
	}
	return nil
}

func lastVerificationLine(text string) string {
	text = strings.TrimSpace(text)
	return strings.TrimSpace(text[strings.LastIndex(text, "\n")+1:])
}

func verificationResult(text string, checkPassed bool) (string, error) {
	verdict, evidence, ok := strings.Cut(lastVerificationLine(text), "|")
	evidence = strings.TrimSpace(evidence)
	if !ok || evidence == "" {
		return "", errors.New("independent verifier did not report a verdict with evidence")
	}
	evidence = strings.ToValidUTF8(evidence[:min(1000, len(evidence))], "")
	switch strings.TrimSpace(verdict) {
	case "OPTIMUS_VERDICT: FAIL":
		return "", fmt.Errorf("independent verification failed: %s", evidence)
	case "OPTIMUS_VERDICT: PASS":
		if checkPassed {
			return evidence, nil
		}
		return "", errors.New("independent verifier reported a pass without a successful final command")
	default:
		return "", errors.New("independent verifier did not report a valid verdict")
	}
}
