package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const defaultTracker = ".opencode-router/plan.json"

type taskState string

const (
	pending taskState = "pending"
	running taskState = "in progress"
	done    taskState = "done"
	failed  taskState = "failed"
)

type trackedStep struct {
	ReadOnly   bool       `json:"read_only,omitempty"`
	Runner     string     `json:"runner,omitempty"`
	Deliver    string     `json:"deliverable,omitempty"`
	ID         string     `json:"id"`
	Wave       int        `json:"wave"`
	DependsOn  []string   `json:"depends_on,omitempty"`
	Task       string     `json:"task"`
	Model      string     `json:"model,omitempty"`
	Prompt     string     `json:"prompt"`
	State      taskState  `json:"state"`
	Attempt    int        `json:"attempt"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Note       string     `json:"note,omitempty"`
}

type tracker struct {
	Objective string         `json:"objective,omitempty"`
	Project   *projectInfo   `json:"project,omitempty"`
	Questions []planQuestion `json:"questions,omitempty"`
	Version   int            `json:"version"`
	Directory string         `json:"directory"`
	Files     []string       `json:"files,omitempty"`
	Steps     []trackedStep  `json:"steps"`
}

func createTracker(ctx context.Context, path, directory string, files []string, plan taskPlan) error {
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	state := tracker{Version: 1, Directory: root, Files: files, Questions: plan.Questions, Objective: plan.Objective, Project: plan.Project}
	for _, item := range plan.Steps {
		step := trackedStep{
			ID: item.ID, Wave: item.Wave, DependsOn: item.DependsOn, Task: item.Task, Prompt: item.Prompt, State: pending, ReadOnly: item.ReadOnly, Deliver: item.Deliver,
		}
		if item.trackerPrompt != "" {
			step.Prompt = item.trackerPrompt
		}
		if item.Route.Model != nil {
			step.Model = item.Route.Model.Model
		}
		state.Steps = append(state.Steps, step)
	}
	return withTrackerLock(ctx, path, func() error {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("tracker already exists: %s; choose another path to save this plan", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return saveJSON(path, state)
	})
}

func withTrackerLock(ctx context.Context, path string, update func() error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	lock := path + ".lock"
	retry := time.NewTicker(25 * time.Millisecond)
	defer retry.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("acquire tracker lock %s: %w", lock, err)
		}
		err := os.Mkdir(lock, 0700)
		if err == nil {
			defer os.Remove(lock)
			return update()
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		select {
		case <-ctx.Done():
		case <-retry.C:
		}
	}
}

func readTracker(path string) (tracker, error) {
	var state tracker
	info, err := os.Lstat(path)
	if err != nil {
		return state, err
	}
	if !info.Mode().IsRegular() {
		return state, fmt.Errorf("tracker must be a regular file: %s", path)
	}
	if err := readJSON(path, &state); err != nil {
		return state, err
	}
	if state.Version != 1 || !filepath.IsAbs(state.Directory) || len(state.Steps) == 0 {
		return state, fmt.Errorf("invalid or unsupported tracker: %s", path)
	}
	seen := map[string]int{}
	for _, step := range state.Steps {
		if step.ID == "" || step.Wave < 1 || seen[step.ID] != 0 ||
			(step.State != pending && step.State != running && step.State != done && step.State != failed) {
			return state, fmt.Errorf("invalid or duplicate tracker task %q", step.ID)
		}
		seen[step.ID] = step.Wave
	}
	for _, step := range state.Steps {
		for _, id := range step.DependsOn {
			if seen[id] == 0 || seen[id] >= step.Wave {
				return state, fmt.Errorf("tracker task %s has invalid dependency %s", step.ID, id)
			}
		}
	}
	return state, nil
}

func changeTracker(ctx context.Context, path string, change func(*tracker) error) error {
	return withTrackerLock(ctx, path, func() error {
		state, err := readTracker(path)
		if err != nil {
			return err
		}
		if err := change(&state); err != nil {
			return err
		}
		return saveJSON(path, state)
	})
}

func (state *tracker) step(id string) *trackedStep {
	for i := range state.Steps {
		if state.Steps[i].ID == id {
			return &state.Steps[i]
		}
	}
	return nil
}

func (state *tracker) waiting(step *trackedStep) []string {
	var waiting []string
	for _, id := range step.DependsOn {
		if state.step(id).State != done {
			waiting = append(waiting, id)
		}
	}
	return waiting
}

func startTracked(state *tracker, step *trackedStep) error {
	if step.State != pending && step.State != failed {
		return fmt.Errorf("task %s is already %s", step.ID, step.State)
	}
	if waiting := state.waiting(step); len(waiting) != 0 {
		return fmt.Errorf("task %s is waiting for %s", step.ID, strings.Join(waiting, ", "))
	}
	now := time.Now().UTC()
	step.State, step.StartedAt, step.FinishedAt, step.Note = running, &now, nil, ""
	step.Attempt++
	return nil
}

func finishTracked(step *trackedStep, target taskState, note string) error {
	if step.State == done && target == done && note != "" {
		step.Note = note
		return nil
	}
	if step.State != running {
		return fmt.Errorf("task %s is %s; start it before marking it %s", step.ID, step.State, target)
	}
	now := time.Now().UTC()
	step.State, step.FinishedAt, step.Note = target, &now, note
	return nil
}

type statusStep struct {
	Runner     string     `json:"runner,omitempty"`
	ID         string     `json:"id"`
	Wave       int        `json:"wave"`
	Task       string     `json:"task"`
	Model      string     `json:"model,omitempty"`
	State      taskState  `json:"state"`
	Ready      bool       `json:"ready"`
	WaitingFor []string   `json:"waiting_for,omitempty"`
	Attempt    int        `json:"attempt"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Note       string     `json:"note,omitempty"`
}

