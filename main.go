package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type stringsFlag []string

func (values *stringsFlag) String() string { return strings.Join(*values, ", ") }
func (values *stringsFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func addModelFlags(flags *flag.FlagSet, options *modelOptions) {
	flags.StringVar(&options.Executable, "opencode", "opencode", "path to the OpenCode executable")
	flags.StringVar(&options.Directory, "dir", ".", "project directory for OpenCode")
	flags.StringVar(&options.Providers, "providers", "", "comma-separated connected OpenCode providers (default: nebius)")
	flags.StringVar(&options.Inventory, "inventory", "", "offline model inventory JSON")
	flags.StringVar(&options.Catalog, "catalog", "", "local Nebius price snapshot JSON")
	flags.BoolVar(&options.Refresh, "refresh", false, "refresh the cached Nebius catalog")
}

func addPolicyFlags(flags *flag.FlagSet, rules *policy) {
	flags.Float64Var(&rules.Budget, "budget", 0, "maximum estimated USD per routed run (0 disables the cap)")
	flags.Float64Var(&rules.MinPass, "min-pass", 2.0/3, "minimum measured pass rate from 0 to 1")
	flags.IntVar(&rules.MinSamples, "min-samples", 3, "minimum training attempts per model and task category")
}

func validatePolicy(rules policy) error {
	if rules.Name != "economy" && rules.Name != "quality" {
		return errors.New("policy must be economy or quality")
	}
	if !nonnegative(rules.Budget) || !nonnegative(rules.MinPass) || rules.MinPass > 1 || rules.MinSamples < 1 {
		return errors.New("budget and minimum pass rate must be finite and nonnegative, min-pass must be at most 1, and min-samples must be positive")
	}
	return nil
}

func nonnegative(n float64) bool { return n >= 0 && !math.IsInf(n, 0) }

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := dispatch(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "router:", err)
		os.Exit(1)
	}
}

func dispatch(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		if file, ok := stdin.(*os.File); ok && isTerminal(file) && isTerminal(stdout) {
			return openInteractive(ctx, stdin, stdout, stderr)
		}
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, "Usage: opencode-router [command] [flags]\n\nStart without a command in a terminal to open the interactive prompt.\n\nroute    Explain which Nebius model fits a prompt\nrun      Route a prompt and run it in OpenCode\nplan     Suggest smaller tasks and model assignments\nstatus   Show pending, ready, in-progress, and completed tasks\ntask     Start, run, or update a tracked task\nanswer   Save a clarification to a tracked plan\nhandoff  Export a Markdown brief for another agent\nsite     Design and publish websites with local Open Design\nserve    Start the local OptimusAI companion bridge\neval     Benchmark models or compare policies using a replay\n\nUse <command> --help for options.")
		return nil
	}
	switch args[0] {
	case "route", "run", "plan":
		return routeCommand(ctx, args[0], args[1:], stdin, stdout, stderr)
	case "status":
		return statusCommand(ctx, args[1:], stdout, stderr)
	case "task":
		return taskCommand(ctx, args[1:], stdout, stderr)
	case "answer":
		return answerCommand(ctx, args[1:], stdout, stderr)
	case "handoff":
		return handoffCommand(args[1:], stdout, stderr)
	case "site":
		return siteCommand(ctx, args[1:], stdin, stdout, stderr)
	case "serve":
		return serveCommand(ctx, args[1:], stdin, stdout, stderr)
	case "eval":
		return evalCommand(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown command %q (use --help)", args[0])
	}
}

func estimateTokens(text string) int { return (len(text) + 3) / 4 }

