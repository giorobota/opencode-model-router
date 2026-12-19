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

`route` and `plan` select models locally by default. `plan --review` also requests an AI prompt review. `run` invokes `opencode run --model` with your existing OpenCode permissions. Use `--dry-run` to select models without invoking them or `--json` for structured output. `--prompt-file -` reads a prompt from stdin. OpenCode's project model inventory determines which models can be considered. The router overlays prices from Nebius's public catalog, caches them for 24 hours, and labels where prices came from. Account access is ultimately decided by Nebius when a run starts.

### Interactive terminal

Run `opencode-router` from any project folder to open the prompt. If the binary is outside your PATH, invoke it by its full path. Type a request to create a tracked plan, then use `/run-all` to run the plan or `/status` and `/run TASK` to run a specific task. A tracked run shows progress in the same terminal. Enter `/help` to see the commands or `/exit` to leave. Set `NO_COLOR=1` for plain labels.

Use `/build Create a runnable task manager with local persistence` to plan, implement, and verify an app in the folder where you started the router. The implementation runs with the saved OpenCode model assignments. The verification task checks the result and reports how to start the app. If a task fails, use `/status` to inspect the build and `/run-all` to resume it.

AI prompt review is on by default in the interactive session. Use `/review off` for local planning or `/review on` to turn it back on. The review sends the request and any supplied clarifications to a connected OpenCode model in a separate run with tool permissions denied. It summarizes the request, flags an ambiguity or a way to verify completion, and recommends a routing category. An explicit `--category` takes precedence. Review can incur provider charges. If review fails, the router explains the fallback and creates the plan locally.

Interactive plans are stored under your user configuration directory and reopened for the current project. If you created a tracker with `plan --track`, open it by entering `/use PATH`.

### Connect OptimusAI to a local workspace

See the [OptimusAI iOS setup](ios/README.md) for the Xcode project and Simulator instructions.

To build the native Mac app with Go and the Apple developer tools, then open it:

~~~sh
sh macos/build.sh
open bin/OptimusAI.app
~~~

Choose **Add Workspace** in the sidebar and pick a project folder. Add more folders and click a workspace to switch. OptimusAI remembers the folders and last selection, and each open workspace has its own plans, draft brief, and output console. Runs continue in the background while you view another workspace. OptimusAI starts the bundled router for each opened folder and uses the OpenCode installation and provider configuration already on your Mac. The iOS project can still connect manually to the loopback bridge from the Simulator.

Open **History** to browse plans and executed tasks for the selected workspace. It includes plans created in OptimusAI, interactive terminal plans, and the terminal's default tracker. Select **Run all** beside a plan to execute its unfinished tasks. Expand a plan and open a subtask's **Model** menu to choose an OpenCode model before running it.

Choose **Economy**, **Balanced**, or **Performance** under **Execution preference** before creating a plan. **Auto** uses the cheapest eligible planner and the [model-routing skill](.agents/skills/optimus-model-routing/SKILL.md) for assignments. Performance prefers DeepSeek V4 Pro for implementation when it is eligible. Expand **Models** to choose separate planning, execution, and verification models. Codex and Claude use their installed, authenticated CLIs. CLI plans support `--planning-model`, `--execution-model`, and `--verification-model`.

The verification step uses a different model from every implementation step. It completes only when the verifier reports a pass with evidence and the runner observes a successful check. **Run all** adds one repair task for the executor when verification fails, passes along the findings, and reruns independent verification. A second failure leaves verification open. Use `task reverify verify` to reopen a finished verification on an existing plan.

The dashboard shows unfinished plans and task steps in compact lists with three rows per page. Use **Steps** to preview a plan or **Run all** to execute it. The **Run plan** panel keeps the latest brief, task waves, models, progress, and recent output visible until the next run.

Use **Create plan** to review and adjust tasks before running them. **Build now** creates an implementation plan and starts it immediately. In Git workspaces, an implementation step that exits without changing project files is marked failed, and its reason appears in the output console.

