import Foundation
import Security

struct PlanList: Decodable {
    let workspace: String
    let activePlanID: String?

    enum CodingKeys: String, CodingKey {
        case workspace
        case activePlanID = "active_plan_id"
    }
}

struct PlanDetail: Decodable, Identifiable {
    let id: String
    let objective: String
    let activePlanID: String?
    let runError: String?
    let status: TaskStatus

    enum CodingKeys: String, CodingKey {
        case id, objective, status
        case activePlanID = "active_plan_id"
        case runError = "run_error"
    }
}

struct TaskStatus: Decodable {
    let done: Int
    let steps: [PlanTask]?
}

struct HistoryPlan: Decodable, Identifiable {
    let id: String
    let objective: String
    let source: String
    let updatedAt: String
    let status: TaskStatus
    let active: Bool?
    let runError: String?

    enum CodingKeys: String, CodingKey {
        case id, objective, source, status, active
        case updatedAt = "updated_at"
        case runError = "run_error"
    }
}

struct RunOutput: Decodable {
    let planID: String?
    let active: Bool
    let text: String

    enum CodingKeys: String, CodingKey {
        case planID = "plan_id"
        case active, text
    }
}

struct PlanTask: Decodable, Identifiable {
    let id: String
    let wave: Int
    let task: String
    let model: String?
    let runner: String?
    let state: String
    let ready: Bool
    let waitingFor: [String]?
    let attempt: Int
    let startedAt: String?
    let finishedAt: String?
    let independentVerification: Bool?

    enum CodingKeys: String, CodingKey {
        case id, wave, task, model, runner, state, ready, attempt
        case waitingFor = "waiting_for"
        case startedAt = "started_at"
        case finishedAt = "finished_at"
        case independentVerification = "independent_verification"
    }
}

struct RunReceipt: Decodable {
    let activePlanID: String

    enum CodingKeys: String, CodingKey {
        case activePlanID = "active_plan_id"
    }
}

struct RoleModels {
    let planning: String
    let execution: String
    let verification: String

    static func label(for id: String) -> String {
        switch id {
        case "": return "Auto"
        case "codex": return "Codex CLI"
        case "claude": return "Claude Code CLI"
        default: return id
        }
    }
}

struct BridgeError: LocalizedError {
    let message: String
    var errorDescription: String? { message }

    init(_ message: String) {
        self.message = message
    }
}

struct BridgeConnection {
    static let defaultAddress = "http://127.0.0.1:8765"

    let url: URL
    let token: String

    init(address: String, token: String) throws {
        let address = address.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let parts = URLComponents(string: address),
              parts.scheme == "http", parts.host == "127.0.0.1",
              let port = parts.port, (1...65535).contains(port),
              parts.user == nil, parts.password == nil,
              parts.query == nil, parts.fragment == nil,
              parts.path.isEmpty || parts.path == "/",
              let url = URL(string: "http://127.0.0.1:\(port)") else {
            throw BridgeError("Enter the bridge URL as http://127.0.0.1:PORT.")
        }
        let token = token.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !token.isEmpty, token.utf8.allSatisfy({ (33...126).contains($0) }) else {
            throw BridgeError("Paste the access token printed by the bridge.")
        }
        self.url = url
        self.token = token
    }
}

final class BridgeClient: NSObject, URLSessionTaskDelegate, Sendable {
    private static let session: URLSession = {
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.httpShouldSetCookies = false
        config.connectionProxyDictionary = [:]
        return URLSession(configuration: config, delegate: BridgeClient(), delegateQueue: nil)
    }()

    private struct Brief: Encodable {
        let brief: String
        let implementation: Bool?
        let executionPreference: String
        let planningModel: String?
        let executionModel: String?
        let verificationModel: String?

        enum CodingKeys: String, CodingKey {
            case brief, implementation
            case executionPreference = "execution_preference"
            case planningModel = "planning_model"
            case executionModel = "execution_model"
            case verificationModel = "verification_model"
        }
    }
    private struct ModelChoice: Codable {
        let model: String
        let repair: Bool?
    }
    private struct ErrorBody: Decodable { let error: String }

    // A bridge response cannot redirect an authenticated request.
    func urlSession(
        _ session: URLSession, task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }

    static func plans(_ connection: BridgeConnection) async throws -> PlanList {
        try await request(connection, path: ["v1", "plans"], expecting: 200)
    }

