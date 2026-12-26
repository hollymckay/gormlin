// The packaged Mac app in its own window, used as a person uses it: `open` starts it, a local page is opened in its
// Browser pane, the screen must show both, and Cmd+Q must end it. Needs the desktop to itself.
//   swift tools/witness/mac-window.swift <Gormlin.app> <new data root> <out dir>
import AppKit
import Vision

let app = URL(fileURLWithPath: CommandLine.arguments[1]).path
let data = URL(fileURLWithPath: CommandLine.arguments[2])
let out = URL(fileURLWithPath: CommandLine.arguments[3])
let started = Date()
var pid: pid_t = 0
setlinebuf(stdout)
DispatchQueue.global().asyncAfter(deadline: .now() + 360) { fail("still running after 360 s") }

@discardableResult func run(_ tool: String, _ args: String...) -> String {
  let process = Process(), pipe = Pipe()
  process.executableURL = URL(fileURLWithPath: tool)
  process.arguments = args
  process.standardOutput = pipe
  try! process.run()
  let output = pipe.fileHandleForReading.readDataToEndOfFile()
  process.waitUntilExit()
  if process.terminationStatus != 0 { print("\(tool) \(args) ended with \(process.terminationStatus)") }
  return String(decoding: output, as: UTF8.self)
}

func fail(_ why: String) -> Never {
  print("FAILED: \(why)")
  run("/usr/sbin/screencapture", "-x", out.appendingPathComponent("failed.png").path)
  if pid > 0 { kill(pid, SIGKILL) }
  exit(1)
}

func until<T>(_ seconds: Double, _ what: @autoclosure () -> String, _ look: () -> T?) -> T {
  let end = Date() + seconds
  while Date() < end {
    if let found = look() { return found }
    usleep(200_000)
  }
  fail("not within \(Int(seconds)) s: \(what())")
}

// The app's largest window on the screen, and the process that owns it.
func appWindow() -> (pid: pid_t, frame: CGRect)? {
  let all = CGWindowListCopyWindowInfo([.optionOnScreenOnly], kCGNullWindowID) as? [[String: Any]] ?? []
  let own = all.filter { ($0[kCGWindowOwnerName as String] as? String)?.lowercased() == "gormlin" && $0[kCGWindowLayer as String] as? Int == 0 }
  let framed = own.map { ($0[kCGWindowOwnerPID as String] as! pid_t, CGRect(dictionaryRepresentation: $0[kCGWindowBounds as String] as! CFDictionary)!) }
  return framed.filter { $0.1.width > 600 && $0.1.height > 400 }.max { $0.1.width * $0.1.height < $1.1.width * $1.1.height }
}

func picture(_ frame: CGRect, _ name: String) -> CGImage? {
  let file = out.appendingPathComponent(name)
  run("/usr/sbin/screencapture", "-x", "-R\(Int(frame.minX)),\(Int(frame.minY)),\(Int(frame.width)),\(Int(frame.height))", file.path)
  return NSImage(contentsOf: file)?.cgImage(forProposedRect: nil, context: nil, hints: nil)
}

