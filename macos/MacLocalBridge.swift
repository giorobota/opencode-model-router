import AppKit
import SwiftUI

@MainActor
final class MacApplicationDelegate: NSObject, NSApplicationDelegate {
    let workspaces = MacWorkspaceStore()

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        true
    }

    var activeWorkspaces: [String] {
        workspaces.sessions.filter { $0.workspace.hasActiveWork }.map { $0.url.lastPathComponent }
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        let names = activeWorkspaces
        guard !names.isEmpty else { return .terminateNow }

        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = "Tasks are still running"
        alert.informativeText = "Quitting OptimusAI will stop work in \(names.formatted(.list(type: .and)))."
        alert.addButton(withTitle: "Keep Running")
        let quit = alert.addButton(withTitle: "Stop Tasks and Quit")
        quit.hasDestructiveAction = true
        return alert.runModal() == .alertSecondButtonReturn ? .terminateNow : .terminateCancel
    }

    func applicationWillTerminate(_ notification: Notification) {
        workspaces.stop()
    }
}

struct MacWindowCloseGuard: NSViewRepresentable {
    let lifecycle: MacApplicationDelegate

    func makeNSView(context: Context) -> GuardView {
        GuardView(lifecycle: lifecycle)
    }

    func updateNSView(_ view: GuardView, context: Context) {}

    static func dismantleNSView(_ view: GuardView, coordinator: ()) {
        view.detach()
    }

    final class GuardView: NSView, NSWindowDelegate {
        private weak var lifecycle: MacApplicationDelegate?
        private weak var guardedWindow: NSWindow?
        private weak var previousDelegate: NSWindowDelegate?

        init(lifecycle: MacApplicationDelegate) {
            self.lifecycle = lifecycle
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { fatalError("Use init(lifecycle:)") }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            guard guardedWindow !== window else { return }
            detach()
            guardedWindow = window
            previousDelegate = window?.delegate
            window?.delegate = self
        }

        func detach() {
            if guardedWindow?.delegate === self {
                guardedWindow?.delegate = previousDelegate
            }
            guardedWindow = nil
            previousDelegate = nil
        }

        override func responds(to selector: Selector!) -> Bool {
            super.responds(to: selector) || previousDelegate?.responds(to: selector) == true
        }

        override func forwardingTarget(for selector: Selector!) -> Any? {
            if previousDelegate?.responds(to: selector) == true { return previousDelegate }
            return super.forwardingTarget(for: selector)
        }

        func windowShouldClose(_ sender: NSWindow) -> Bool {
            guard previousDelegate?.windowShouldClose?(sender) ?? true else { return false }
            guard lifecycle?.activeWorkspaces.isEmpty == false else { return true }
            Task { NSApp.terminate(nil) }
            return false
        }
    }
}

@MainActor
final class MacWorkspaceSession: ObservableObject, Identifiable {
    let url: URL
    let workspace = Workspace()
    @Published private(set) var starting = false
    @Published private(set) var error: String?

    private var process: Process?
    private var pending: Process?
    private var startupTask: Task<Void, Never>?
    private var monitorTask: Task<Void, Never>?

    init(url: URL) {
        self.url = url
    }

    nonisolated var id: URL { url }

    func start() {
        guard startupTask == nil, process?.isRunning != true else { return }
        startupTask = Task { [weak self] in
            guard let self else { return }
            await self.launch()
        }
    }

    private func launch() async {
        starting = true
        error = nil
        defer {
            startupTask = nil
            starting = false
        }

        let child = Process()
        do {
            var isDirectory: ObjCBool = false
            guard FileManager.default.fileExists(atPath: url.path, isDirectory: &isDirectory),
                  isDirectory.boolValue else {
                throw BridgeError("This project folder is unavailable. Choose a workspace.")
            }
            guard let router = Bundle.main.url(forAuxiliaryExecutable: "opencode-router") else {
                throw BridgeError("The bundled router is missing. Rebuild OptimusAI.")
            }
            let stdout = Pipe()
            child.executableURL = router
            child.arguments = ["serve", "--dir", url.path, "--port", "0", "--close-with-stdin"]
            child.currentDirectoryURL = url
            child.standardInput = Pipe()
            child.standardOutput = stdout
            child.standardError = FileHandle.standardError
            var env = ProcessInfo.processInfo.environment
            env["PWD"] = url.path
            let paths = [FileManager.default.homeDirectoryForCurrentUser.path + "/.local/bin",
                         "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"]
            env["PATH"] = ([env["PATH"]].compactMap { $0 }.filter { !$0.isEmpty } + paths).joined(separator: ":")
            child.environment = env
            child.terminationHandler = { [weak self] stopped in
                Task { @MainActor in
                    guard let self, self.process === stopped else { return }
                    self.process = nil
                    self.monitorTask?.cancel()
                    self.workspace.useConnection(nil)
                    self.error = "The local router stopped."
                }
            }
            try child.run()
            pending = child
            let timeout = Task {
                try? await Task.sleep(for: .seconds(8))
                if !Task.isCancelled, child.isRunning { child.terminate() }
            }
            defer {
                timeout.cancel()
                pending = nil
            }
            let reader = stdout.fileHandleForReading
            let connection = try await Task.detached { try Self.readConnection(reader) }.value
            try Task.checkCancellation()
            guard child.isRunning else { throw Self.startError }

            process = child
            workspace.useConnection(connection)
            monitorTask = Task { [weak workspace] in
                guard let workspace else { return }
                await workspace.monitor()
            }
        } catch {
            if child.isRunning { child.terminate() }
            if !Task.isCancelled { self.error = error.localizedDescription }
        }
    }

    func stop() {
        startupTask?.cancel()
        monitorTask?.cancel()
        let child = process
        process = nil
        if child?.isRunning == true { child?.terminate() }
        if pending?.isRunning == true { pending?.terminate() }
    }

    private nonisolated static var startError: BridgeError {
        BridgeError("Could not start the router. Close any other bridge serving this workspace and try again.")
    }

    private nonisolated static func readConnection(_ reader: FileHandle) throws -> BridgeConnection {
        var data = Data()
        while data.count < 4096 {
            let chunk = reader.availableData
            guard !chunk.isEmpty else { break }
            data.append(chunk)
            if data.lazy.filter({ $0 == 10 }).prefix(2).count == 2 {
                let lines = String(decoding: data, as: UTF8.self).split(separator: "\n")
                let addressPrefix = "OptimusAI bridge: "
                let tokenPrefix = "Access token: "
                guard lines.count >= 2, lines[0].hasPrefix(addressPrefix), lines[1].hasPrefix(tokenPrefix) else {
                    break
                }
                return try BridgeConnection(address: String(lines[0].dropFirst(addressPrefix.count)),
                                            token: String(lines[1].dropFirst(tokenPrefix.count)))
            }
        }
        throw startError
    }
}