    static func history(_ connection: BridgeConnection) async throws -> [HistoryPlan] {
        try await request(connection, path: ["v1", "history"], expecting: 200)
    }

    static func output(_ connection: BridgeConnection) async throws -> RunOutput {
        try await request(connection, path: ["v1", "output"], expecting: 200)
    }

    static func runHistory(_ connection: BridgeConnection, id: String) async throws -> RunReceipt {
        try await request(connection, path: ["v1", "history", id, "run-all"], method: "POST", expecting: 202)
    }

    static func models(_ connection: BridgeConnection) async throws -> [String] {
        try await request(connection, path: ["v1", "models"], expecting: 200, timeout: 30)
    }

    static func chooseModel(_ connection: BridgeConnection, plan: String, task: String, model: String, repair: Bool = false) async throws {
        let _: ModelChoice = try await request(
            connection, path: ["v1", "history", plan, "tasks", task, "model"],
            method: "PATCH", expecting: 200,
            body: JSONEncoder().encode(ModelChoice(model: model, repair: repair ? true : nil)), timeout: 30
        )
    }

    static func create(_ connection: BridgeConnection, brief: String, implementation: Bool, executionPreference: String,
                       models: RoleModels) async throws -> PlanDetail {
        try await request(
            connection, path: ["v1", "plans"], method: "POST", expecting: 201,
            body: JSONEncoder().encode(Brief(brief: brief, implementation: implementation ? true : nil,
                                             executionPreference: executionPreference,
                                             planningModel: models.planning.isEmpty ? nil : models.planning,
                                             executionModel: models.execution.isEmpty ? nil : models.execution,
                                             verificationModel: models.verification.isEmpty ? nil : models.verification)), timeout: 600
        )
    }

    static func runAll(_ connection: BridgeConnection, id: String) async throws -> RunReceipt {
        try await request(connection, path: ["v1", "plans", id, "run-all"], method: "POST", expecting: 202)
    }

    private static func request<T: Decodable>(
        _ connection: BridgeConnection, path: [String], method: String = "GET",
        expecting status: Int, body: Data? = nil, timeout: TimeInterval = 8
    ) async throws -> T {
        let url = path.reduce(connection.url) { $0.appendingPathComponent($1) }
        var request = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: timeout)
        request.httpMethod = method
        request.setValue("Bearer \(connection.token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = body
        }

        let (data, response) = try await session.data(for: request)
        guard let response = response as? HTTPURLResponse else {
            throw BridgeError("The bridge returned an invalid response.")
        }
        if response.statusCode == 401 {
            throw BridgeError("Access token rejected. Paste the current token in Connection settings.")
        }
        let decoder = JSONDecoder()
        guard response.statusCode == status else {
            let message = (try? decoder.decode(ErrorBody.self, from: data))?.error
            throw BridgeError(message ?? "Bridge request failed (HTTP \(response.statusCode)).")
        }
        do {
            return try decoder.decode(T.self, from: data)
        } catch {
            throw BridgeError("The bridge returned an unexpected response format.")
        }
    }
}

enum BridgeKeychain {
    private static let query: [String: Any] = [
        kSecClass as String: kSecClassGenericPassword,
        kSecAttrService as String: "local.opencode.optimusai",
        kSecAttrAccount as String: "bridge-access-token"
    ]

    static func read() throws -> String? {
        var request = query
        request[kSecReturnData as String] = true
        request[kSecMatchLimit as String] = kSecMatchLimitOne
        var item: CFTypeRef?
        let status = SecItemCopyMatching(request as CFDictionary, &item)
        if status == errSecItemNotFound { return nil }
        guard status == errSecSuccess, let data = item as? Data,
              let token = String(data: data, encoding: .utf8) else {
            throw BridgeError("Could not read the access token from Keychain.")
        }
        return token
    }

    static func save(_ token: String) throws {
        let values: [String: Any] = [
            kSecValueData as String: Data(token.utf8),
            kSecAttrAccessible as String: kSecAttrAccessibleWhenUnlockedThisDeviceOnly
        ]
        var status = SecItemUpdate(query as CFDictionary, values as CFDictionary)
        if status == errSecItemNotFound {
            let item = query.merging(values) { _, newValue in newValue }
            status = SecItemAdd(item as CFDictionary, nil)
        }
        guard status == errSecSuccess else {
            throw BridgeError("Could not save the access token in Keychain.")
        }
    }
}
