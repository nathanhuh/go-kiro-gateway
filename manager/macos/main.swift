import AppKit
import Foundation

struct Snapshot: Decodable { let accounts: [Account]; let gateway: String; var model: String; let models: [String]; let checked_at: String }
struct Account: Decodable { let name: String; let priority: Int; let usage: Usage }
struct Usage: Decodable { let raw: String?; let error: String? }

final class AppDelegate: NSObject, NSApplicationDelegate {
    private let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
    private let menu = NSMenu()
    private var loading = false
    private var snapshot: Snapshot?
    private var timer: Timer?
    private let worker = DispatchQueue(label: "local.codexkiro.usage", qos: .utility)

    func applicationDidFinishLaunching(_ notification: Notification) {
        item.button?.image = menuIcon()
        item.button?.imagePosition = .imageLeading
        item.button?.toolTip = "Codex Kiro account manager"
        item.menu = menu
        showMessage("Loading account usage…")
        refresh(nil)
        timer = Timer.scheduledTimer(withTimeInterval: 300, repeats: true) { [weak self] _ in self?.refresh(nil) }
    }

    private func menuIcon() -> NSImage {
        let image = NSImage(size: NSSize(width: 19, height: 19), flipped: false) { _ in
            NSColor.black.setStroke()
            let a = NSBezierPath()
            a.lineWidth = 2.3; a.lineCapStyle = .round; a.lineJoinStyle = .round
            a.move(to: NSPoint(x: 8, y: 15)); a.line(to: NSPoint(x: 3, y: 9.5))
            a.line(to: NSPoint(x: 8, y: 4)); a.line(to: NSPoint(x: 11, y: 7))
            a.stroke()
            let b = NSBezierPath()
            b.lineWidth = 2.3; b.lineCapStyle = .round; b.lineJoinStyle = .round
            b.move(to: NSPoint(x: 8, y: 11.5)); b.line(to: NSPoint(x: 11, y: 14.5))
            b.line(to: NSPoint(x: 16, y: 9)); b.line(to: NSPoint(x: 11, y: 3.5))
            b.stroke()
            return true
        }
        image.isTemplate = true
        return image
    }

    private func label(_ title: String) -> NSMenuItem {
        let result = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        result.isEnabled = false
        return result
    }