func getPrompt(path string, args []string, stdin io.Reader) (string, error) {
	if path == "" {
		prompt := strings.Join(args, " ")
		if strings.TrimSpace(prompt) == "" {
			return "", errors.New("provide a prompt or use --prompt-file")
		}
		if len(prompt) > 4<<20 {
			return "", errors.New("prompt must be at most 4 MiB")
		}
		return prompt, nil
	}
	if len(args) != 0 {
		return "", errors.New("choose either a positional prompt or --prompt-file")
	}
	input := stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer file.Close()
		input = file
	}
	data, err := io.ReadAll(io.LimitReader(input, (4<<20)+1))
	if err != nil {
		return "", err
	}
	if len(data) > 4<<20 || strings.TrimSpace(string(data)) == "" {
		return "", errors.New("prompt must contain text and be at most 4 MiB")
	}
	return string(data), nil
}

func routeCommand(ctx context.Context, command string, args []string, stdin io.Reader, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var options modelOptions
	var rules policy
	var task request
	var projectFlags projectOptions
	var files, answers stringsFlag
	addModelFlags(flags, &options)
	addPolicyFlags(flags, &rules)
	addProjectFlags(flags, &projectFlags)
	flags.StringVar(&rules.Name, "policy", "economy", "routing policy: economy or quality")
	flags.StringVar(&task.Category, "category", "", "task category: docs, code, or refactor (defaults to prompt classification)")
	flags.BoolVar(&task.Tools, "tools", true, "require tool calling")
	flags.BoolVar(&task.Image, "image", false, "require image input")
	flags.IntVar(&task.Output, "output-tokens", 1024, "expected output tokens per agent step")
	flags.IntVar(&task.Steps, "steps", 0, "estimated agent steps (0 uses the category default)")
	contextTokens := flags.Int("context-tokens", 4096, "estimated initial repository and tool context tokens")
	scorePath := flags.String("scores", "", "scorecard JSON from eval")
	session := flags.String("session", "", "resume this OpenCode session using the selected model")
	history := flags.Int("history-tokens", -1, "override estimated session history tokens (-1 reads OpenCode usage)")
	promptPath := flags.String("prompt-file", "", "read the prompt from a file or - for stdin")
	timeout := flags.Duration("timeout", 10*time.Minute, "command timeout")
	asJSON := flags.Bool("json", false, "emit JSON (OpenCode events on stdout for run)")
	dryRun := flags.Bool("dry-run", command == "route", "select models without invoking them")
	flags.Var(&files, "file", "attachment path relative to --dir, repeatable")
	var trackerPath string
	var executionName string
	var roleChoices roleModels
	var followUps, aiReview, showSteps bool
	if command == "plan" {
		flags.StringVar(&trackerPath, "track", "", "save a local task tracker to this path")
		flags.BoolVar(&followUps, "questions", false, "suggest optional follow-up questions")
		flags.BoolVar(&aiReview, "review", false, "review the prompt with a connected OpenCode model before planning")
		flags.Var(&answers, "answer", "supply a clarification as ID=VALUE, repeatable")
		flags.BoolVar(&showSteps, "show-steps", false, "show steps needed and cost without building")
		flags.BoolVar(&task.Implementation, "implementation", false, "plan an implementation and require observable changes when it runs")
		flags.StringVar(&executionName, "execution-preference", "", "task routing preference: economy, balanced, or performance")
		flags.StringVar(&roleChoices.Planning, "planning-model", "", "planning model ID, codex, or claude (empty uses Auto)")
		flags.StringVar(&roleChoices.Execution, "execution-model", "", "execution model ID, codex, or claude (empty uses Auto)")
		flags.StringVar(&roleChoices.Verification, "verification-model", "", "verification model ID, codex, or claude (empty uses Auto)")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if err := validatePolicy(rules); err != nil {
		return err
	}
	execution := executionPreference(executionName)
	if execution != "" && !execution.valid() {
		return errors.New("execution preference must be economy, balanced, or performance")
	}
	if *timeout <= 0 || *history < -1 || *history > 20_000_000 || *contextTokens < 0 || *contextTokens > 20_000_000 || task.Output < 1 || task.Output > 1_000_000 || task.Steps < 0 || task.Steps > 100 {
		return errors.New("invalid timeout or token estimate (steps must be between 0 and 100)")
	}
	prompt, err := getPrompt(*promptPath, flags.Args(), stdin)
	if err != nil {
		return err
	}
	autoCategory := task.Category == ""
	if task.Implementation {
		task.Category = "code"
		autoCategory = false
	} else if autoCategory {
		task.Category = classify(prompt)
	}
	if !validCategory(task.Category) {
		return errors.New("category must be docs, code, or refactor")
	}
	stepsOverride := task.Steps
	if task.Steps == 0 {
		task.Steps = defaultSteps(task.Category)
	}
	task.Input = *contextTokens
	for _, path := range files {
		file := path
		if !filepath.IsAbs(file) {
			file = filepath.Join(options.Directory, path)
		}
		info, err := os.Stat(file)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("attachment must be a regular file: %s", path)
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
			task.Image = true
			task.Input += 1024
		default:
			if info.Size() > 32<<20 {
				return fmt.Errorf("attachment is larger than 32 MiB: %s", path)
			}
			task.Input += int((info.Size() + 3) / 4)
		}
	}
	project, err := loadProjectContext(options.Directory, prompt+"\n"+strings.Join(answers, "\n"), projectFlags)
	if err != nil {
		return err
	}
	var questions []planQuestion
	if followUps || len(answers) > 0 {
		questions, err = suggestQuestions(prompt, task.Category, len(project.Targets) > 0 || len(projectFlags.Targets) > 0, followUps, answers)
		if err != nil {
			return err
		}
	}
	card, err := loadScores(*scorePath)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if *session != "" {
		if !sessionIDPattern.MatchString(*session) {
			return errors.New("session must be an OpenCode session ID beginning with ses_")
		}
		if *history < 0 {
			count, image, err := estimateSession(ctx, options, *session)
			if err != nil {
				return err
			}
			task.History = count
			task.Image = task.Image || image
		} else {
			task.History = *history
		}
		task.Input += task.History
	} else if *history != -1 {
		return errors.New("history-tokens requires --session")
	}
	models, err := loadModels(ctx, options, diagnostics)
	if err != nil {
		return err
	}
	if command == "plan" {
		if err := roleChoices.validateInventory(models); err != nil {
			return err
		}
		show := projectFlags.Show || trackerPath != ""
		var routing *routingReviewInput
		if execution != "" {
			rules.Name = "economy"
			routing = routingReviewFor(buildPlan(prompt, project, models, card, task, rules, stepsOverride, false, questions...), execution)
		}
		var review *promptReview
		if (aiReview || routing != nil || roleChoices.Planning != "") && !*dryRun {
			review, err = reviewPrompt(ctx, options, models, rules, prompt, questions, followUps, routing, roleChoices.Planning, diagnostics)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if roleChoices.Planning != "" {
					return fmt.Errorf("%w: %s could not review the brief: %v", errRoleModel, roleChoices.Planning, err)
				}
				fmt.Fprintf(diagnostics, "%s %v; using local planning.\n", consoleStyle(diagnostics, "1;33", "[REVIEW UNAVAILABLE]"), err)
			} else {
				if autoCategory {
					task.Category = review.Category
				}
				questions = reviewedQuestions(review, questions, followUps)
			}
		}
		plan := buildPlan(prompt, project, models, card, task, rules, stepsOverride, show, questions...)
		if routing != nil {
			var assignments map[string]string
			if review != nil {
				assignments = routing.eligibleAssignments(review.Assignments)
			}
			applyExecutionPreference(&plan, routingReviewFor(plan, execution), assignments)
		}
		if err := roleChoices.apply(&plan); err != nil {
			return err
		}
		if err := assignIndependentVerifier(&plan, roleChoices.Verification != ""); err != nil {
			return err
		}
		plan.Review = review
		if trackerPath != "" {
			if err := createTracker(ctx, trackerPath, options.Directory, files, plan); err != nil {
				return err
			}
			if !projectFlags.Show {
				for i := range plan.Steps {
					plan.Steps[i].Prompt = ""
				}
			}
		}
		if trackerPath != "" {
			fmt.Fprintf(diagnostics, "%s Saved tracker to %s\n", consoleStyle(diagnostics, "1;32", "[TRACKER]"), trackerPath)
		}
		if showSteps && !*asJSON {
			return printStepPreview(output, plan)
		}
		return printPlan(output, plan, *asJSON)
	}
	prompt = project.prompt(prompt)
	task.Input += estimateTokens(prompt)
	selected, routeErr := choose(models, card, task, rules)
	if project.Enabled {
		selected.Project = &project.projectInfo
	}
	if projectFlags.Show {
		selected.Prompt = prompt
	}
	isRun := command == "run" && !*dryRun
	decisionOutput := output
	if isRun {
		decisionOutput = diagnostics
	}
	if err := printDecision(decisionOutput, selected, *asJSON); err != nil {
		return err
	}
	if routeErr != nil || !isRun {
		return routeErr
	}

	runArgs := []string{}
	if *session != "" {
		runArgs = append(runArgs, "--session", *session)
	}
	if *asJSON {
		runArgs = append(runArgs, "--format", "json")
	}
	for _, path := range files {
		runArgs = append(runArgs, "--file", path)
	}
	cmd := runCommand(ctx, options.Executable, options.Directory, selected.Model.Model, prompt, runArgs...)
	cmd.Stdout, cmd.Stderr = output, diagnostics
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("OpenCode run failed: %w", err)
	}
	return nil
}

