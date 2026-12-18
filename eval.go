package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type check struct {
	Path     string  `json:"path,omitempty"`
	Contains string  `json:"contains,omitempty"`
	Equals   *string `json:"equals,omitempty"`
}

type evalCase struct {
	ID        string  `json:"id"`
	Category  string  `json:"category"`
	Split     string  `json:"split"`
	Prompt    string  `json:"prompt"`
	Workspace string  `json:"workspace,omitempty"`
	Checks    []check `json:"checks"`
}

func (task evalCase) requirements() request {
	steps := defaultSteps(task.Category)
	return request{Category: task.Category, Input: estimateTokens(task.Prompt) + 4096, Output: 1024, Steps: steps, Tools: task.Workspace != ""}
}

type evalSuite struct {
	Cases []evalCase `json:"cases"`
}

type outcome struct {
	Case      string   `json:"case"`
	Model     string   `json:"model"`
	Passed    bool     `json:"passed"`
	LatencyMS int64    `json:"latency_ms"`
	USD       *float64 `json:"reported_cost_usd,omitempty"`
	Usage     *usage   `json:"usage,omitempty"`
	Error     string   `json:"error,omitempty"`
}

type evalJob struct {
	Task  evalCase
	Model model
}

type evalOptions struct {
	Executable string
	SuiteDir   string
	Timeout    time.Duration
	Workers    int
}

type metrics struct {
	Name          string   `json:"name"`
	Cases         int      `json:"holdout_cases"`
	Attempts      int      `json:"attempts"`
	Passed        int      `json:"passed"`
	Costed        int      `json:"costed_attempts"`
	PassRate      *float64 `json:"pass_rate,omitempty"`
	MeanLatencyMS *float64 `json:"mean_latency_ms,omitempty"`
	TotalUSD      *float64 `json:"total_reported_usd,omitempty"`
	USDPerPass    *float64 `json:"reported_usd_per_pass,omitempty"`
}

type evalReport struct {
	Source   string    `json:"source"`
	Scores   scorecard `json:"scorecard"`
	Models   []metrics `json:"models"`
	Policies []metrics `json:"policies"`
	Runs     []outcome `json:"runs"`
}

func readSuite(path string) (evalSuite, error) {
	var suite evalSuite
	if err := readJSON(path, &suite); err != nil {
		return suite, err
	}
	seen := make(map[string]bool)
	splits := make(map[string]bool)
	for _, task := range suite.Cases {
		if task.ID == "" || seen[task.ID] || !validCategory(task.Category) ||
			(task.Split != "train" && task.Split != "holdout") || strings.TrimSpace(task.Prompt) == "" || len(task.Checks) == 0 {
			return suite, fmt.Errorf("invalid or duplicate benchmark case %q", task.ID)
		}
		if task.Workspace != "" && (!fs.ValidPath(task.Workspace) || !filepath.IsLocal(task.Workspace)) {
			return suite, fmt.Errorf("%s: workspace must be relative to the suite", task.ID)
		}
		for _, rule := range task.Checks {
			safePath := rule.Path == "" || (task.Workspace != "" && fs.ValidPath(rule.Path) && filepath.IsLocal(rule.Path))
			if !safePath || (rule.Contains == "") == (rule.Equals == nil) {
				return suite, fmt.Errorf("%s: a check must specify one of contains or equals and a valid file path if used", task.ID)
			}
		}
		seen[task.ID], splits[task.Split] = true, true
	}
	if !splits["train"] || !splits["holdout"] {
		return suite, errors.New("the suite needs both train and holdout cases")
	}
	return suite, nil
}

func resolveInside(root, name string) (string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(root, name))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("path escapes the fixture: %s", name)
	}
	return resolved, nil
}

