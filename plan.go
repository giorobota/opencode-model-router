package main

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

var listItem = regexp.MustCompile(`^(?:[-*+]\s+|[0-9]{1,2}[.)]\s+)(.+)$`)

type planStep struct {
	trackerPrompt string
	ID            string   `json:"id"`
	Wave          int      `json:"wave"`
	DependsOn     []string `json:"depends_on"`
	Task          string   `json:"task"`
	Deliver       string   `json:"deliverable"`
	ReadOnly      bool     `json:"read_only"`
	Category      string   `json:"category"`
	Route         decision `json:"route"`
	Error         string   `json:"error,omitempty"`
	Prompt        string   `json:"wrapped_prompt,omitempty"`
}

type taskPlan struct {
	Objective string         `json:"-"`
	Questions []planQuestion `json:"questions,omitempty"`
	Project   *projectInfo   `json:"project,omitempty"`
	Steps     []planStep     `json:"steps"`
}

func splitTasks(prompt, category string) []planStep {
	var listed []string
	for _, line := range strings.Split(prompt, "\n") {
		if match := listItem.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			listed = append(listed, match[1])
		}
	}
	if len(listed) < 2 || len(listed) > 5 {
		listed = nil
	}
	if category == "docs" && len(listed) == 0 && len(prompt) < 220 {
		return []planStep{{
			ID: "document", Wave: 1, DependsOn: []string{}, Category: "docs",
			Task:    "Handle the documentation request using the project's terminology and current behavior.",
			Deliver: "The requested documentation or explanation, grounded in the project files.",
		}}
	}

	var steps []planStep
	dependencies := []string{}
	wave := 1
	if len(listed) > 1 || category == "refactor" || len(prompt) >= 220 {
		steps = append(steps,
			planStep{ID: "inspect-decisions", Wave: wave, DependsOn: []string{}, ReadOnly: true, Category: "docs",
				Task:    "Find the project instructions and accepted ADRs that constrain the request.",
				Deliver: "Applicable decision paths, implementation constraints, and unresolved conflicts."},
			planStep{ID: "inspect-code", Wave: wave, DependsOn: []string{}, ReadOnly: true, Category: "code",
				Task:    "Map the affected entry points, interfaces, and existing tests.",
				Deliver: "Affected files, the current behavior, and the quickest useful validation commands."},
		)
		dependencies = []string{"inspect-decisions", "inspect-code"}
		wave++
	}
	if len(listed) == 0 {
		listed = []string{"Implement the requested behavior using the established project interfaces."}
	}
	for i, item := range listed {
		id := "implement"
		stepCategory := category
		if len(listed) > 1 {
			id = fmt.Sprintf("implement-%d", i+1)
			stepCategory = classify(item)
		}
		steps = append(steps, planStep{
			ID: id, Wave: wave, DependsOn: dependencies, Task: item, Category: stepCategory,
			Deliver: "A focused change, its affected files, and any assumptions the next step needs.",
		})
		dependencies = []string{id}
		wave++
	}
	return append(steps, planStep{
		ID: "verify", Wave: wave, DependsOn: dependencies, ReadOnly: true, Category: "code",
		Task:    "Check the integrated changes against the request and applicable ADRs, then run the relevant validation.",
		Deliver: "Validation results, remaining defects, and the files or commands that reproduce them.",
	})
}

func buildPlan(prompt string, project projectContext, models []model, card scorecard, task request, rules policy, stepsOverride int, show bool, questions ...planQuestion) taskPlan {
	plan := taskPlan{Steps: splitTasks(prompt, task.Category), Questions: questions, Objective: prompt}
	clarifications := promptAnswers(questions)
	if project.Enabled {
		plan.Project = &project.projectInfo
	}
	for i := range plan.Steps {
		step := &plan.Steps[i]
		var note strings.Builder
		fmt.Fprintf(&note, "Overall request:\n%s\n\nAssigned step: %s.\nExpected handoff: %s", prompt, step.Task, step.Deliver)
		if len(step.DependsOn) != 0 {
			fmt.Fprintf(&note, "\nDependencies: %s. Use their supplied findings before acting.", strings.Join(step.DependsOn, ", "))
		}
		if step.ReadOnly {
			note.WriteString("\nThis is a read-only step. Report results and keep the working files intact.")
		}
		basePrompt := project.prompt(note.String())
		wrapped := basePrompt + clarifications
		stepRequest := task
		stepRequest.Category = step.Category
		stepRequest.Input += estimateTokens(wrapped)
		stepRequest.Steps = stepsOverride
		if stepRequest.Steps == 0 {
			stepRequest.Steps = defaultSteps(step.Category)
		}
		stepPolicy := rules
		if step.ReadOnly {
			stepPolicy.Name = "economy"
		}
		result, err := choose(models, card, stepRequest, stepPolicy)
		step.Route = result
		if err != nil {
			step.Error = err.Error()
		}
		if show {
			step.Prompt, step.trackerPrompt = wrapped, basePrompt
		}
	}
	return plan
}

func printPlan(out io.Writer, plan taskPlan, asJSON bool) error {
	routed := 0
	if asJSON {
		if err := writeJSON(out, plan); err != nil {
			return err
		}
	}
	for _, step := range plan.Steps {
		if step.Route.Model != nil {
			routed++
		}
		if asJSON {
			continue
		}
		fmt.Fprintf(out, "Wave %d · %s\n  %s\n", step.Wave, step.ID, step.Task)
		if step.Route.Model != nil {
			fmt.Fprintf(out, "  Model: %s · %s · estimated $%.6f\n", step.Route.Model.Model, step.Route.Policy, step.Route.Model.USD)
		} else {
			fmt.Fprintf(out, "  Model unavailable: %s\n", step.Error)
		}
		if len(step.DependsOn) != 0 {
			fmt.Fprintf(out, "  Depends on: %s\n", strings.Join(step.DependsOn, ", "))
		}
		fmt.Fprintf(out, "  Handoff: %s\n", step.Deliver)
		if step.Prompt != "" {
			fmt.Fprintf(out, "\n%s\n", step.Prompt)
		}
	}
	if !asJSON && len(plan.Questions) != 0 {
		fmt.Fprintln(out, "\nFollow-up questions")
		for _, q := range plan.Questions {
			fmt.Fprintf(out, "  %s: %s\n", q.ID, q.Ask)
			if q.Answer != "" {
				fmt.Fprintf(out, "    Answer: %s\n", q.Answer)
			} else {
				fmt.Fprintf(out, "    %s\n", q.Why)
			}
		}
	}
	if !asJSON && plan.Project != nil {
		fmt.Fprintf(out, "Project documents included: %d · deferred: %d\n", len(plan.Project.Included), len(plan.Project.Deferred))
	}
	if routed == 0 {
		return errors.New("no plan step has an eligible model")
	}
	return nil
}