func printDecision(out io.Writer, result decision, asJSON bool) error {
	if asJSON {
		return writeJSON(out, result)
	}
	if result.Model != nil {
		m := result.Model
		fmt.Fprintf(out, "Selected %s for %s (%s)\n", m.Model, result.Request.Category, result.Policy)
		fmt.Fprintf(out, "Estimated cost $%.6f over %d steps · %s\n", m.USD, result.Request.Steps, m.Price)
		if m.PassRate != nil {
			fmt.Fprintf(out, "Measured pass rate %.0f%% over %d training attempts (%s)\n", *m.PassRate*100, m.Samples, result.Source)
		}
		fmt.Fprintln(out, result.Reason)
	}
	if result.Project != nil {
		fmt.Fprintf(out, "Project documents included: %d · deferred: %d\n", len(result.Project.Included), len(result.Project.Deferred))
	}
	if result.Prompt != "" {
		fmt.Fprintf(out, "\n%s\n", result.Prompt)
	}
	for _, other := range result.Candidates {
		if result.Model != nil && other.Model != result.Model.Model {
			fmt.Fprintf(out, "  alternative: %s ($%.6f estimated)\n", other.Model, other.USD)
		}
	}
	for _, excluded := range result.Excluded {
		fmt.Fprintf(out, "  excluded: %s (%s)\n", excluded.Model, excluded.Reason)
	}
	return nil
}