func copyFixture(from, to string) error {
	var total int64
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, visitErr error) error {
		if visitErr != nil {
			return visitErr
		}
		if path == from {
			if !entry.IsDir() {
				return errors.New("workspace fixture must be a directory")
			}
			return nil
		}
		name := entry.Name()
		switch {
		case name == ".git", name == ".opencode", name == "node_modules", name == ".env", strings.HasPrefix(name, ".env."):
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case name == "opencode.json", name == "opencode.jsonc":
			return nil
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(to, relative)
		if entry.IsDir() {
			return os.Mkdir(destination, 0700)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > 8<<20 || total+info.Size() > 32<<20 {
			return fmt.Errorf("unsupported or oversized fixture entry: %s", relative)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += int64(len(data))
		return os.WriteFile(destination, data, info.Mode().Perm()&0700|0600)
	})
}

func checkOutput(rules []check, workspace, response string) error {
	for i, rule := range rules {
		actual := response
		if rule.Path != "" {
			path, err := resolveInside(workspace, rule.Path)
			if err != nil {
				return fmt.Errorf("check %d: cannot resolve %s", i+1, rule.Path)
			}
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
				return fmt.Errorf("check %d: expected a file of at most 1 MiB at %s", i+1, rule.Path)
			}
			file, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("check %d: cannot open %s", i+1, rule.Path)
			}
			content, readErr := io.ReadAll(io.LimitReader(file, 1<<20))
			file.Close()
			if readErr != nil {
				return fmt.Errorf("check %d: cannot read %s", i+1, rule.Path)
			}
			actual = string(content)
		}
		switch {
		case rule.Equals != nil && strings.TrimSpace(actual) != strings.TrimSpace(*rule.Equals):
			return fmt.Errorf("check %d: unexpected content", i+1)
		case rule.Contains != "" && !strings.Contains(actual, rule.Contains):
			return fmt.Errorf("check %d: expected text is missing", i+1)
		}
	}
	return nil
}

func runEvalJob(ctx context.Context, job evalJob, opts evalOptions) outcome {
	result := outcome{Case: job.Task.ID, Model: job.Model.ID}
	workspace, err := os.MkdirTemp("", "router-benchmark-*")
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer os.RemoveAll(workspace)
	if job.Task.Workspace != "" {
		source, err := resolveInside(opts.SuiteDir, job.Task.Workspace)
		if err == nil {
			err = copyFixture(source, workspace)
		}
		if err != nil {
			result.Error = err.Error()
			return result
		}
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	start := time.Now()
	reader, err := benchmarkCommand(ctx, opts.Executable, workspace, job.Model.ID, job.Task.Prompt)
	result.LatencyMS = time.Since(start).Milliseconds()
	if reader.Usage.Steps > 0 {
		result.Usage = &reader.Usage
		result.USD = reader.Usage.USD
	}
	if ctx.Err() != nil {
		result.Error = ctx.Err().Error()
	} else if err != nil {
		result.Error = err.Error()
	} else if err := checkOutput(job.Task.Checks, workspace, reader.Text.String()); err != nil {
		result.Error = err.Error()
	} else {
		result.Passed = true
	}
	return result
}

type evalProgress struct {
	mu                                 sync.Mutex
	out                                io.Writer
	pending, running, finished, failed int
}

func (p *evalProgress) update(job evalJob, result *outcome) {
	p.mu.Lock()
	defer p.mu.Unlock()
	event := "started"
	if result == nil {
		p.pending--
		p.running++
	} else {
		p.running--
		if result.Passed {
			p.finished++
			event = "passed"
		} else {
			p.failed++
			event = "failed"
		}
	}
	fmt.Fprintf(p.out, "Eval %s: %s · %s [%d pending, %d in progress, %d passed, %d failed]\n",
		event, job.Task.ID, job.Model.ID, p.pending, p.running, p.finished, p.failed)
}

func evaluate(ctx context.Context, jobs []evalJob, opts evalOptions, diagnostics io.Writer) []outcome {
	results := make([]outcome, len(jobs))
	progress := evalProgress{out: diagnostics, pending: len(jobs)}
	queue := make(chan int)
	var workers sync.WaitGroup
	for range opts.Workers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range queue {
				progress.update(jobs[index], nil)
				results[index] = runEvalJob(ctx, jobs[index], opts)
				progress.update(jobs[index], &results[index])
			}
		}()
	}
sendJobs:
	for index := range jobs {
		select {
		case <-ctx.Done():
			break sendJobs
		case queue <- index:
		}
	}
	close(queue)
	workers.Wait()
	return results
}

