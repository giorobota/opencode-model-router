package main

import (
	_ "embed"
	"slices"
)

//go:embed .agents/skills/optimus-model-routing/SKILL.md
var modelRoutingSkill string

const preferredExecutionModel = "nebius/deepseek-ai/DeepSeek-V4-Pro-0813"

type executionPreference string

const (
	economyExecution     executionPreference = "economy"
	balancedExecution    executionPreference = "balanced"
	performanceExecution executionPreference = "performance"
)

func (p executionPreference) valid() bool {
	return p == economyExecution || p == balancedExecution || p == performanceExecution
}

type routingReviewInput struct {
	Preference executionPreference `json:"preference"`
	Steps      []routingReviewStep `json:"steps"`
}

type routingReviewStep struct {
	ID         string      `json:"id"`
	Task       string      `json:"task"`
	DependsOn  []string    `json:"depends_on,omitempty"`
	Candidates []candidate `json:"candidates"`
}

func routingReviewFor(plan taskPlan, preference executionPreference) *routingReviewInput {
	input := &routingReviewInput{Preference: preference}
	for _, step := range plan.Steps {
		if preference == economyExecution || !executionStep(step) || len(step.Route.Candidates) < 2 {
			continue
		}
		eligible := step.Route.Candidates
		candidates := slices.Clone(eligible[:min(4, len(eligible))])
		if !slices.ContainsFunc(candidates, isPreferredModel) {
			if i := slices.IndexFunc(eligible, isPreferredModel); i >= 0 {
				candidates = append(candidates, eligible[i])
			}
		}
		input.Steps = append(input.Steps, routingReviewStep{step.ID, step.Task, step.DependsOn, candidates})
	}
	return input
}

func executionStep(step planStep) bool {
	return step.ID == "verify" || (!step.ReadOnly && step.Category != "docs")
}

func isPreferredModel(c candidate) bool { return c.Model == preferredExecutionModel }

func (input routingReviewInput) eligibleAssignments(proposed map[string]string) map[string]string {
	assignments := make(map[string]string, len(input.Steps))
	for _, step := range input.Steps {
		if choice := proposed[step.ID]; slices.ContainsFunc(step.Candidates, func(c candidate) bool { return c.Model == choice }) {
			assignments[step.ID] = choice
		}
	}
	return assignments
}

func applyExecutionPreference(plan *taskPlan, input *routingReviewInput, assignments map[string]string) {
	for _, reviewed := range input.Steps {
		for i := range plan.Steps {
			step := &plan.Steps[i]
			if step.ID != reviewed.ID {
				continue
			}
			preferred := slices.IndexFunc(reviewed.Candidates, isPreferredModel)
			choice := slices.IndexFunc(reviewed.Candidates, func(c candidate) bool { return c.Model == assignments[step.ID] })
			switch {
			case preferred >= 0 && input.Preference == performanceExecution:
				step.Route.Model = &reviewed.Candidates[preferred]
				step.Route.Reason = "preferred model for performance execution"
			case choice >= 0:
				step.Route.Model = &reviewed.Candidates[choice]
				step.Route.Reason = "planner recommendation for the selected execution preference"
			case preferred >= 0 && input.Preference == balancedExecution && len(plan.Steps) >= 4:
				step.Route.Model = &reviewed.Candidates[preferred]
				step.Route.Reason = "balanced execution fallback for a plan with multiple stages"
			}
			break
		}
	}
}