The run console displays OpenCode tool errors as they happen. The bridge automatically retries each failed task at most once with \`nebius/openai/gpt-oss-120b\` and supplies the previous failure details. Set \`serve --recovery-model PROVIDER/MODEL\` to override it or \`--recovery-model off\` to disable it. If the automatic retry fails, use **Fix with another model** to choose a different model.

```sh
go build -o bin/opencode-router .
./bin/opencode-router serve --dir /path/to/workspace
```

Enter `http://127.0.0.1:8765` and the access token printed by the bridge in the companion's connection settings. The bridge issues a new token each time it starts. The iOS Simulator runs on the Mac and can use this loopback URL. A physical iPhone's loopback address belongs to the phone itself.

Run `opencode-router serve --help` for options. Use `--via codex` or `--via claude --native-model sonnet` to choose a native runner. Planning uses the local OpenCode model inventory by default and accepts the same `--providers`, `--opencode` and `--inventory` flags as the CLI. Runner authentication uses the Mac's existing CLI configuration.

Companion trackers are stored under `opencode-router/companion` in the user's configuration directory (`~/Library/Application Support` on macOS), in one private directory per workspace. Run all continues after the initiating HTTP request ends. Stop the bridge with Ctrl+C to cancel the current run and save its task state.

The companion sends `Authorization: Bearer TOKEN` on every request. Plan IDs identify the selected plan in the client. A status row's `state` is `pending`, `in progress`, `done`, or `failed`. JSON errors include an `error` message.

| Request | Response |
| --- | --- |
| `GET /v1/plans` | `200` with `workspace`, newest-first `plans` containing `id` and `objective`, and `active_plan_id` while a batch is running. |
| `POST /v1/plans` | Send `{"brief":"Describe the work"}` with a brief of up to 64 KiB. Returns `201` with the saved plan's status and a `Location` header. |
| `GET /v1/plans/{id}` | `200` with `id`, `objective`, and `status` containing counts and task rows with their waves. The response includes `active_plan_id` during a batch and `run_error` when the latest batch for this plan stopped with an error. |
| `POST /v1/plans/{id}/run-all` | `202` with `active_plan_id`. Poll the plan's status URL until `active_plan_id` is absent. Returns `409` if a batch is active or the plan is already complete. |
| `GET /v1/history` | `200` with saved plans, their source, and task status including attempts and execution times. |
| `POST /v1/history/{id}/run-all` | `202` after starting a saved plan from History. |
| `GET /v1/models` | `200` with OpenCode model IDs available for subtasks. |
| `PATCH /v1/history/{id}/tasks/{task}/model` | Send `{"model":"provider/model"}` to change the assigned model for a pending or failed OpenCode task. |
| `GET /v1/output` | `200` with the latest run's plan ID, active state, and up to 24 KiB of output. |

### Design and publish a site with Open Design

Start the [Open Design desktop app](https://github.com/nexu-io/open-design). The router discovers the stable macOS desktop daemon and uses Open Design's configured local agent. For other setups, pass `--daemon-url` or set `OD_DAEMON_URL` to a loopback URL. The default standalone address is `http://127.0.0.1:7456`.

```sh
./bin/opencode-router site status
./bin/opencode-router site design --name "Juniper Bakery" "Design a responsive bakery homepage"
./bin/opencode-router site publish --provider cloudflare-pages PROJECT_ID
```

The design command creates an Open Design project and prints its ID and local preview URL. Override the app's agent and model with `site design --agent AGENT --model MODEL BRIEF`. To design and deploy in one step, use `site design --publish "Design a responsive bakery homepage"`. Set up Vercel or Cloudflare Pages in Open Design before publishing. The router uses the app's saved credentials and prints the preview deployment URL and status. Deployment sends the selected project files to the provider.

In the interactive router, use `/site` to check the connection, `/site design BRIEF` to generate a site, `/site publish PROJECT_ID [PROVIDER]` to deploy an existing project, or `/site launch BRIEF` to do both.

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

`task run-all` runs unfinished tasks one at a time in wave order, skipping completed tasks. If a task fails or another task is already in progress, the batch stops. Run it again to retry the failed task and continue. The timeout applies to each task. To use a native runner for the whole plan, run `task --via codex run-all` or enter `/run-all codex`.

### Answer planning questions

Follow-up questions are off by default. Use `plan --questions` or `/questions on` to get suggestions. With AI review enabled, the model suggests questions specific to the request. Local planning uses built-in prompts. Use `/questions off` to turn suggestions back off in the current session. You can run ready tasks with questions still open.

Include a clarification directly with `plan --answer 'scope=Checkout only'`, or answer a question on a saved plan with:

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
