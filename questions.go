package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

type planQuestion struct {
	ID     string `json:"id"`
	Ask    string `json:"question"`
	Why    string `json:"why"`
	Answer string `json:"answer,omitempty"`
}

func suggestQuestions(prompt, category string, hasTargets, followUps bool, values []string) ([]planQuestion, error) {
	lower := strings.ToLower(prompt)
	type option struct {
		suggest bool
		planQuestion
	}
	options := []option{
		{!hasTargets, planQuestion{ID: "scope", Ask: "Which files, packages, or entry points should this change cover?", Why: "A clear scope makes it easier to route independent work and avoid overlapping edits."}},
		{!containsAny(lower, "acceptance", "verify", "expected", "test", "done when", "must"), planQuestion{ID: "success", Ask: "What concrete behavior or validation would show the task is complete?", Why: "The verification step needs an observable result."}},
		{category == "refactor" && !containsAny(lower, "backward", "compatib", "preserve", "breaking", "unchanged", "same behavior"), planQuestion{ID: "compatibility", Ask: "Which existing interfaces or behaviors must remain compatible?", Why: "The implementation and verification steps need to know which changes are safe."}},
		{containsAny(lower, "optimiz", "faster", "performance", "cheaper") && !containsAny(lower, "p95", "p99", " ms", "%", "benchmark", "tokens per"), planQuestion{ID: "metric", Ask: "Which metric should improve, and what target or baseline should we use?", Why: "A baseline lets the verification step measure the improvement."}},
	}
	answers := make(map[string]string)
	for _, value := range values {
		id, answer, ok := strings.Cut(value, "=")
		id, answer = strings.TrimSpace(id), strings.TrimSpace(answer)
		if !ok || answer == "" || len(answer) > 8192 || answers[id] != "" {
			return nil, errors.New("provide one --answer ID=VALUE per question, using up to 8192 bytes per answer")
		}
		answers[id] = answer
	}
	questions := []planQuestion{}
	for _, item := range options {
		item.Answer = answers[item.ID]
		delete(answers, item.ID)
		if (followUps && item.suggest) || item.Answer != "" {
			questions = append(questions, item.planQuestion)
		}
	}
	for unknown := range answers {
		return nil, fmt.Errorf("unknown question ID %q (use scope, success, compatibility, or metric)", unknown)
	}
	return questions, nil
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func reviewedQuestions(review *promptReview, local []planQuestion, followUps bool) []planQuestion {
	var questions []planQuestion
	answers := make(map[string]planQuestion)
	for _, question := range local {
		if question.Answer != "" {
			answers[question.ID] = question
		}
	}
	for _, id := range []string{"scope", "success", "compatibility", "metric"} {
		if answered, ok := answers[id]; ok {
			questions = append(questions, answered)
		} else if suggested := review.Questions[id]; followUps && validReviewLine(suggested.Ask) && validReviewLine(suggested.Why) {
			questions = append(questions, planQuestion{ID: id, Ask: suggested.Ask, Why: suggested.Why})
		}
	}
	return questions
}

func promptAnswers(questions []planQuestion) string {
	var text strings.Builder
	for _, q := range questions {
		if q.Answer != "" {
			fmt.Fprintf(&text, "\n%s\n%s\n", q.Ask, q.Answer)
		}
	}
	if text.Len() == 0 {
		return ""
	}
	return "\n\nUser clarifications:\n" + text.String()
}

func answerCommand(ctx context.Context, args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("answer", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: opencode-router answer [flags] QUESTION RESPONSE")
		flags.PrintDefaults()
	}
	path := flags.String("track", defaultTracker, "plan tracker path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() < 2 {
		return errors.New("provide a question ID and a response")
	}
	id := flags.Arg(0)
	answer := strings.TrimSpace(strings.Join(flags.Args()[1:], " "))
	if answer == "" || len(answer) > 8192 {
		return errors.New("response must contain text and be at most 8192 bytes")
	}
	err := changeTracker(ctx, *path, func(state *tracker) error {
		for i := range state.Questions {
			if state.Questions[i].ID == id {
				state.Questions[i].Answer = answer
				return nil
			}
		}
		return fmt.Errorf("unknown question %q in this plan", id)
	})
	if err == nil {
		fmt.Fprintf(output, "Saved answer to %s for future tracked runs.\n", id)
	}
	return err
}
