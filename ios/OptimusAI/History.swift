import SwiftUI

struct HistorySheet: View {
    @ObservedObject var workspace: Workspace
    var folder: URL? = nil
    @Environment(\.dismiss) private var dismiss
    @StateObject private var history = HistoryBrowser()

    var body: some View {
        NavigationStack {
            VStack(spacing: 0) {
                if let name = folder?.lastPathComponent ?? workspace.name {
                    Label(name, systemImage: "folder")
                        .font(.subheadline.weight(.medium))
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding([.top, .horizontal])
                    if let folder {
                        Text((folder.path as NSString).abbreviatingWithTildeInPath)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.horizontal)
                    }
                }
                Picker("History view", selection: $history.section) {
                    Text("Plans").tag(HistoryBrowser.Section.plans)
                    Text("Executed tasks").tag(HistoryBrowser.Section.tasks)
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .padding()

                if let message = history.actionError {
                    Text(message).font(.footnote).foregroundStyle(.orange)
                        .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal)
                }
                if let message = history.error, workspace.historyPlans.isEmpty {
                    ContentUnavailableView("Could not load history", systemImage: "clock.badge.exclamationmark",
                                           description: Text(message))
                } else if workspace.historyPlans.isEmpty && history.loading {
                    ProgressView().frame(maxHeight: .infinity)
                } else if history.section == .plans {
                    planList
                } else {
                    executedTaskList
                }
            }
            .navigationTitle("History")
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Done") { dismiss() }
                }
                ToolbarItem {
                    Button {
                        Task { await history.load(from: workspace) }
                    } label: {
                        Label("Refresh history", systemImage: "arrow.clockwise")
                    }
                    .disabled(history.loading)
                }
            }
            .task { await history.monitor(workspace) }
            .task { await history.loadModels(from: workspace) }
        }
        #if os(macOS)
        .frame(minWidth: 580, minHeight: 440)
        #endif
    }

    private var planList: some View {
        List(workspace.historyPlans) { plan in
            DisclosureGroup {
                if plan.objective.contains("\n") {
                    Text(plan.objective).font(.subheadline).textSelection(.enabled)
                }
                ForEach(plan.status.steps ?? []) { task in
                    HStack {
                        taskRow(task)
                        Spacer(minLength: 12)
                        if !history.models.isEmpty && (task.state == "pending" || task.state == "failed") {
                            modelMenu(plan, task)
                        }
                    }
                    .accessibilityElement(children: .contain)
                }
            } label: {
                HStack(alignment: .top) {
                    VStack(alignment: .leading, spacing: 4) {
                        Text(plan.title).font(.headline).lineLimit(2)
                        HStack {
                            Text(plan.source == "terminal" ? "Terminal" : "App")
                            Text("\(plan.status.done) / \(plan.status.steps?.count ?? 0) complete")
                            if let updated = historyDate(plan.updatedAt) {
                                Text(updated, format: .dateTime.month().day().hour().minute())
                            }
                        }
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        if let message = plan.runError {
                            Text(message).font(.caption).foregroundStyle(.orange)
                        }
                    }
                    Spacer()
                    if plan.active == true || plan.canRun {
                        Button {
                            Task { await history.run(plan, in: workspace) }
                        } label: {
                            Label(plan.active == true ? "Running…" : "Run all", systemImage: "play.fill")
                        }
                        .buttonStyle(.bordered)
                        .disabled(history.changing || workspace.activePlanID != nil || !plan.canRun)
                        .accessibilityLabel("Run all tasks in \(plan.title)")
                    }
                }
                .accessibilityElement(children: .contain)
            }
        }
        .overlay {
            if workspace.historyPlans.isEmpty {
                ContentUnavailableView("No saved plans", systemImage: "list.bullet.rectangle")
            }
        }
        .refreshable { await history.load(from: workspace) }
    }

    private func modelMenu(_ plan: HistoryPlan, _ task: PlanTask) -> some View {
        Menu {
            ForEach(history.models, id: \.self) { model in
                Button {
                    Task { await history.choose(model, plan: plan, task: task, in: workspace) }
                } label: {
                    if model == task.model {
                        Label(model, systemImage: "checkmark")
                    } else {
                        Text(model)
                    }
                }
            }
        } label: {
            Label("Model", systemImage: "cpu")
        }
        .disabled(history.changing || plan.active == true || workspace.activePlanID == plan.id)
        .accessibilityLabel("Choose model for \(task.task)")
    }

    private var executedTaskList: some View {
        let executions = HistoryBrowser.executions(in: workspace.historyPlans)
        return List(executions) { row in
            VStack(alignment: .leading, spacing: 4) {
                taskRow(row.task)
                Text(row.plan.title).font(.caption).foregroundStyle(.secondary)
            }
        }
        .overlay {
            if executions.isEmpty {
                ContentUnavailableView("No executed tasks", systemImage: "checkmark.circle")
            }
        }
        .refreshable { await history.load(from: workspace) }
    }

    private func taskRow(_ task: PlanTask) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(task.task)
            Text("Wave \(task.wave)  ·  \(task.statusLabel)")
                .font(.caption)
                .foregroundStyle(.secondary)
            if let model = task.model, task.attempt == 0 || task.state == "failed" {
                Text(model).font(.caption).foregroundStyle(.secondary)
            }
            if task.attempt > 0 {
                HStack {
                    Text("Attempts \(task.attempt)")
                    if let runner = task.runner { Text(runner) }
                    if let date = historyDate(task.finishedAt ?? task.startedAt) {
                        Text(date, format: .dateTime.month().day().hour().minute())
                    }
                }
                .font(.caption)
                .foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, 4)
    }
}

