// switcch-notify: posts one notification as "switcch" through the macOS
// notification center, then exits. Built and installed by `switcch setup`.
//
//   switcch-notify --title T --body B [--id ID] [--thread T]
//   switcch-notify --authorize        ask for permission (run once at setup)
//   switcch-notify --status           print what macOS allows (authorized, denied, …)
//
// Exit codes: 0 posted (or notifications are off for switcch — respected),
// 2 bad arguments, 3 the notification center can't be used (caller falls back).
import Foundation
import UserNotifications

final class Presenter: NSObject, UNUserNotificationCenterDelegate {
    // An accessory app is never frontmost, but without this the center may
    // treat it as foreground and drop the banner.
    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .list])
    }
}

let args = CommandLine.arguments
func value(_ flag: String) -> String? {
    guard let i = args.firstIndex(of: flag), i + 1 < args.count else { return nil }
    return args[i + 1]
}

let center = UNUserNotificationCenter.current()
let presenter = Presenter()
center.delegate = presenter
let done = DispatchSemaphore(value: 0)
var status: Int32 = 0

if args.contains("--status") {
    center.getNotificationSettings { settings in
        switch settings.authorizationStatus {
        case .authorized: print("authorized")
        case .denied: print("denied")
        case .notDetermined: print("notDetermined")
        case .provisional: print("provisional")
        case .ephemeral: print("ephemeral")
        @unknown default: print("unknown")
        }
        done.signal()
    }
    _ = done.wait(timeout: .now() + 10)
    exit(0)
}

if args.contains("--authorize") {
    center.requestAuthorization(options: [.alert]) { _, error in
        if error != nil { status = 3 }
        done.signal()
    }
    _ = done.wait(timeout: .now() + 120) // time for the user to answer the prompt
    exit(status)
}

guard let body = value("--body") else {
    FileHandle.standardError.write("usage: switcch-notify --title T --body B [--id ID] [--thread T]\n".data(using: .utf8)!)
    exit(2)
}

func send() {
    let content = UNMutableNotificationContent()
    content.title = value("--title") ?? "switcch"
    content.body = body
    if let thread = value("--thread") { content.threadIdentifier = thread }
    // Same identifier ⇒ replaces the earlier banner (e.g. "3 chats moved…").
    let request = UNNotificationRequest(identifier: value("--id") ?? UUID().uuidString, content: content, trigger: nil)
    center.add(request) { error in
        if error != nil { status = 3 }
        done.signal()
    }
}

center.getNotificationSettings { settings in
    switch settings.authorizationStatus {
    case .authorized, .provisional, .ephemeral:
        send()
    case .notDetermined:
        center.requestAuthorization(options: [.alert]) { granted, error in
            if granted { send() } else { status = error != nil ? 3 : 0; done.signal() }
        }
    case .denied:
        done.signal() // the user turned switcch off in System Settings: stay quiet
    @unknown default:
        status = 3
        done.signal()
    }
}
if done.wait(timeout: .now() + 10) == .timedOut { status = 3 }
Thread.sleep(forTimeInterval: 0.3) // let the system take the banner before we exit
exit(status)
