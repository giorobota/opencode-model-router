import SwiftUI
#if os(macOS)
import AppKit
#endif

@main
struct OptimusAIApp: App {
    #if os(macOS)
    @NSApplicationDelegateAdaptor(MacApplicationDelegate.self) private var lifecycle
    #else
    @StateObject private var phoneWorkspace = Workspace()
    #endif

    var body: some Scene {
        #if os(macOS)
        Window("OptimusAI", id: "workspace") {
            MacWorkspaces(store: lifecycle.workspaces)
                .preferredColorScheme(.dark)
                .frame(minWidth: 800, minHeight: 530)
                .background(MacWindowCloseGuard(lifecycle: lifecycle))
        }
        .defaultSize(width: 1170, height: 710)
        #else
        WindowGroup {
            Dashboard(workspace: phoneWorkspace)
                .preferredColorScheme(.dark)
        }
        #endif
    }
}

private let canvas = Color(red: 16 / 255, green: 18 / 255, blue: 16 / 255)
private let surface = Color(red: 25 / 255, green: 28 / 255, blue: 24 / 255)
private let ink = Color(red: 243 / 255, green: 244 / 255, blue: 238 / 255)
private let muted = Color(red: 163 / 255, green: 169 / 255, blue: 157 / 255)
private let outlineColor = Color(red: 52 / 255, green: 57 / 255, blue: 49 / 255)
private let lime = Color(red: 200 / 255, green: 251 / 255, blue: 98 / 255)

