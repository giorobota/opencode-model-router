# OpenCode Model Router

A Go CLI for choosing models, planning work, and tracking coding-agent runs. It uses the providers already connected in OpenCode, including Nebius Token Factory, and can run tracked tasks with the locally authenticated Codex and Claude Code CLIs. It requires no third-party Go packages.

- **Economy** picks the cheapest compatible model that meets the measured quality threshold. Without sufficient evaluation data, it labels the selection provisional.
- **Quality** picks the best measured pass rate among models within the estimated budget. It requires a scorecard with enough samples for the task category.
- **Plan** suggests smaller tasks, routes each one, and shows which steps can run together. Read-only inspection can happen in parallel. Edits and verification carry explicit dependencies.

## Build and use

From this repository, with Go 1.22 or later and OpenCode on your PATH:

```sh
go build -o bin/opencode-router .
./bin/opencode-router route --dir /path/to/project "Explain how requests reach the checkout service"
./bin/opencode-router plan --dir /path/to/project --target engine --show-prompt \
  "Refactor checkout pricing across the order and inventory modules"
./bin/opencode-router run --dir /path/to/project --budget 0.05 "Explain the checkout flow"
```

`route` and `plan` only select models. `run` invokes `opencode run --model` with your existing OpenCode permissions. Use `run --dry-run` to preview a run or `--json` for structured output. `--prompt-file -` reads a prompt from stdin. OpenCode's project model inventory determines which models can be considered. The router overlays prices from Nebius's public catalog, caches them for 24 hours, and labels where prices came from. Account access is ultimately decided by Nebius when a run starts.

### Interactive terminal

Run `opencode-router` from any project folder to open the prompt. If the binary is outside your PATH, invoke it by its full path. Type a request to create a tracked plan, then use `/status`, `/run TASK`, or `/answer ID RESPONSE`. A tracked run shows progress in the same terminal. Use `/exit` to leave.

Interactive plans are stored under your user configuration directory and reopened for the current project. If you created a tracker with `plan --track`, open it by entering `/use PATH`.

### Codex, Claude, and additional OpenCode providers

Use OpenCode's `/connect` to configure a provider first. You can route among connected providers with:

```sh
opencode-router route --providers nebius,openai,anthropic,claude-agent \
  "Explain how requests reach the checkout service"
```

In the interactive prompt, enter `/providers nebius,openai,anthropic,claude-agent` for subsequent plans. The router skips providers that expose no models in the current project. OpenAI includes the Codex models available through your OpenCode connection. Claude can come from the Anthropic provider or the Claude Agent integration where your OpenCode version supports it.

If you already sign in through the standalone Codex or Claude Code CLI, run a tracked task directly:

```sh
opencode-router task --via codex run inspect-code
opencode-router task --via claude --native-model sonnet run inspect-decisions
```

From the prompt, the equivalent is `/run inspect-code codex` or `/run inspect-decisions claude sonnet`. Native runners use their configured default model unless you provide an override. Their subscription usage stays separate from the router's API-price estimates. For a tracked task with attached files, use the OpenCode runner.

### Project instructions and ADRs

By default the router wraps the task with scoped `AGENTS.md` and `CLAUDE.md` instructions, project documentation, and current ADRs. It looks for decisions in directories such as `docs/adr/`, `docs/adrs/`, and `docs/decisions/`. Explicit paths in the prompt and `--target` add narrower scopes. Use repeatable `--doc` flags to include other Markdown files. The wrapper lists docs left outside the embedding budget so the agent can consult relevant ones. Use `--show-prompt` to inspect it locally or `--wrap=false` to pass your prompt unchanged.

A plan shows model assignments, dependency IDs, and what each step should hand back. To run parallel work in OpenCode, use separate sessions or configured subagents. Give each child its wrapped prompt and the outputs it depends on. Use separate worktrees for concurrent write tasks.

### Track a plan

```sh
./bin/opencode-router plan --dir /path/to/project --track .opencode-router/plan.json \
  "Refactor checkout pricing and verify the changes"
./bin/opencode-router status
./bin/opencode-router task run inspect-decisions
```

`status` shows pending tasks, which are ready, what each pending task is waiting for, and the in-progress, done, and failed counts. During `task run`, the current terminal shows a live progress line alongside OpenCode output. Use `status --watch` whenever you want to follow the full task list, or `status --json` for scripts. With a custom tracker path, pass `--track PATH` to `status`, `task`, and `answer`.