    private func footer() {
        menu.addItem(NSMenuItem.separator())
        let refreshItem = NSMenuItem(title: "Refresh usage", action: #selector(refresh(_:)), keyEquivalent: "r")
        refreshItem.target = self; refreshItem.isEnabled = !loading; menu.addItem(refreshItem)
        let terminal = NSMenuItem(title: "Manage accounts in Terminal…", action: #selector(openTerminal(_:)), keyEquivalent: "")
        terminal.target = self; menu.addItem(terminal)
        menu.addItem(NSMenuItem.separator())
        let quit = NSMenuItem(title: "Quit", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        menu.addItem(quit)
    }

    private func showMessage(_ message: String) {
        menu.removeAllItems(); menu.addItem(label(message)); footer()
    }

    @objc private func refresh(_ sender: Any?) {
        guard !loading else { return }
        loading = true; showMessage("Refreshing account usage…")
        worker.async { [weak self] in
            guard let script = Bundle.main.url(forResource: "kiro_manager", withExtension: "py") else {
                DispatchQueue.main.async { self?.loading = false; self?.showMessage("Manager script not found") }; return
            }
            let task = Process(); task.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
            task.arguments = [script.path, "status", "--json"]
            let out = Pipe(); task.standardOutput = out; task.standardError = FileHandle.nullDevice
            do {
                try task.run()
                let data = out.fileHandleForReading.readDataToEndOfFile(); task.waitUntilExit()
                guard task.terminationStatus == 0 else { throw NSError(domain: "manager", code: Int(task.terminationStatus)) }
                let snapshot = try JSONDecoder().decode(Snapshot.self, from: data)
                DispatchQueue.main.async { self?.loading = false; self?.show(snapshot) }
            } catch {
                DispatchQueue.main.async { self?.loading = false; self?.showMessage("Unable to read account status") }
            }
        }
    }

    private func show(_ snapshot: Snapshot) {
        self.snapshot = snapshot
        menu.removeAllItems()
        let modelItem = NSMenuItem(title: "Model for new sessions: \(snapshot.model)", action: nil, keyEquivalent: "")
        let models = NSMenu()
        for name in snapshot.models {
            let option = NSMenuItem(title: name, action: #selector(selectModel(_:)), keyEquivalent: "")
            option.target = self; option.representedObject = name
            option.state = name == snapshot.model ? .on : .off
            models.addItem(option)
        }
        if snapshot.models.isEmpty { models.addItem(label("Model list unavailable")) }
        modelItem.submenu = models
        menu.addItem(modelItem)
        menu.addItem(NSMenuItem.separator())
        menu.addItem(label("Gateway: \(snapshot.gateway)"))
        let accountItem = NSMenuItem(title: "Switch account…", action: nil, keyEquivalent: "")
        let accounts = NSMenu()
        for account in snapshot.accounts {
            let option = NSMenuItem(title: account.name, action: #selector(switchAccount(_:)), keyEquivalent: "")
            option.target = self; option.representedObject = account.name
            accounts.addItem(option)
        }
        if snapshot.accounts.isEmpty { accounts.addItem(label("No accounts configured")) }
        accountItem.submenu = accounts
        menu.addItem(accountItem)
        menu.addItem(label("Accounts (priority order)"))
        if snapshot.accounts.isEmpty { menu.addItem(label("No accounts configured")) }
        for account in snapshot.accounts {
            menu.addItem(NSMenuItem.separator())
            menu.addItem(label("\(account.priority). \(account.name)"))
            let detail = account.usage.error ?? account.usage.raw ?? "Usage unavailable"
            for line in detail.split(separator: "\n") { menu.addItem(label("    \(line)")) }
        }
        menu.addItem(NSMenuItem.separator())
        menu.addItem(label("Active account not reported by gateway"))
        footer()
    }

    @objc private func switchAccount(_ sender: NSMenuItem) {
        guard !loading, let name = sender.representedObject as? String,
              let script = Bundle.main.url(forResource: "kiro_manager", withExtension: "py") else { return }
        let prompt = NSAlert()
        prompt.messageText = "Switch to \(name)?"
        prompt.informativeText = "The gateway will restart, which can interrupt active requests. The selected account becomes the first priority; quota failover remains enabled."
        prompt.addButton(withTitle: "Switch and Restart")
        prompt.addButton(withTitle: "Cancel")
        guard prompt.runModal() == .alertFirstButtonReturn else { return }
        loading = true; showMessage("Switching account and restarting gateway…")
        worker.async { [weak self] in
            let task = Process(); task.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
            task.arguments = [script.path, "switch-account", name]
            task.standardOutput = FileHandle.nullDevice
            let errors = Pipe(); task.standardError = errors
            do {
                try task.run(); let data = errors.fileHandleForReading.readDataToEndOfFile(); task.waitUntilExit()
                guard task.terminationStatus == 0 else {
                    let detail = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "Switch failed"
                    DispatchQueue.main.async { self?.loading = false; self?.showMessage(detail) }; return
                }
                DispatchQueue.main.async { self?.loading = false; self?.refresh(nil) }
            } catch {
                DispatchQueue.main.async { self?.loading = false; self?.showMessage("Could not switch account") }
            }
        }
    }

    @objc private func selectModel(_ sender: NSMenuItem) {
        guard !loading, let name = sender.representedObject as? String,
              let script = Bundle.main.url(forResource: "kiro_manager", withExtension: "py") else { return }
        loading = true
        worker.async { [weak self] in
            let task = Process(); task.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
            task.arguments = [script.path, "model", name]
            task.standardOutput = FileHandle.nullDevice; task.standardError = FileHandle.nullDevice
            do {
                try task.run(); task.waitUntilExit()
                guard task.terminationStatus == 0 else { throw NSError(domain: "manager", code: Int(task.terminationStatus)) }
                DispatchQueue.main.async {
                    guard let self = self, var snapshot = self.snapshot else { return }
                    self.loading = false; snapshot.model = name; self.show(snapshot)
                }
            } catch {
                DispatchQueue.main.async { self?.loading = false; self?.showMessage("Could not save model; refresh and retry") }
            }
        }
    }

    @objc private func openTerminal(_ sender: Any?) {
        guard let url = Bundle.main.url(forResource: "manage", withExtension: "command") else { return }
        NSWorkspace.shared.open(url)
    }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.accessory)
app.run()