type trackerStatus struct {
	Questions  []planQuestion `json:"open_questions,omitempty"`
	Pending    int            `json:"pending"`
	Ready      int            `json:"ready"`
	InProgress int            `json:"in_progress"`
	Done       int            `json:"done"`
	Failed     int            `json:"failed"`
	Steps      []statusStep   `json:"steps"`
}

func (state *tracker) status() trackerStatus {
	var status trackerStatus
	for _, q := range state.Questions {
		if q.Answer == "" {
			status.Questions = append(status.Questions, q)
		}
	}
	for _, step := range state.Steps {
		row := statusStep{
			ID: step.ID, Wave: step.Wave, Task: step.Task, Model: step.Model, State: step.State, Runner: step.Runner,
			Attempt: step.Attempt, StartedAt: step.StartedAt, FinishedAt: step.FinishedAt, Note: step.Note,
		}
		switch step.State {
		case pending:
			status.Pending++
			row.WaitingFor = state.waiting(&step)
			row.Ready = len(row.WaitingFor) == 0
			if row.Ready {
				status.Ready++
			}
		case running:
			status.InProgress++
		case done:
			status.Done++
		case failed:
			status.Failed++
		}
		status.Steps = append(status.Steps, row)
	}
	return status
}

func (status trackerStatus) summary() string {
	return fmt.Sprintf("%d done · %d in progress · %d pending (%d ready) · %d failed",
		status.Done, status.InProgress, status.Pending, status.Ready, status.Failed)
}

func (status trackerStatus) print(output io.Writer) error {
	var frame strings.Builder
	fmt.Fprintln(&frame, status.summary())
	for _, row := range status.Steps {
		label := string(row.State)
		if row.Ready {
			label = "ready"
		}
		fmt.Fprintf(&frame, "  %-11s %s (wave %d) · %s\n", label, row.ID, row.Wave, row.Task)
		if len(row.WaitingFor) > 0 {
			fmt.Fprintf(&frame, "              Waiting for %s\n", strings.Join(row.WaitingFor, ", "))
		}
		if row.Note != "" {
			fmt.Fprintf(&frame, "              %s\n", row.Note)
		}
	}
	if len(status.Questions) > 0 {
		fmt.Fprintln(&frame, "Open questions")
		for _, q := range status.Questions {
			fmt.Fprintf(&frame, "  %s: %s\n", q.ID, q.Ask)
		}
	}
	_, err := io.WriteString(output, frame.String())
	return err
}