`task run` uses the saved model and wrapped prompt, requires completed dependencies, and records whether OpenCode finished successfully. A failed task can be retried. Use `task start ID` and `task done ID` for work performed elsewhere, or `task --note "Reason" fail ID` to record a failed or interrupted task. Add a handoff with `task --note "Findings for the next step" done ID`. Its dependent tasks receive the note when they run. The tracker is local and contains wrapped project prompts.

### Answer planning questions

`plan` suggests optional follow-up questions when scope, validation, compatibility, or a performance target could use clarification. Include answers when generating a plan with `--answer 'scope=Checkout only'`, or update a tracked plan with:

```sh
./bin/opencode-router answer compatibility "Keep the existing public HTTP API."
```

Use the question IDs shown in the plan or by `status`. Tracked runs use the latest answers when their prompts are assembled.

### Switch models in a session

```sh
opencode session list
./bin/opencode-router run --session ses_yourid --category code \
  "Continue from the agreed checkout design and add tests"
```

The router estimates the current conversation size from a sanitized OpenCode session export, then chooses a model with enough context and passes the same session ID back to OpenCode. `--history-tokens` can override the estimate. OpenCode carries the conversation or its compacted form across models. Prompt-cache entries are model/provider-specific. Model selection happens for each invocation.

### Cross-tool handoffs

Within an OpenCode session, switching models can reuse OpenCode's conversation history. For a fresh Codex or Claude Code session, the router sends the saved task prompt, repository instructions and ADRs, user clarifications, and completed dependency notes. Each tool manages its own sessions and prompt cache.

Export the same task as a portable brief to continue manually in another tool:

```sh
opencode-router handoff --out .opencode-router/checkout-handoff.md implement
```

The Markdown brief contains the objective, task, workspace, relevant document paths, dependency notes, and clarifications. Use `--include-prompt` if the recipient needs the full saved prompt and embedded documents. Treat a handoff like project source when deciding where to share it.

### Add a runner

Register a `runnerAdapter` in [runners.go](runners.go). An adapter receives the workspace, wrapped prompt, optional model override, read-only intent, attachments, and output format, then builds its CLI command. The shared task lifecycle handles progress, cancellation, and tracker updates. Model discovery and pricing for OpenCode stay in [catalog.go](catalog.go) and [opencode.go](opencode.go). Add a fake-executable test for the new command and its prompt handling before connecting a paid provider.

## Evaluate the routing policy

The included example uses a fictional pricing catalog and synthetic replay outcomes:

```sh
./bin/opencode-router eval --inventory examples/inventory.json --suite examples/suite.json \
  --replay examples/replay.json --out results/demo-report.json --scores-out results/demo-scores.json
./bin/opencode-router route --inventory examples/inventory.json --scores results/demo-scores.json \
  --policy quality --category code "Add a regression test"
```

For a live benchmark, supply `--suite`, `--live`, and `--models` with the comma-separated IDs shown by `opencode models nebius`. Use `--max-runs` to cap the number of paid invocations, `--max-estimated-spend` to limit the estimated cost, and `--jobs` to control parallel evaluations. Live progress reports pending, in-progress, passed, and failed runs to stderr. Each run gets a fresh temporary fixture and checks the resulting text or files against the suite. The report builds model scores from training cases only and compares both policies with cheapest-model and highest-scoring-model baselines on holdout cases. It reports pass rate, latency, and cost per pass when OpenCode supplies cost data for all compared runs.

Cost estimates reserve room for model output and account for context being sent across multiple calls. Set `--context-tokens`, `--output-tokens`, and `--steps` for a workload with known requirements. Actual token use, prompt caching, and billing can differ from the estimate.

## Tests

```sh
go test -race ./...
go vet ./...
```

The tests use a fake OpenCode process and a local HTTP fixture. The live routing command can check your configured models and public prices without running inference.

## References

- [OpenCode model selection](https://opencode.ai/docs/models/)
- [OpenCode agents](https://opencode.ai/docs/agents/)
- [OpenCode context compaction](https://opencode.ai/docs/compaction/)
- [Nebius Token Factory setup for OpenCode](https://dev.nebius.com/cookbook/opencode-nebius-token-factory)
