import SwiftUI

@MainActor
final class Workspace: ObservableObject {
    static let briefLimit = 64 * 1024
    private static let addressKey = "bridgeAddress"

    @Published var brief = ""
    @Published var showingHistory = false
    @Published private(set) var address = UserDefaults.standard.string(forKey: addressKey)
        ?? BridgeConnection.defaultAddress
    @Published private(set) var name: String?
    @Published private(set) var historyPlans: [HistoryPlan] = []
    @Published private(set) var availableModels: [String] = []
    @Published private(set) var runOutput: RunOutput?
    @Published var previewPlanID: String?
    @Published private(set) var activePlanID: String?
    @Published private(set) var error: String?
    @Published private(set) var busy = false
    @Published private(set) var creating = false
    @Published private(set) var building = false
    @Published private(set) var configured = false
    @Published private(set) var connectionID = UUID()

    private var connection: BridgeConnection?
    private var refreshID: UUID?
    private var refreshingHistory = false
    private var startingHistoryRun = false

    init() {
        #if os(iOS)
        do {
            if let token = try BridgeKeychain.read() {
                connection = try BridgeConnection(address: address, token: token)
                configured = true
            }
        } catch {
            self.error = error.localizedDescription
        }
        #endif
    }

    var canCreate: Bool {
        configured && !busy && !brief.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && brief.utf8.count <= Self.briefLimit
    }

    var hasActiveWork: Bool {
        busy || startingHistoryRun || activePlanID != nil || runOutput?.active == true
    }

    func connect(address: String, token: String) throws {
        let connection = try BridgeConnection(address: address, token: token)
        try BridgeKeychain.save(connection.token)
        UserDefaults.standard.set(connection.url.absoluteString, forKey: Self.addressKey)
        useConnection(connection)
    }

    func useConnection(_ connection: BridgeConnection?) {
        showingHistory = false
        refreshID = nil
        refreshingHistory = false
        connectionID = UUID()
        self.connection = connection
        address = connection?.url.absoluteString ?? BridgeConnection.defaultAddress
        configured = connection != nil
        name = nil
        historyPlans = []
        availableModels = []
        runOutput = nil
        previewPlanID = nil
        activePlanID = nil
        error = nil
    }

    func monitor() async {
        await refresh()
        while !Task.isCancelled {
            do {
                try await Task.sleep(for: .seconds(2))
            } catch {
                return
            }
            if activePlanID != nil || runOutput?.active == true ||
                historyPlans.contains(where: { $0.status.steps?.contains { $0.state == "in progress" } == true }) {
                await refresh()
            }
        }
    }

    var unfinishedPlans: [HistoryPlan] { historyPlans.filter(\.hasUnfinishedTasks) }

    var previewPlan: HistoryPlan? {
        unfinishedPlans.first { $0.id == previewPlanID }
    }

    var latestRunPlan: HistoryPlan? {
        guard let id = runOutput?.planID else { return nil }
        return historyPlans.first { $0.id == id }
    }

    func refresh() async {
        guard let connection, refreshID == nil, !busy else { return }
        let requestID = UUID()
        refreshID = requestID
        defer {
            if refreshID == requestID { refreshID = nil }
        }
        do {
            async let historyResult: Void? = try? refreshHistory()
            async let outputResult = try? BridgeClient.output(connection)
            let list = try await BridgeClient.plans(connection)
            let (_, latestOutput) = await (historyResult, outputResult)
            guard refreshID == requestID, !Task.isCancelled else { return }
            name = list.workspace
            activePlanID = list.activePlanID
            if let latestOutput { runOutput = latestOutput }
            error = nil
        } catch {
            if refreshID == requestID, !Task.isCancelled {
                self.error = error.localizedDescription
            }
        }
    }

    func refreshHistory() async throws {
        guard let connection else { throw BridgeError("Open a workspace to see its history.") }
        guard !refreshingHistory else { return }
        let requestConnection = connectionID
        refreshingHistory = true
        defer {
            if connectionID == requestConnection { refreshingHistory = false }
        }
        let plans = try await BridgeClient.history(connection)
        try Task.checkCancellation()
        guard connectionID == requestConnection else { return }
        historyPlans = plans
    }

    func runHistory(_ id: String) async throws {
        guard let connection else { throw BridgeError("Open a workspace to run a plan.") }
        guard !startingHistoryRun else { throw BridgeError("A plan is already starting.") }
        startingHistoryRun = true
        defer { startingHistoryRun = false }
        let requestConnection = connectionID
        let receipt = try await BridgeClient.runHistory(connection, id: id)
        if connectionID == requestConnection { activePlanID = receipt.activePlanID }
    }

    func runQueuedPlan(_ id: String) async {
        guard !busy, activePlanID == nil else { return }
        await perform { _ in try await runHistory(id) }
        if error == nil { await refresh() }
    }

    func taskModels() async throws -> [String] {
        guard let connection else { throw BridgeError("Open a workspace to choose a model.") }
        return try await BridgeClient.models(connection)
    }

    func loadModelChoices() async {
        guard configured else { return }
        let requestConnection = connectionID
        if let choices = try? await taskModels(), !Task.isCancelled, connectionID == requestConnection {
            availableModels = choices
        }
    }

    func chooseModel(plan: String, task: String, model: String) async throws {
        guard let connection else { throw BridgeError("Open a workspace to choose a model.") }
        try await BridgeClient.chooseModel(connection, plan: plan, task: task, model: model)
        await refresh()
    }

    func retryWithModel(plan: String, task: String, model: String) async {
        guard !busy, activePlanID == nil else { return }
        await perform { connection in
            try await BridgeClient.chooseModel(connection, plan: plan, task: task, model: model, repair: true)
            try await runHistory(plan)
        }
        if error == nil { await refresh() }
    }

    func create(implementation: Bool = false, executionPreference: String, models: RoleModels) async {
        guard canCreate, !implementation || activePlanID == nil else { return }
        let submittedBrief = brief
        creating = true
        building = implementation
        defer {
            creating = false
            building = false
        }
        await perform { connection in
            let result = try await BridgeClient.create(connection, brief: submittedBrief, implementation: implementation,
                                                       executionPreference: executionPreference, models: models)
            activePlanID = result.activePlanID
            previewPlanID = result.id
            if brief == submittedBrief { brief = "" }
            if implementation {
                activePlanID = try await BridgeClient.runAll(connection, id: result.id).activePlanID
            }
        }
        let actionError = error
        await refresh()
        if let actionError { error = actionError }
    }

    private func perform(_ action: (BridgeConnection) async throws -> Void) async {
        guard let connection, !busy else { return }
        refreshID = nil
        busy = true
        defer { busy = false }
        do {
            try await action(connection)
            error = nil
        } catch {
            self.error = error.localizedDescription
        }
    }
}