func statusCommand(ctx context.Context, args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	path := flags.String("track", defaultTracker, "plan tracker path")
	jsonOutput := flags.Bool("json", false, "print machine-readable status")
	watch := flags.Bool("watch", false, "keep printing when status changes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("status takes flags only")
	}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	var last string
	for {
		state, err := readTracker(*path)
		if err != nil {
			return err
		}
		status := state.status()
		encoded, err := json.Marshal(status)
		if err != nil {
			return err
		}
		if string(encoded) != last {
			switch {
			case *jsonOutput && *watch:
				err = json.NewEncoder(output).Encode(status)
			case *jsonOutput:
				err = writeJSON(output, status)
			default:
				if last != "" {
					fmt.Fprintln(output)
				}
				err = status.print(output)
			}
			if err != nil {
				return err
			}
			last = string(encoded)
		}
		if !*watch {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func taskCommand(ctx context.Context, args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("task", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.Usage = func() {
		fmt.Fprintln(diagnostics, "Usage: opencode-router task [flags] <start|done|fail|run> TASK")
		flags.PrintDefaults()
	}
	path := flags.String("track", defaultTracker, "plan tracker path")
	executable := flags.String("opencode", "opencode", "OpenCode binary for task run")
	via := flags.String("via", "opencode", "task runner: opencode, codex, or claude")
	nativeModel := flags.String("native-model", "", "model override for a native Codex or Claude Code run")
	note := flags.String("note", "", "handoff for done, or reason for fail")
	timeout := flags.Duration("timeout", 10*time.Minute, "timeout for task run")
	asJSON := flags.Bool("json", false, "forward raw OpenCode events for task run")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 2 || *timeout <= 0 {
		return errors.New("provide start, done, fail, or run followed by a task ID; timeout must be positive")
	}
	action, id := flags.Arg(0), flags.Arg(1)
	switch action {
	case "run":
		if *note != "" {
			return errors.New("use task done or task fail to attach a note")
		}
		return runTaskWith(ctx, *path, id, *executable, *timeout, *asJSON, output, diagnostics, runnerSelection{*via, *nativeModel})
	case "start", "done", "fail":
		if *via != "opencode" || *nativeModel != "" {
			return errors.New("runner flags require task run")
		}
		if action == "start" && *note != "" {
			return errors.New("notes belong on done or failed tasks")
		}
		var status trackerStatus
		err := changeTracker(ctx, *path, func(state *tracker) error {
			step := state.step(id)
			if step == nil {
				return fmt.Errorf("unknown task %q", id)
			}
			var err error
			switch action {
			case "start":
				err = startTracked(state, step)
			case "done":
				err = finishTracked(step, done, *note)
			case "fail":
				err = finishTracked(step, failed, *note)
			}
			status = state.status()
			return err
		})
		if err != nil {
			return err
		}
		return status.print(output)
	default:
		return fmt.Errorf("unknown task action %q", action)
	}
}

func runTaskWith(ctx context.Context, path, id, executable string, timeout time.Duration, asJSON bool, output, diagnostics io.Writer, selection runnerSelection) error {
	adapter, err := selection.adapter()
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var selected trackedStep
	var command runnerCommand
	var progress trackerStatus
	var label string
	if err := changeTracker(ctx, path, func(state *tracker) error {
		step := state.step(id)
		if step == nil {
			return fmt.Errorf("unknown task %q", id)
		}
		if step.Prompt == "" {
			return fmt.Errorf("task %s needs a saved prompt", id)
		}
		if err := startTracked(state, step); err != nil {
			return err
		}
		modelID := selection.Model
		label = selection.Name
		if selection.Name == "opencode" {
			modelID = step.Model
		}
		if modelID != "" {
			label += "/" + modelID
		}
		prompt := step.Prompt + promptAnswers(state.Questions) + dependencyNotes(state, step)
		command, err = adapter(runCtx, runnerRequest{
			Directory: state.Directory, Prompt: prompt, Model: modelID, Files: state.Files, JSON: asJSON, OpenCode: executable,
			ReadOnly: step.ReadOnly || strings.Contains(step.Prompt, "This is a read-only step."),
		})
		if err != nil {
			return err
		}
		step.Runner = label
		selected, progress = *step, state.status()
		return nil
	}); err != nil {
		return err
	}

	fmt.Fprintf(diagnostics, "In progress: %s · %s\n", id, label)
	taskOutput, taskDiagnostics := output, diagnostics
	stopProgress := func() {}
	if !asJSON && isTerminal(diagnostics) {
		line := &progressLine{display: diagnostics}
		stopProgress = watchTaskProgress(line, path, selected, progress)
		taskDiagnostics = progressWriter{line, diagnostics}
		if isTerminal(output) {
			taskOutput = progressWriter{line, output}
		}
	} else {
		fmt.Fprintln(diagnostics, progress.summary())
	}
	runErr := command.execute(cancel, taskOutput, taskDiagnostics, asJSON)
	stopProgress()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) || ctx.Err() != nil {
		runErr = errors.Join(runCtx.Err(), runErr)
	}
	target, note := done, ""
	if runErr != nil {
		target, note = failed, runErr.Error()
	}
	saveErr := changeTracker(context.WithoutCancel(ctx), path, func(state *tracker) error {
		step := state.step(id)
		if step == nil || step.Attempt != selected.Attempt || step.State != running {
			return fmt.Errorf("task %s changed during this run; status was preserved", id)
		}
		if err := finishTracked(step, target, note); err != nil {
			return err
		}
		progress = state.status()
		return nil
	})
	if saveErr == nil {
		fmt.Fprintf(diagnostics, "%s: %s | %s\n", target, id, progress.summary())
	}
	return errors.Join(runErr, saveErr)
}