func replay(path string, jobs []evalJob) ([]outcome, error) {
	var rows []outcome
	if err := readJSON(path, &rows); err != nil {
		return nil, err
	}
	found := make(map[[2]string]outcome)
	for _, row := range rows {
		key := [2]string{row.Case, row.Model}
		_, duplicate := found[key]
		if !validModelID(row.Model) || row.Case == "" || duplicate || row.LatencyMS < 0 || (row.USD != nil && *row.USD < 0) {
			return nil, fmt.Errorf("invalid or duplicate replay entry for %s / %s", row.Case, row.Model)
		}
		found[key] = row
	}
	results := make([]outcome, 0, len(jobs))
	for _, job := range jobs {
		row, ok := found[[2]string{job.Task.ID, job.Model.ID}]
		if !ok {
			return nil, fmt.Errorf("replay missing %s / %s", job.Task.ID, job.Model.ID)
		}
		results = append(results, row)
	}
	return results, nil
}

func makeScores(suite evalSuite, runs []outcome, source string) scorecard {
	training := make(map[string]string)
	for _, task := range suite.Cases {
		if task.Split == "train" {
			training[task.ID] = task.Category
		}
	}
	card := scorecard{Source: source, Scores: []score{}}
	counts := make(map[[2]string]score)
	for _, run := range runs {
		category, ok := training[run.Case]
		if !ok {
			continue
		}
		key := [2]string{run.Model, category}
		item := counts[key]
		item.Model, item.Category = run.Model, category
		item.Attempts++
		if run.Passed {
			item.Passed++
		}
		counts[key] = item
	}
	for _, item := range counts {
		card.Scores = append(card.Scores, item)
	}
	sort.Slice(card.Scores, func(i, j int) bool {
		a, b := card.Scores[i], card.Scores[j]
		if a.Model == b.Model {
			return a.Category < b.Category
		}
		return a.Model < b.Model
	})
	return card
}

func summarize(name string, cases int, runs []outcome) metrics {
	m := metrics{Name: name, Cases: cases, Attempts: len(runs)}
	if len(runs) == 0 {
		return m
	}
	var duration, cost float64
	for _, run := range runs {
		duration += float64(run.LatencyMS)
		if run.Passed {
			m.Passed++
		}
		if run.USD != nil {
			cost += *run.USD
			m.Costed++
		}
	}
	rate := float64(m.Passed) / float64(m.Attempts)
	latency := duration / float64(m.Attempts)
	m.PassRate, m.MeanLatencyMS = &rate, &latency
	if m.Costed == m.Attempts {
		m.TotalUSD = &cost
		if m.Passed > 0 {
			perPass := cost / float64(m.Passed)
			m.USDPerPass = &perPass
		}
	}
	return m
}

func makeReport(suite evalSuite, models []model, runs []outcome, source string, rules policy) evalReport {
	report := evalReport{Source: source, Scores: makeScores(suite, runs, source), Runs: runs}
	outcomes := make(map[[2]string]outcome)
	for _, run := range runs {
		outcomes[[2]string{run.Case, run.Model}] = run
	}
	var cases int
	perModel := make(map[string][]outcome)
	selections := make(map[string][]outcome)
	policies := []struct {
		name string
		card scorecard
		rule policy
	}{
		{"router-economy", report.Scores, policy{"economy", rules.Budget, rules.MinPass, rules.MinSamples}},
		{"router-quality", report.Scores, policy{"quality", rules.Budget, rules.MinPass, rules.MinSamples}},
		{"always-cheapest", scorecard{}, policy{"economy", 0, 0, 1}},
		{"always-highest-scoring", report.Scores, policy{"quality", 0, 0, 1}},
	}
	for _, task := range suite.Cases {
		if task.Split != "holdout" {
			continue
		}
		cases++
		for _, m := range models {
			if run, ok := outcomes[[2]string{task.ID, m.ID}]; ok {
				perModel[m.ID] = append(perModel[m.ID], run)
			}
		}
		for _, item := range policies {
			selected, err := choose(models, item.card, task.requirements(), item.rule)
			if err == nil {
				if run, ok := outcomes[[2]string{task.ID, selected.Model.Model}]; ok {
					selections[item.name] = append(selections[item.name], run)
				}
			}
		}
	}
	for _, m := range models {
		report.Models = append(report.Models, summarize(m.ID, cases, perModel[m.ID]))
	}
	for _, item := range policies {
		report.Policies = append(report.Policies, summarize(item.name, cases, selections[item.name]))
	}
	return report
}