struct Dashboard: View {
    @ObservedObject var workspace: Workspace
    @AppStorage("executionPreference") private var executionPreference = "balanced"
    @AppStorage("planningModel") private var planningModel = ""
    @AppStorage("executionModel") private var executionModel = ""
    @AppStorage("verificationModel") private var verificationModel = ""
    #if os(macOS)
    @EnvironmentObject private var localBridge: MacWorkspaceSession
    #else
    @State private var showingConnection = false
    #endif
    @FocusState private var editingBrief: Bool
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        #if os(macOS)
        GeometryReader { geometry in
            ScrollView {
                VStack(alignment: .leading, spacing: 20) {
                    header
                    statusMessages
                    if geometry.size.width >= 820 {
                        HStack(alignment: .top, spacing: 24) {
                            composer.frame(width: 300).disabled(localBridge.starting)
                            queue.frame(maxWidth: .infinity, alignment: .leading).disabled(localBridge.starting)
                        }
                    } else {
                        composer.disabled(localBridge.starting)
                        queue.disabled(localBridge.starting)
                    }
                }
                .padding(24)
                .frame(maxWidth: 1280)
                .frame(maxWidth: .infinity)
            }
            .background(canvas)
        }
        .foregroundStyle(ink)
        .tint(lime)
        .refreshable { await workspace.refresh() }
        .task(id: scenePhase) {
            if scenePhase == .active { await workspace.refresh() }
        }
        .sheet(isPresented: $workspace.showingHistory) {
            HistorySheet(workspace: workspace, folder: localBridge.url)
                .id(workspace.connectionID)
        }
        #else
        ScrollView {
            VStack(alignment: .leading, spacing: 22) {
                header
                statusMessages
                composer
                queue
            }
            .frame(maxWidth: 560)
            .padding(.horizontal, 22)
            .padding(.vertical, 16)
            .frame(maxWidth: .infinity)
        }
        .scrollDismissesKeyboard(.interactively)
        .refreshable { await workspace.refresh() }
        .background(canvas.ignoresSafeArea())
        .foregroundStyle(ink)
        .tint(lime)
        .task(id: scenePhase) {
            if scenePhase == .active { await workspace.monitor() }
        }
        .sheet(isPresented: $showingConnection) {
            ConnectionSheet(workspace: workspace)
        }
        .sheet(isPresented: $workspace.showingHistory) {
            HistorySheet(workspace: workspace)
                .id(workspace.connectionID)
        }
        #endif
    }

    @ViewBuilder
    private var statusMessages: some View {
        #if os(macOS)
        if let message = localBridge.error {
            Text(message)
                .font(.footnote)
                .foregroundStyle(.orange)
                .textSelection(.enabled)
        }
        #endif
        if let error = workspace.error {
            Text(error)
                .font(.footnote)
                .foregroundStyle(.orange)
                .textSelection(.enabled)
        }
    }

    private var header: some View {
        VStack(spacing: 14) {
            HStack(spacing: 10) {
                Image(systemName: "point.3.connected.trianglepath.dotted")
                    .font(.title2)
                    .foregroundStyle(lime)
                    .frame(width: 44, height: 44)
                    .background(surface, in: RoundedRectangle(cornerRadius: 12))
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 3) {
                    Text("OptimusAI").font(.title2.bold()).accessibilityAddTraits(.isHeader)
                    Text(workspace.name ?? "Local task router").font(.caption).foregroundStyle(muted)
                }
                Spacer(minLength: 4)
                Button {
                    workspace.showingHistory = true
                } label: {
                    #if os(macOS)
                    Label("History", systemImage: "clock.arrow.circlepath")
                    #else
                    Image(systemName: "clock.arrow.circlepath").frame(width: 44, height: 44)
                    #endif
                }
                .disabled(!workspace.configured)
                .accessibilityLabel("Plan and task history")
                #if os(macOS)
                if localBridge.error != nil {
                    Button {
                        localBridge.start()
                    } label: {
                        Label("Reconnect", systemImage: "arrow.clockwise")
                    }
                    .buttonStyle(.bordered)
                    .disabled(localBridge.starting)
                }
                #else
                Button {
                    showingConnection = true
                } label: {
                    Image(systemName: "gearshape")
                        .frame(width: 44, height: 44)
                }
                .disabled(workspace.busy)
                .accessibilityLabel("Connection settings")
                #endif
            }
            if !workspace.configured {
                #if os(macOS)
                Text(localBridge.starting ? "Connecting to \(localBridge.url.lastPathComponent)…" : "Workspace disconnected")
                    .font(.subheadline)
                    .foregroundStyle(muted)
                    .frame(maxWidth: .infinity, alignment: .leading)
                #else
                Button("Connect to bridge") { showingConnection = true }
                    .buttonStyle(ActionStyle(primary: false))
                #endif
            }
            Divider().overlay(outlineColor)
        }
    }

    private var composer: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("Task brief").font(.title3.bold()).accessibilityAddTraits(.isHeader)
            VStack(alignment: .trailing, spacing: 4) {
                TextField("What should the router work on?", text: $workspace.brief, axis: .vertical)
                    .lineLimit(3...7)
                    .focused($editingBrief)
                    .accessibilityLabel("Task brief")
                Text("\(workspace.brief.utf8.count) / \(Workspace.briefLimit) bytes")
                    .font(.caption2.monospaced())
                    .foregroundStyle(workspace.brief.utf8.count > Workspace.briefLimit ? .orange : muted)
            }
            .padding(13)
            .background(surface, in: RoundedRectangle(cornerRadius: 14))
            .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(outlineColor))
            Picker("Execution preference", selection: $executionPreference) {
                Text("Economy").tag("economy")
                Text("Balanced").tag("balanced")
                Text("Performance").tag("performance")
            }
            .disabled(workspace.creating)
            DisclosureGroup("Models") {
                VStack(alignment: .leading, spacing: 8) {
                    rolePicker("Planning", selection: $planningModel)
                    rolePicker("Execution", selection: $executionModel)
                    rolePicker("Verification", selection: $verificationModel)
                }
                .padding(.top, 6)
                .task(id: workspace.connectionID) { await workspace.loadModelChoices() }
            }
            .disabled(workspace.creating)
            HStack(spacing: 8) {
                Button {
                    editingBrief = false
                    Task { await workspace.create(executionPreference: executionPreference, models: roleModels) }
                } label: {
                    Label(workspace.creating && !workspace.building ? "Planning…" : "Create plan", systemImage: "list.bullet.rectangle")
                }
                .buttonStyle(ActionStyle(primary: false))
                .disabled(!workspace.canCreate)
                Button {
                    editingBrief = false
                    Task { await workspace.create(implementation: true, executionPreference: executionPreference, models: roleModels) }
                } label: {
                    Label(workspace.building ? "Starting…" : "Build now", systemImage: "play.fill")
                }
                .buttonStyle(ActionStyle(primary: true))
                .disabled(!workspace.canCreate || workspace.activePlanID != nil)
            }
        }
    }

    private var roleModels: RoleModels {
        RoleModels(planning: planningModel, execution: executionModel, verification: verificationModel)
    }

    private func rolePicker(_ title: String, selection: Binding<String>) -> some View {
        Picker(title, selection: selection) {
            Text("Auto").tag("")
            ForEach(["codex", "claude"], id: \.self) { id in
                Text(workspace.availableModels.contains(id) ? RoleModels.label(for: id) : "\(RoleModels.label(for: id)) unavailable")
                    .tag(id)
                    .disabled(!workspace.availableModels.contains(id))
            }
            if !selection.wrappedValue.isEmpty && !["codex", "claude"].contains(selection.wrappedValue)
                && !workspace.availableModels.contains(selection.wrappedValue) {
                Text(selection.wrappedValue).tag(selection.wrappedValue)
            }
            ForEach(workspace.availableModels.filter { $0 != "codex" && $0 != "claude" }, id: \.self) { id in
                Text(id).tag(id)
            }
        }
    }

    private var queue: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let output = workspace.runOutput, output.planID != nil {
                DashboardRunConsole(workspace: workspace, output: output, plan: workspace.latestRunPlan)
            }
            HStack {
                Text("Unfinished plans").font(.title3.bold()).accessibilityAddTraits(.isHeader)
                Spacer()
                if workspace.configured {
                    Button {
                        Task { await workspace.refresh() }
                    } label: {
                        Image(systemName: "arrow.clockwise").frame(width: 44, height: 44)
                    }
                    .disabled(workspace.busy)
                    .accessibilityLabel("Refresh plans and status")
                }
            }
            if !workspace.unfinishedPlans.isEmpty {
                unfinishedPlans
            } else if workspace.configured && workspace.name != nil {
                Text("No unfinished plans")
                    .font(.subheadline)
                    .foregroundStyle(muted)
            }
            if let preview = workspace.previewPlan, preview.id != workspace.latestRunPlan?.id {
                Text(preview.title).font(.headline).lineLimit(2)
                PlanWaveBreakdown(steps: preview.status.steps ?? []).id(preview.id)
            }
        }
    }

    private var unfinishedPlans: some View {
        DashboardPages(items: workspace.unfinishedPlans, label: "plans") { page in
            ForEach(page) { plan in
                HStack(alignment: .center, spacing: 10) {
                    VStack(alignment: .leading, spacing: 4) {
                        Text(plan.title).font(.subheadline.weight(.semibold)).lineLimit(2)
                        Text("\(plan.status.done) / \(plan.status.steps?.count ?? 0) complete")
                            .font(.caption.monospacedDigit()).foregroundStyle(muted)
                    }
                    Spacer()
                    Button {
                        workspace.previewPlanID = workspace.previewPlanID == plan.id ? nil : plan.id
                    } label: {
                        Text(workspace.previewPlanID == plan.id ? "Hide steps" : "Steps")
                    }
                    .buttonStyle(.bordered)
                    .accessibilityLabel("Show steps in \(plan.title)")
                    Button {
                        Task { await workspace.runQueuedPlan(plan.id) }
                    } label: {
                        Label(plan.active == true ? "Running…" : "Run all",
                              systemImage: plan.active == true ? "clock" : "play.fill")
                    }
                    .buttonStyle(.bordered)
                    .disabled(!plan.canRun || workspace.busy || workspace.activePlanID != nil)
                    .accessibilityLabel("Run all tasks in \(plan.title)")
                }
                .padding(12)
                .background(surface, in: RoundedRectangle(cornerRadius: 12))
            }
        }
    }
}