func evalCommand(ctx context.Context, args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	var options modelOptions
	rules := policy{Name: "economy"}
	addModelFlags(flags, &options)
	addPolicyFlags(flags, &rules)
	suitePath := flags.String("suite", "", "benchmark suite JSON")
	modelIDs := flags.String("models", "", "comma-separated OpenCode model IDs (required for live evaluation)")
	replayPath := flags.String("replay", "", "read recorded outcomes without running a model")
	live := flags.Bool("live", false, "run paid OpenCode evaluations")
	workers := flags.Int("jobs", 2, "maximum concurrent live runs")
	maxRuns := flags.Int("max-runs", 12, "maximum number of live runs")
	maxSpend := flags.Float64("max-estimated-spend", 0, "maximum estimated USD across live runs (0 disables the cap)")
	timeout := flags.Duration("timeout", 2*time.Minute, "timeout per live run")
	reportPath := flags.String("out", "", "write the benchmark report as JSON")
	scorePath := flags.String("scores-out", "", "write the training scorecard for routing")
	asJSON := flags.Bool("json", false, "print the full report as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *suitePath == "" || *live == (*replayPath != "") || (*live && *modelIDs == "") {
		return errors.New("provide --suite and either --replay or --live with --models")
	}
	if err := validatePolicy(rules); err != nil {
		return err
	}
	if *workers < 1 || *workers > 16 || *timeout <= 0 || *maxRuns < 1 || !nonnegative(*maxSpend) {
		return errors.New("invalid evaluation limits (jobs must be between 1 and 16)")
	}
	if *reportPath != "" && *scorePath != "" {
		reportAbsolute, _ := filepath.Abs(*reportPath)
		scoreAbsolute, _ := filepath.Abs(*scorePath)
		if reportAbsolute == scoreAbsolute {
			return errors.New("report and scorecard need different output paths")
		}
	}
	suite, err := readSuite(*suitePath)
	if err != nil {
		return err
	}
	models, err := loadModels(ctx, options, diagnostics)
	if err != nil {
		return err
	}
	models, err = filterModels(models, *modelIDs)
	if err != nil {
		return err
	}

	var jobs []evalJob
	total := 0.0
	for _, task := range suite.Cases {
		requirements := task.requirements()
		for _, m := range models {
			if compatibility(m, requirements) == "" {
				jobs = append(jobs, evalJob{Task: task, Model: m})
				total += estimate(m, requirements)
			}
		}
	}
	if len(jobs) == 0 {
		return errors.New("no selected model can run the benchmark cases")
	}

	var outcomes []outcome
	source := "replay"
	if *live {
		if len(jobs) > *maxRuns {
			return fmt.Errorf("benchmark needs %d runs, exceeding --max-runs %d", len(jobs), *maxRuns)
		}
		if *maxSpend > 0 && total > *maxSpend {
			return fmt.Errorf("benchmark estimates $%.6f, exceeding --max-estimated-spend", total)
		}
		fmt.Fprintf(diagnostics, "Running %d OpenCode evaluations (estimated $%.6f total).\n", len(jobs), total)
		outcomes = evaluate(ctx, jobs, evalOptions{options.Executable, filepath.Dir(*suitePath), *timeout, *workers}, diagnostics)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		source = "live"
	} else {
		outcomes, err = replay(*replayPath, jobs)
		if err != nil {
			return err
		}
	}

	report := makeReport(suite, models, outcomes, source, rules)
	if *reportPath != "" {
		if err := saveJSON(*reportPath, report); err != nil {
			return err
		}
	}
	if *scorePath != "" {
		if err := saveJSON(*scorePath, report.Scores); err != nil {
			return err
		}
	}
	if *asJSON {
		return writeJSON(output, report)
	}
	fmt.Fprintf(output, "Holdout results (%s)\n", source)
	for _, row := range append(report.Models, report.Policies...) {
		cost := "unavailable"
		if row.USDPerPass != nil {
			cost = fmt.Sprintf("$%.6f", *row.USDPerPass)
		}
		fmt.Fprintf(output, "  %-28s %d/%d passed, %d/%d attempted, %s per pass\n",
			row.Name, row.Passed, row.Attempts, row.Attempts, row.Cases, cost)
	}
	return nil
}

func filterModels(models []model, list string) ([]model, error) {
	if list == "" {
		return models, nil
	}
	available := make(map[string]model)
	for _, m := range models {
		available[m.ID] = m
	}
	selected := make([]model, 0)
	for _, name := range strings.Split(list, ",") {
		id := strings.TrimSpace(name)
		m, ok := available[id]
		if !ok {
			return nil, fmt.Errorf("unknown or duplicate model %q", id)
		}
		selected = append(selected, m)
		delete(available, id)
	}
	return selected, nil
}