@MainActor
private final class HistoryBrowser: ObservableObject {
    enum Section { case plans, tasks }

    struct Execution: Identifiable {
        let plan: HistoryPlan
        let task: PlanTask
        var id: String { "\(plan.id)/\(task.id)" }
        var date: Date { historyDate(task.finishedAt ?? task.startedAt) ?? .distantPast }
    }

    @Published var section: Section = .plans
    @Published private(set) var loading = false
    @Published private(set) var error: String?
    @Published private(set) var actionError: String?
    @Published private(set) var changing = false
    @Published private(set) var models: [String] = []

    static func executions(in plans: [HistoryPlan]) -> [Execution] {
        plans.flatMap { plan in
            (plan.status.steps ?? []).filter { $0.attempt > 0 || $0.state != "pending" }
                .map { Execution(plan: plan, task: $0) }
        }.sorted { $0.date > $1.date }
    }

    func load(from workspace: Workspace) async {
        guard !loading else { return }
        loading = true
        defer { loading = false }
        do {
            try await workspace.refreshHistory()
            error = nil
        } catch {
            if !Task.isCancelled { self.error = error.localizedDescription }
        }
    }

    func monitor(_ workspace: Workspace) async {
        await load(from: workspace)
        while !Task.isCancelled {
            do { try await Task.sleep(for: .seconds(2)) } catch { return }
            if workspace.activePlanID != nil || workspace.historyPlans.contains(where: {
                $0.active == true || $0.status.steps?.contains { $0.state == "in progress" } == true
            }) {
                await load(from: workspace)
            }
        }
    }

    func loadModels(from workspace: Workspace) async {
        do {
            models = try await workspace.taskModels()
        } catch {
            if !Task.isCancelled { actionError = error.localizedDescription }
        }
    }

    func run(_ plan: HistoryPlan, in workspace: Workspace) async {
        await change(in: workspace) { try await workspace.runHistory(plan.id) }
    }

    func choose(_ model: String, plan: HistoryPlan, task: PlanTask, in workspace: Workspace) async {
        await change(in: workspace) { try await workspace.chooseModel(plan: plan.id, task: task.id, model: model) }
    }

    private func change(in workspace: Workspace, action: () async throws -> Void) async {
        guard !changing else { return }
        changing = true
        defer { changing = false }
        do {
            try await action()
            actionError = nil
        } catch {
            actionError = error.localizedDescription
        }
        await load(from: workspace)
    }
}

extension HistoryPlan {
    var title: String {
        objective.split(whereSeparator: \.isNewline).first.map(String.init)
            ?? status.steps?.first?.task ?? "Untitled plan"
    }

    var canRun: Bool {
        guard active != true, let steps = status.steps else { return false }
        return steps.contains { $0.state == "pending" || $0.state == "failed" }
            && !steps.contains { $0.state == "in progress" }
    }

    var hasUnfinishedTasks: Bool { (status.steps ?? []).contains { $0.state != "done" } }
}