struct PlanWaveBreakdown: View {
    let steps: [PlanTask]

    var body: some View {
        let ordered = steps.sorted { $0.wave < $1.wave }
        DashboardPages(items: ordered, label: "tasks") { page in
            let waves = Dictionary(grouping: page, by: \.wave)
            ForEach(waves.keys.sorted(), id: \.self) { wave in
                VStack(alignment: .leading, spacing: 0) {
                    Text("Wave \(wave)")
                        .font(.caption.monospaced().weight(.semibold))
                        .foregroundStyle(lime)
                        .accessibilityAddTraits(.isHeader)
                        .padding(12)
                    ForEach(waves[wave, default: []]) { task in
                        Divider().overlay(outlineColor)
                        TaskRow(task: task)
                    }
                }
                .background(surface, in: RoundedRectangle(cornerRadius: 14))
                .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(outlineColor))
            }
        }
    }
}

private struct DashboardPages<Item, Content: View>: View {
    let items: [Item]
    let label: String
    @ViewBuilder let content: ([Item]) -> Content

    @StateObject private var selection = DashboardPageSelection()
    private let pageSize = 3

    var body: some View {
        let last = max(0, (items.count - 1) / pageSize)
        let page = min(selection.index, last)
        let start = min(page * pageSize, items.count)
        let end = min(start + pageSize, items.count)
        let range = end == start + 1 ? "\(end)" : "\(start + 1)–\(end)"
        VStack(alignment: .leading, spacing: 8) {
            content(Array(items[start..<end]))
            if last > 0 {
                HStack(spacing: 10) {
                    Text("\(range) of \(items.count) \(label)")
                        .font(.caption.monospacedDigit()).foregroundStyle(muted)
                    Spacer()
                    Button { selection.index = page - 1 } label: { Image(systemName: "chevron.left") }
                        .disabled(page == 0)
                        .accessibilityLabel("Previous \(label)")
                    Button { selection.index = page + 1 } label: { Image(systemName: "chevron.right") }
                        .disabled(page == last)
                        .accessibilityLabel("Next \(label)")
                }
                .buttonStyle(.bordered)
            }
        }
        .onChange(of: last) { _, limit in selection.index = min(selection.index, limit) }
    }
}

