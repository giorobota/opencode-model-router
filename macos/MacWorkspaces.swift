import AppKit
import SwiftUI

@MainActor
final class MacWorkspaceStore: ObservableObject {
    private static let foldersKey = "macWorkspaceFolders"
    private static let selectionKey = "lastMacWorkspace"
    private let defaults: UserDefaults

    @Published private(set) var sessions: [MacWorkspaceSession] = []
    @Published private(set) var selected: MacWorkspaceSession?
    private var restored = false

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        let saved = defaults.stringArray(forKey: Self.foldersKey) ?? []
        let legacy = defaults.string(forKey: Self.selectionKey)
        var seen = Set<URL>()
        for path in saved + [legacy].compactMap({ $0 }) {
            let url = Self.folder(path)
            if seen.insert(url).inserted {
                sessions.append(MacWorkspaceSession(url: url))
            }
        }
    }

    func restore() {
        guard !restored else { return }
        restored = true
        let args = ProcessInfo.processInfo.arguments
        if let flag = args.firstIndex(of: "--workspace"), args.indices.contains(flag + 1) {
            select(Self.folder(args[flag + 1]))
        } else if let path = defaults.string(forKey: Self.selectionKey) {
            select(Self.folder(path))
        } else if let first = sessions.first {
            select(first.url)
        }
    }

    func select(_ folder: URL) {
        let canonical = Self.folder(folder.path)
        let session: MacWorkspaceSession
        if let known = sessions.first(where: { $0.id == canonical }) {
            session = known
        } else {
            session = MacWorkspaceSession(url: canonical)
            sessions.append(session)
            defaults.set(sessions.map { $0.url.path }, forKey: Self.foldersKey)
        }
        if selected?.id != session.id {
            selected?.workspace.showingHistory = false
            selected = session
        }
        defaults.set(session.url.path, forKey: Self.selectionKey)
        session.start()
    }

    func chooseFolder() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.directoryURL = selected?.url
        panel.prompt = "Add Workspace"
        if panel.runModal() == .OK, let url = panel.url {
            select(url)
        }
    }

    func stop() {
        for session in sessions {
            session.stop()
        }
    }

    private static func folder(_ path: String) -> URL {
        URL(fileURLWithPath: path, isDirectory: true).standardizedFileURL.resolvingSymlinksInPath()
    }
}

struct MacWorkspaces: View {
    @ObservedObject var store: MacWorkspaceStore

    var body: some View {
        NavigationSplitView {
            VStack(alignment: .leading, spacing: 8) {
                Button {
                    store.chooseFolder()
                } label: {
                    Label("Add Workspace…", systemImage: "plus")
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .buttonStyle(.bordered)
                .padding(.horizontal, 12)
                .padding(.top, 10)

                List(selection: Binding<URL?>(
                    get: { store.selected?.id },
                    set: { if let folder = $0 { store.select(folder) } }
                )) {
                    ForEach(store.sessions) { session in
                        MacWorkspaceRow(session: session, workspace: session.workspace)
                            .tag(session.id)
                    }
                }
                .listStyle(.sidebar)
            }
            .navigationTitle("Workspaces")
            .navigationSplitViewColumnWidth(min: 205, ideal: 240, max: 360)
        } detail: {
            if let session = store.selected {
                Dashboard(workspace: session.workspace)
                    .environmentObject(session)
                    .id(session.id)
            } else {
                ContentUnavailableView {
                    Label("Choose a workspace", systemImage: "folder")
                } description: {
                    Text("Add a project folder to start planning and running tasks.")
                } actions: {
                    Button("Add Workspace…") { store.chooseFolder() }
                        .buttonStyle(.borderedProminent)
                }
            }
        }
        .task { store.restore() }
    }
}

private struct MacWorkspaceRow: View {
    @ObservedObject var session: MacWorkspaceSession
    @ObservedObject var workspace: Workspace

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: "folder")
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 3) {
                Text(session.url.lastPathComponent).font(.callout.weight(.medium)).lineLimit(1)
                Text((session.url.deletingLastPathComponent().path as NSString).abbreviatingWithTildeInPath)
                    .font(.caption2).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
            }
            Spacer(minLength: 0)
            if session.starting || workspace.busy || workspace.activePlanID != nil {
                ProgressView().controlSize(.small)
                    .accessibilityLabel(workspace.activePlanID != nil ? "Running plan" : "Working")
            } else if session.error != nil {
                Image(systemName: "exclamationmark.circle")
                    .foregroundStyle(.orange)
                    .accessibilityLabel("Connection needs attention")
            }
        }
        .padding(.vertical, 4)
        .help(session.url.path)
    }
}