struct DashboardRunConsole: View {
    @ObservedObject var workspace: Workspace
    let output: RunOutput
    let plan: HistoryPlan?
    @StateObject private var retry = RetryModels()

    private var failedTask: PlanTask? {
        guard !output.active else { return nil }
        return plan?.status.steps?.first { $0.state == "failed" }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text("Run plan").font(.headline).accessibilityAddTraits(.isHeader)
                Spacer()
                if output.active { Text("Running…").font(.caption).foregroundStyle(.secondary) }
                if let plan {
                    Text("\(plan.status.done) / \(plan.status.steps?.count ?? 0) complete")
                        .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                }
            }
            if let plan {
                Text(plan.title).font(.subheadline.weight(.semibold)).lineLimit(3)
                if !plan.objective.isEmpty && (plan.objective != plan.title || plan.objective.count > 110) {
                    DisclosureGroup("Full brief") {
                        Text(plan.objective).font(.subheadline).textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .font(.caption)
                }
                ProgressView(value: Double(plan.status.done), total: Double(max(plan.status.steps?.count ?? 0, 1)))
                    .accessibilityLabel("Completed tasks in latest run")
                PlanWaveBreakdown(steps: plan.status.steps ?? [])
                    .id(plan.id)
                if let failedTask {
                    retryPicker(plan: plan, task: failedTask)
                }
            }
            Text("Run output").font(.subheadline.weight(.semibold)).accessibilityAddTraits(.isHeader)
            ScrollViewReader { scroll in
                ScrollView {
                    VStack(alignment: .leading, spacing: 0) {
                        Text(output.text.isEmpty ? "Waiting for task output…" : output.text)
                            .font(.system(.caption, design: .monospaced))
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                        Color.clear.frame(height: 1).id("output-end")
                    }
                    .padding(10)
                }
                .frame(height: 148)
                .background(.black.opacity(0.26), in: RoundedRectangle(cornerRadius: 8))
                .onAppear { scroll.scrollTo("output-end", anchor: .bottom) }
                .onChange(of: output.text) { _, _ in scroll.scrollTo("output-end", anchor: .bottom) }
            }
        }
        .padding(13)
        .background(.quaternary.opacity(0.35), in: RoundedRectangle(cornerRadius: 12))
        .task(id: failedTask?.id) {
            if failedTask != nil { await retry.load(from: workspace) }
        }
    }

    @ViewBuilder
    private func retryPicker(plan: HistoryPlan, task: PlanTask) -> some View {
        let priorModel = task.runner.map { String($0.dropFirst("opencode/".count)) } ?? task.model
        let choices = retry.models.filter { $0 != priorModel }
        if !choices.isEmpty {
            Menu {
                ForEach(choices, id: \.self) { model in
                    Button(model) {
                        Task { await workspace.retryWithModel(plan: plan.id, task: task.id, model: model) }
                    }
                }
            } label: {
                Label(task.independentVerification == true ? "Verify with another model" : "Fix with another model",
                      systemImage: "arrow.trianglehead.clockwise")
            }
            .disabled(workspace.busy || workspace.activePlanID != nil)
        } else if let message = retry.error {
            Text(message).font(.caption).foregroundStyle(.orange)
        }
    }
}

@MainActor
private final class RetryModels: ObservableObject {
    @Published private(set) var models: [String] = []
    @Published private(set) var error: String?

    func load(from workspace: Workspace) async {
        do {
            models = try await workspace.taskModels()
            error = nil
        } catch {
            if !Task.isCancelled { self.error = error.localizedDescription }
        }
    }
}

extension PlanTask {
    var statusLabel: String {
        switch state {
        case "in progress": "Running"
        case "done": "Done"
        case "failed": "Failed"
        case "pending": ready ? "Ready" : "Waiting"
        default: state.capitalized
        }
    }

    var modelDescription: String {
        if let runner {
            let parts = runner.split(separator: "/", maxSplits: 1)
            if parts.count == 2 { return "Model \(parts[1])" }
            return "\(runner) · default model"
        }
        return model.map { "Model \($0)" } ?? "Model unassigned"
    }
}

private func historyDate(_ value: String?) -> Date? {
    guard let value else { return nil }
    return (try? Date.ISO8601FormatStyle(includingFractionalSeconds: true).parse(value))
        ?? (try? Date.ISO8601FormatStyle().parse(value))
}
