package main

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

type prices struct {
	Input  *float64 `json:"input_usd_per_million"`
	Output *float64 `json:"output_usd_per_million"`
	Cached *float64 `json:"cached_input_usd_per_million,omitempty"`
}

func (p prices) valid() bool {
	return p.Input != nil && p.Output != nil && *p.Input >= 0 && *p.Output >= 0 &&
		!math.IsNaN(*p.Input+*p.Output) && !math.IsInf(*p.Input+*p.Output, 0)
}

type model struct {
	ID        string `json:"id"`
	APIID     string `json:"api_id,omitempty"`
	Context   int    `json:"context_tokens"`
	MaxOutput int    `json:"max_output_tokens,omitempty"`
	Tools     bool   `json:"tools"`
	Image     bool   `json:"image"`
	Prices    prices `json:"prices"`
	Source    string `json:"price_source,omitempty"`
}

type score struct {
	Model    string `json:"model"`
	Category string `json:"category"`
	Passed   int    `json:"passed"`
	Attempts int    `json:"attempts"`
}

func (s score) rate() float64 { return float64(s.Passed) / float64(s.Attempts) }

type scorecard struct {
	Source string  `json:"source"`
	Scores []score `json:"scores"`
}

type request struct {
	Implementation bool   `json:"-"`
	History        int    `json:"estimated_history_tokens,omitempty"`
	Category       string `json:"category"`
	Input          int    `json:"initial_input_tokens"`
	Output         int    `json:"output_tokens_per_step"`
	Steps          int    `json:"agent_steps"`
	Tools          bool   `json:"tools_required"`
	Image          bool   `json:"image_required"`
}

type policy struct {
	Name       string
	Budget     float64
	MinPass    float64
	MinSamples int
}

type candidate struct {
	Model    string   `json:"model"`
	USD      float64  `json:"estimated_usd"`
	Price    string   `json:"price_source"`
	PassRate *float64 `json:"pass_rate,omitempty"`
	Samples  int      `json:"samples,omitempty"`
}

type exclusion struct {
	Model  string `json:"model"`
	Reason string `json:"reason"`
}

type decision struct {
	Project    *projectInfo `json:"project,omitempty"`
	Prompt     string       `json:"wrapped_prompt,omitempty"`
	Policy     string       `json:"policy"`
	Request    request      `json:"request"`
	Source     string       `json:"score_source,omitempty"`
	Model      *candidate   `json:"selected,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	Candidates []candidate  `json:"candidates"`
	Excluded   []exclusion  `json:"excluded"`
}

func classify(prompt string) string {
	prompt = strings.ToLower(prompt)
	for _, hint := range []string{"refactor", "multi-file", "across the", "migrate", "architecture"} {
		if strings.Contains(prompt, hint) {
			return "refactor"
		}
	}
	for _, hint := range []string{"readme", "document", "explain", "summarize", "describe"} {
		if strings.Contains(prompt, hint) {
			return "docs"
		}
	}
	return "code"
}

func defaultSteps(category string) int {
	switch category {
	case "docs":
		return 2
	case "refactor":
		return 8
	default:
		return 4
	}
}

func validCategory(category string) bool {
	return category == "docs" || category == "code" || category == "refactor"
}

func estimate(m model, task request) float64 {
	steps := float64(task.Steps)
	repeatedInput := float64(task.Input)*steps + float64(task.Output)*steps*(steps-1)/2
	return (repeatedInput*(*m.Prices.Input) + float64(task.Output)*steps*(*m.Prices.Output)) / 1e6
}

func compatibility(m model, task request) string {
	switch {
	case task.Tools && !m.Tools:
		return "tool calling unavailable"
	case task.Image && !m.Image:
		return "image input unavailable"
	case m.Context < task.Input+task.Output*task.Steps:
		return "insufficient estimated context window"
	case m.MaxOutput > 0 && m.MaxOutput < task.Output:
		return "insufficient output limit"
	case !m.Prices.valid():
		return "input or output price unavailable"
	default:
		return ""
	}
}

func choose(models []model, card scorecard, task request, rules policy) (decision, error) {
	result := decision{
		Policy: rules.Name, Request: task, Source: card.Source,
		Candidates: []candidate{}, Excluded: []exclusion{},
	}
	scores := make(map[string]score)
	for _, s := range card.Scores {
		if s.Category == task.Category && s.Attempts >= rules.MinSamples {
			scores[s.Model] = s
		}
	}

	hasEvidence := false
	for _, m := range models {
		reason := compatibility(m, task)
		if reason != "" {
			result.Excluded = append(result.Excluded, exclusion{m.ID, reason})
			continue
		}
		c := candidate{Model: m.ID, USD: estimate(m, task), Price: m.Source}
		if rules.Budget > 0 && c.USD > rules.Budget {
			result.Excluded = append(result.Excluded, exclusion{m.ID, "estimated cost exceeds budget"})
			continue
		}
		if s, ok := scores[m.ID]; ok {
			rate := s.rate()
			c.PassRate, c.Samples = &rate, s.Attempts
			hasEvidence = true
		}
		result.Candidates = append(result.Candidates, c)
	}

	requireEvidence := rules.Name == "quality" || hasEvidence
	qualified := result.Candidates[:0]
	for _, c := range result.Candidates {
		switch {
		case requireEvidence && c.PassRate == nil:
			result.Excluded = append(result.Excluded, exclusion{c.Model, "too few evaluation attempts for " + task.Category})
		case c.PassRate != nil && *c.PassRate < rules.MinPass:
			result.Excluded = append(result.Excluded, exclusion{c.Model, fmt.Sprintf("pass rate %.0f%% below %.0f%%", *c.PassRate*100, rules.MinPass*100)})
		default:
			qualified = append(qualified, c)
		}
	}
	result.Candidates = qualified
	sort.Slice(result.Candidates, func(i, j int) bool {
		a, b := result.Candidates[i], result.Candidates[j]
		if rules.Name == "quality" && *a.PassRate != *b.PassRate {
			return *a.PassRate > *b.PassRate
		}
		if a.USD != b.USD {
			return a.USD < b.USD
		}
		return a.Model < b.Model
	})
	sort.Slice(result.Excluded, func(i, j int) bool { return result.Excluded[i].Model < result.Excluded[j].Model })

	if len(result.Candidates) == 0 {
		if rules.Name == "quality" && !hasEvidence {
			return result, errors.New("quality routing needs enough evaluation results for an eligible model in this category")
		}
		return result, errors.New("no model meets the routing constraints")
	}
	result.Model = &result.Candidates[0]
	switch {
	case rules.Name == "quality":
		result.Reason = "highest measured pass rate among eligible models"
	case hasEvidence:
		result.Reason = "lowest estimated cost among eligible models that meet the quality threshold"
	default:
		result.Reason = "lowest estimated cost among eligible models (provisional, with insufficient evaluation data)"
	}
	return result, nil
}

func loadScores(path string) (scorecard, error) {
	var card scorecard
	if path == "" {
		return card, nil
	}
	if err := readJSON(path, &card); err != nil {
		return card, err
	}
	if card.Source != "live" && card.Source != "replay" {
		return card, errors.New("scorecard source must be live or replay")
	}
	seen := make(map[[2]string]bool)
	for _, s := range card.Scores {
		key := [2]string{s.Model, s.Category}
		if !validModelID(s.Model) || !validCategory(s.Category) || s.Passed < 0 || s.Attempts < 1 || s.Passed > s.Attempts || seen[key] {
			return card, fmt.Errorf("invalid or duplicate score for %s in %s", s.Model, s.Category)
		}
		seen[key] = true
	}
	return card, nil
}