// Where the page's magenta is in the picture, as fractions of it, and how much of the middle half of that box is magenta.
func magenta(_ image: CGImage) -> (box: CGRect, middle: Double)? {
  let w = image.width, h = image.height
  var px = [UInt8](repeating: 0, count: w * h * 4)
  CGContext(data: &px, width: w, height: h, bitsPerComponent: 8, bytesPerRow: w * 4, space: CGColorSpace(name: CGColorSpace.sRGB)!,
    bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!.draw(image, in: CGRect(x: 0, y: 0, width: w, height: h))
  func hit(_ x: Int, _ y: Int) -> Bool { let i = (y * w + x) * 4; return px[i] > 200 && px[i + 1] < 90 && px[i + 2] > 200 }
  var (left, top, right, bottom) = (w, h, -1, -1)
  for y in 0..<h { for x in 0..<w where hit(x, y) { left = min(left, x); right = max(right, x); top = min(top, y); bottom = max(bottom, y) } }
  if right <= left || bottom <= top { return nil }
  let bw = right - left, bh = bottom - top
  var (hits, all) = (0, 0)
  for y in (top + bh / 4)...(bottom - bh / 4) { for x in (left + bw / 4)...(right - bw / 4) { all += 1; if hit(x, y) { hits += 1 } } }
  return (CGRect(x: Double(left) / Double(w), y: Double(top) / Double(h), width: Double(bw) / Double(w), height: Double(bh) / Double(h)), Double(hits) / Double(all))
}

// The words in the picture, and the middle of each one as fractions of it from the top left.
func words(_ image: CGImage) -> [(text: String, x: Double, y: Double)] {
  let request = VNRecognizeTextRequest()
  try? VNImageRequestHandler(cgImage: image).perform([request])
  return (request.results ?? []).map { ($0.topCandidates(1).first?.string ?? "", $0.boundingBox.midX, 1 - $0.boundingBox.midY) }
}

func click(_ point: CGPoint) {
  for type in [CGEventType.mouseMoved, .leftMouseDown, .leftMouseUp] {
    CGEvent(mouseEventSource: nil, mouseType: type, mouseCursorPosition: point, mouseButton: .left)!.post(tap: .cghidEventTap)
    usleep(100_000)
  }
}

guard let session = CGSessionCopyCurrentDictionary() as? [String: Any], session[kCGSessionOnConsoleKey as String] as? Bool == true,
  session[kCGSessionLoginDoneKey as String] as? Bool == true
else { fail("this Mac has no logged-in desktop, so the app has no screen to draw its window on") }

let page = out.appendingPathComponent("page.html")
try! FileManager.default.createDirectory(at: data, withIntermediateDirectories: true)
try! #"{"onboarding": "skipped"}"#.write(to: data.appendingPathComponent("gormlin.json"), atomically: true, encoding: .utf8)
try! "<title>witness page</title><body><script>document.body.style.background = '#ff00ff'</script>".write(to: page, atomically: true, encoding: .utf8)

run("/usr/bin/open", app, "--args", "--data-root", data.path, "--browser-mock-keychain", "--log-level=info")
pid = until(90, "a Gormlin window on the screen") { appWindow()?.pid }
print("window: pid \(pid), \(appWindow()!.frame)")
run("/usr/bin/open", "-a", app, page.path)

var seen = "nothing"
_ = until(90, "the interface and the local page in the app's window; last seen: \(seen)") { () -> Bool? in
  guard let window = appWindow(), let image = picture(window.frame, "window.png") else { seen = "no window or no picture of it"; return nil }
  let found = words(image), text = found.map(\.text).joined(separator: " | ")
  if let button = found.first(where: { $0.text == "Not now" }) { // the app asks about macOS permissions, in front of the page
    click(CGPoint(x: window.frame.minX + button.x * window.frame.width, y: window.frame.minY + button.y * window.frame.height))
  }
  guard let (box, middle) = magenta(image) else { seen = "no pixel of the page; words: \(text)"; return nil }
  seen = "page at \(box), its middle \(Int(middle * 100))% painted; words: \(text)"
  return box.width * box.height > 0.25 && middle > 0.99 && ["Board", "Jobs", "Admin"].allSatisfy(text.contains) ? true : nil
}
print("seen: \(seen)")

for down in [true, false] {
  let key = CGEvent(keyboardEventSource: CGEventSource(stateID: .hidSystemState), virtualKey: 12, keyDown: down)! // Q
  key.flags = .maskCommand
  key.post(tap: .cghidEventTap)
}
let pressed = Date()
_ = until(60, "the app gone after Cmd+Q") { kill(pid, 0) == 0 ? nil : true }
print("gone \(Int(Date().timeIntervalSince(pressed) * 1000)) ms after Cmd+Q")

// macOS notes how an app that `open` started has ended: (0, 0, 0) by itself, (2, 9, 9) killed by signal 9.
let ending = until(20, "macOS's record of how the app ended") { () -> String? in
  run("/usr/bin/log", "show", "--last", "2m", "--style", "compact", "--predicate", "process == 'runningboardd' AND eventMessage CONTAINS ':\(pid)] termination reported by launchd'")
    .split(separator: "\n").last { $0.contains("reported by launchd (") }.map { String($0[$0.range(of: "launchd (")!.upperBound...]) }
}
if ending != "0, 0, 0)" { fail("the app did not end by itself; macOS recorded (\(ending)") }

// The app logs the key press it quits on (internal/browser/cef/mac_key_route_darwin.go). SIGTERM ends it just as cleanly.
let hostLog = data.appendingPathComponent("logs/gormlin.log.jsonl")
guard let lines = try? String(contentsOf: hostLog, encoding: .utf8) else { fail("the app ended, but its log \(hostLog.path) cannot be read") }
let quitKey = lines.split(separator: "\n").last {
  let record = (try? JSONSerialization.jsonObject(with: Data($0.utf8))) as? [String: Any]
  return record?["msg"] as? String == "cef.mac.key_route.quit" && record?["key"] as? String == "q" && record?["handled"] as? Bool == true
}
if quitKey == nil { fail("the app ended, but not because of Cmd+Q: no handled cef.mac.key_route.quit for key q in \(hostLog.path)") }
print("quit by Cmd+Q: \(quitKey!)")

sleep(40) // a crash report was seen 24 s after its crash
let reports = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs/DiagnosticReports")
let crashes = (try? FileManager.default.contentsOfDirectory(at: reports, includingPropertiesForKeys: [.contentModificationDateKey]))?.filter {
  $0.lastPathComponent.lowercased().hasPrefix("gormlin") && (try! $0.resourceValues(forKeys: [.contentModificationDateKey])).contentModificationDate! > started
} ?? []
for file in crashes { try? FileManager.default.copyItem(at: file, to: out.appendingPathComponent(file.lastPathComponent)) }
if !crashes.isEmpty { fail("crash reports: \(crashes.map(\.lastPathComponent))") }
print("ended by itself, no crash report")
