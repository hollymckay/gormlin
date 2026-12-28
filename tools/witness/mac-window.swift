// The packaged Mac app in its own window, used as a person uses it: `open` starts it, a local page is opened in its
// Browser pane and the screen must show both; then the mouse clicks the links it can read on the screen, which save files
// and open tabs and a window (popup-site.mjs), each must be on the disk or on the screen, and Cmd+Q must end the app.
// Until Dec 27 2026 the first link that opened a tab stopped it. Needs the desktop to itself.
//   swift tools/witness/mac-window.swift <Gormlin.app> <new data root> <out dir>
import AppKit
import Vision

let app = URL(fileURLWithPath: CommandLine.arguments[1]).path
let data = URL(fileURLWithPath: CommandLine.arguments[2])
let out = URL(fileURLWithPath: CommandLine.arguments[3])
let started = Date()
var pid: pid_t = 0
let site = Process()
setlinebuf(stdout)
DispatchQueue.global().asyncAfter(deadline: .now() + 360) { print("FAILED: still running after 360 s"); stop() }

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
  stop()
}

func stop() -> Never {
  if pid > 0 { kill(pid, SIGKILL) }
  if site.isRunning { site.terminate() }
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

// The app's windows on the screen, and the process that owns them.
func appWindows() -> [(pid: pid_t, frame: CGRect)] {
  let all = CGWindowListCopyWindowInfo([.optionOnScreenOnly], kCGNullWindowID) as? [[String: Any]] ?? []
  let own = all.filter { ($0[kCGWindowOwnerName as String] as? String)?.lowercased() == "gormlin" && $0[kCGWindowLayer as String] as? Int == 0 }
  return own.map { ($0[kCGWindowOwnerPID as String] as! pid_t, CGRect(dictionaryRepresentation: $0[kCGWindowBounds as String] as! CFDictionary)!) }
}

// The largest of them.
func appWindow() -> (pid: pid_t, frame: CGRect)? {
  appWindows().filter { $0.frame.width > 600 && $0.frame.height > 400 }.max { $0.frame.width * $0.frame.height < $1.frame.width * $1.frame.height }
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

// The lines of text in the picture.
func textLines(_ image: CGImage) -> [VNRecognizedTextObservation] {
  let request = VNRecognizeTextRequest()
  try? VNImageRequestHandler(cgImage: image).perform([request])
  return request.results ?? []
}

func words(_ lines: [VNRecognizedTextObservation]) -> String { lines.compactMap { $0.topCandidates(1).first?.string }.joined(separator: " | ") }

let screen = CGDisplayBounds(CGMainDisplayID())
var clicked: CGPoint? // the click whose effect is awaited

// Where on the screen the text is. Small letters are read wrong at times ("cabfile" for "tabfile"), so every reading counts.
func place(_ part: String, _ lines: [VNRecognizedTextObservation]) -> CGPoint? {
  for line in lines.flatMap({ $0.topCandidates(5) }) {
    guard let range = line.string.range(of: part, options: .caseInsensitive), let box = try? line.boundingBox(for: range)?.boundingBox else { continue }
    return CGPoint(x: screen.minX + box.midX * screen.width, y: screen.minY + (1 - box.midY) * screen.height)
  }
  return nil
}

// Looks at the whole screen until the answer is there. What it saw stays in <name>.png. macOS may ask at any time whether
// the app, or GitHub's own service on its Macs, may look for devices on the network: a person answers that, and clicks once
// more if the question took the click.
func look<T>(_ name: String, _ what: String, _ answer: ([VNRecognizedTextObservation]) -> T?) -> T {
  var last = "nothing", asked = false
  let found = until(40, "\(name): \(what); last seen: \(last)") { () -> T? in
    guard let image = picture(screen, "\(name).png") else { return nil }
    let lines = textLines(image)
    last = words(lines)
    if place("on local networks", lines) != nil, let no = place("t Allow", lines) {
      print("\(name): macOS asks about devices on the local network; answered Don't Allow")
      press(no)
      asked = true
      return nil
    }
    if let found = answer(lines) { return found }
    if asked, let at = clicked { asked = false; press(at) }
    return nil
  }
  clicked = nil
  print("\(name): \(last)")
  return found
}

// Every wanted text is on the screen and none of the gone ones; answers where each wanted one is.
@discardableResult func see(_ name: String, _ wanted: [String], gone: [String] = []) -> [CGPoint] {
  look(name, "\(wanted) on the screen, \(gone) gone") { lines in
    let found = wanted.compactMap { place($0, lines) }
    return found.count == wanted.count && gone.allSatisfy { place($0, lines) == nil } ? found : nil
  }
}

func click(_ at: CGPoint) { clicked = at; press(at) }

// Then the pointer goes to the title bar: over a link the page shows its address, which can cover the text looked for.
func press(_ at: CGPoint, holding: CGEventFlags = [], right: Bool = false) {
  let aside = CGPoint(x: screen.midX, y: screen.minY + 38)
  for (type, to) in [(CGEventType.mouseMoved, at), (right ? .rightMouseDown : .leftMouseDown, at), (right ? .rightMouseUp : .leftMouseUp, at), (.mouseMoved, right ? at : aside)] {
    let event = CGEvent(mouseEventSource: CGEventSource(stateID: .hidSystemState), mouseType: type, mouseCursorPosition: to, mouseButton: right ? .right : .left)!
    event.flags = holding
    event.post(tap: .cghidEventTap)
    usleep(100_000)
  }
}

func command(_ keyCode: CGKeyCode) {
  for down in [true, false] {
    let key = CGEvent(keyboardEventSource: CGEventSource(stateID: .hidSystemState), virtualKey: keyCode, keyDown: down)!
    key.flags = .maskCommand
    key.post(tap: .cghidEventTap)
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
  let text = words(textLines(image))
  if text.contains("macOS permissions") { fail("the app asks about macOS permissions before computer use is needed") }
  guard let (box, middle) = magenta(image) else { seen = "no pixel of the page; words: \(text)"; return nil }
  seen = "page at \(box), its middle \(Int(middle * 100))% painted; words: \(text)"
  return box.width * box.height > 0.25 && middle > 0.99 && ["Board", "Jobs", "Admin"].allSatisfy(text.contains) ? true : nil
}
print("seen: \(seen)")

let said = Pipe()
site.executableURL = URL(fileURLWithPath: "/usr/bin/env")
site.arguments = ["node", "tools/witness/popup-site.mjs"]
site.standardOutput = said
try! site.run()
let address = String(decoding: said.fileHandleForReading.availableData, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
let first = "This is the first page"
// The first page in a tab of its own, opened from outside as a link in a mail is.
func openFirstPage() { run("/usr/bin/open", "-a", app, address) }

// Clicks the link on the first page and waits for the file, whole, in the Downloads folder.
var files: [URL] = []
func save(_ link: String, _ file: String, with press: (CGPoint) -> Void = click) {
  let saved = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Downloads/\(file)")
  if FileManager.default.fileExists(atPath: saved.path) { fail("\(saved.path) is there already; move it away first") }
  press(see("before-\(file)", [link, address])[0])
  look("after-\(file)", "\(saved.path) with its bytes") { _ in (try? String(contentsOf: saved, encoding: .utf8)) == "bytes of \(file)" ? () : nil }
  print("saved: \(saved.path)")
  files.append(saved)
}

openFirstPage()
save("Save an ordinary file", "plainfile.txt")
save("Save an archive", "archive.zip")
save("Save a program", "program.dmg")
save("Save what the page made", "madefile.txt")

// The app has as many windows with one tab as with the next; one more is a window over it. Small ones are hints and lists.
func windows() -> Int { appWindows().filter { $0.frame.height > 200 }.count }
func need(_ count: Int, _ when: String) {
  _ = until(10, "\(count) windows \(when), there are \(windows())") { windows() == count ? true : nil }
}

// The page's address stands in the app's own address bar.
let link = see("1-first-page", ["Open the second page", first])[0]
let usual = windows()
click(link)
let next = see("2-new-tab", ["Open the third page", "This is the second page", "\(address)second"], gone: [first])[0]
need(usual, "with the new tab")
click(next)
see("3-tab-from-that-tab", ["This is the third page", "\(address)third"], gone: ["This is the second page"])
need(usual, "with the tab from that tab")

// Presses the close button of the small window, which is as wide as the page asked for.
func closeSmallWindow(_ width: CGFloat) {
  guard let small = appWindows().first(where: { $0.frame.width == width })?.frame else { fail("no window \(width) wide, as the page asked for: \(appWindows())") }
  print("small window: \(small)")
  press(CGPoint(x: small.minX + 14, y: small.minY + 14))
}

openFirstPage()
click(see("4-first-page", ["Open a small window", first])[0])
let small = see("5-new-window", ["Close it again", "This is the small window", "Title of it"])[0]
need(usual + 1, "with the window a page asked for")
click(small)
let again = see("6-closed-by-the-page", ["Open a small window", "Windows closed: 1"], gone: ["This is the small window"])[0]
need(usual, "after the page closed the small one")
click(again)
see("7-new-window-again", ["This is the small window", "Title of it"])
closeSmallWindow(520)
see("8-closed-by-its-button", ["Windows closed: 2"], gone: ["This is the small window"])
need(usual, "after its button closed the small one")

// A sign-in as with Google, on a stand-in for it: a small window goes to another site, the person agrees there, and the
// page is signed in with the window gone.
click(see("8-before-sign-in", ["Sign in", address], gone: ["Signed in as"])[0])
let agree = see("8-sign-in-window", ["Continue as Test Person", "Another site asks who you are"])[0]
need(usual + 1, "with the sign-in")
if !appWindows().contains(where: { $0.frame.width == 500 }) { fail("no sign-in window 500 wide: \(appWindows())") }
click(agree)
see("8-signed-in", ["Signed in as Test Person", address], gone: ["Continue as Test Person", "Another site asks who you are"])
need(usual, "after the sign-in")

// Shift+click opens a window, as in every browser.
press(see("8-before-shift-click", ["Shift page", address])[0], holding: .maskShift)
see("8-window-of-its-own", ["This page stands apart"])
need(usual + 1, "after Shift+click")
closeSmallWindow(1000)
see("8-after-shift-click", ["Shift page", address], gone: ["This page stands apart"])
need(usual, "after the window of its own was closed")

// The tab and the window are gone by themselves, and the page the link was on is there again (gormlin_bugs:834).
save("Save from a new tab", "newtab.txt")
let left = ["+1", "+2"] // what the strip shows when it has more tabs than the six before
see("9-back-from-the-tab", ["Signed in as Test Person", "Save from an own window", address], gone: left)
need(usual, "after the file from a new tab")
save("Save from an own window", "windowfile.txt")
need(usual, "after the file from an own window")
see("9-back-from-the-window", ["Windows closed: 3", "Save from an own window", address], gone: left)
save("Command file", "besidefile.txt") { press($0, holding: .maskCommand) }
see("9-back-from-the-tab-beside", ["Windows closed: 3", "Command file", address], gone: left)
need(usual, "after the file from a tab beside")
save("Menu file", "menufile.txt") {
  press($0, right: true)
  press(see("9-menu", ["Open link in new tab"])[0])
}
see("9-back-from-the-menu", ["Windows closed: 3", "Menu file", address], gone: left)
need(usual, "after the file from the page's menu")
command(38) // J
// The newest stand on top; the list has room for four and a half.
see("10-downloads", files.suffix(4).flatMap { [$0.lastPathComponent, "Done, \("bytes of \($0.lastPathComponent)".count) B"] }, gone: ["Cancelled", "Failed after", "Not saved"])
// The list has its Close button right of "Clear finished".
func closeDownloads(_ name: String) { let clear = see(name, ["Clear finished"])[0]; press(CGPoint(x: clear.x + 75, y: clear.y)) }
closeDownloads("10-close")

// Back on the page while the file still comes; its row moves, stops, goes on and ends.
func percent(_ lines: [VNRecognizedTextObservation]) -> Int? {
  let text = words(lines)
  guard let found = text.range(of: "[0-9]+ ?%", options: .regularExpression) else { return nil }
  return Int(text[found].filter(\.isNumber))
}
files.append(FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Downloads/slowfile.txt"))
click(see("11-before-slow-file", ["Slow file", address], gone: ["DOWNLOADS"])[0])
see("12-back-while-it-comes", ["Windows closed: 3", "Slow file", address], gone: left)
command(38)
let part = look("13-it-comes", "how much of the file is there") { place("slowfile.txt", $0) == nil ? nil : percent($0) }
look("14-it-moves", "more than \(part)% of the file") { (percent($0) ?? 0) > part ? () : nil }
click(see("15-before-pause", ["Pause", "slowfile.txt"])[0])
click(see("16-paused", ["Resume", "Paused, "])[0])
see("17-done", ["slowfile.txt", "Done, \(30 * "bytes of slowfile.txt".count) B"], gone: ["Paused, "])
closeDownloads("17-close")
for file in files { try! FileManager.default.moveItem(at: file, to: out.appendingPathComponent(file.lastPathComponent)) }

// Quitting does not wait for a file that is still on its way.
click(see("18-before-endless-file", ["Endless file", address], gone: ["DOWNLOADS"])[0])
see("19-back-while-it-comes", ["Windows closed: 3", "Endless file", address], gone: left)
command(12) // Q
let pressed = Date()
_ = until(60, "the app gone after Cmd+Q") { kill(pid, 0) == 0 ? nil : true }
print("gone \(Int(Date().timeIntervalSince(pressed) * 1000)) ms after Cmd+Q")

site.terminate()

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