@MainActor
private final class DashboardPageSelection: ObservableObject {
    @Published var index = 0
}

private struct TaskRow: View {
    let task: PlanTask

    private var statusColor: Color {
        switch task.statusLabel {
        case "Running", "Done": lime
        case "Failed": .orange
        default: muted
        }
    }

    private var badge: some View {
        Label(task.statusLabel, systemImage: "circle.fill")
            .font(.caption2.monospaced())
            .foregroundStyle(statusColor)
            .fixedSize(horizontal: true, vertical: false)
    }

    private var description: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(task.task).font(.subheadline.weight(.semibold))
            Text(task.modelDescription).font(.caption2.monospaced()).foregroundStyle(muted)
            if let assigned = task.model, let runner = task.runner,
               runner.hasPrefix("opencode/"), runner != "opencode/" + assigned {
                Text("Assigned model \(assigned)").font(.caption2.monospaced()).foregroundStyle(muted)
            }
            if let waiting = task.waitingFor, !waiting.isEmpty {
                Text("Waiting for \(waiting.joined(separator: ", "))")
                    .font(.caption)
                    .foregroundStyle(muted)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .top, spacing: 12) {
                description.fixedSize(horizontal: true, vertical: false)
                badge
            }
            VStack(alignment: .leading, spacing: 6) {
                description
                badge
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(12)
        .accessibilityElement(children: .combine)
    }
}

private struct ActionStyle: ButtonStyle {
    let primary: Bool
    @Environment(\.isEnabled) private var enabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.subheadline.bold())
            .frame(maxWidth: .infinity, minHeight: 48)
            .foregroundStyle(primary ? canvas : ink)
            .background(primary ? lime : surface, in: RoundedRectangle(cornerRadius: 12))
            .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(primary ? .clear : outlineColor))
            .opacity(enabled ? (configuration.isPressed ? 0.8 : 1) : 0.5)
    }
}

#if os(iOS)
private struct ConnectionSheet: View {
    @ObservedObject var workspace: Workspace
    @Environment(\.dismiss) private var dismiss
    @State private var address = ""
    @State private var token = ""
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("Bridge URL", text: $address)
                        .accessibilityLabel("Bridge URL")
                        #if os(iOS)
                        .keyboardType(.URL)
                        .textInputAutocapitalization(.never)
                        #endif
                        .autocorrectionDisabled()
                    SecureField("Access token", text: $token)
                        .accessibilityLabel("Access token")
                        #if os(iOS)
                        .textInputAutocapitalization(.never)
                        #endif
                        .autocorrectionDisabled()
                } footer: {
                    Text("Paste the URL and token printed by the bridge on your Mac. The token changes when the bridge restarts.")
                }
                if let error {
                    Text(error).foregroundStyle(.orange)
                }
            }
            .navigationTitle("Connection")
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        do {
                            try workspace.connect(address: address, token: token)
                            dismiss()
                            Task { await workspace.refresh() }
                        } catch {
                            self.error = error.localizedDescription
                        }
                    }
                }
            }
        }
        .onAppear { address = workspace.address }
        .tint(lime)
    }
}
#endif
