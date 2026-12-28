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

struct Broken: Error, CustomStringConvertible { let description: String }
func fail(_ why: String) throws -> Never { throw Broken(description: why) }

// Before the first step a failure ends the walk.
func must<T>(_ body: () throws -> T) -> T {
  do { return try body() } catch { end("\(error)") }
}

func end(_ why: String) -> Never {
  print("FAILED: \(why)")
  run("/usr/sbin/screencapture", "-x", out.appendingPathComponent("failed.png").path)
  stop()
}

func stop() -> Never {
  if pid > 0 { kill(pid, SIGKILL) }
  if site.isRunning { site.terminate() }
  exit(1)
}

func until<T>(_ seconds: Double, _ what: @autoclosure () -> String, _ look: () throws -> T?) throws -> T {
  let last = Date() + seconds
  while Date() < last {
    if let found = try look() { return found }
    usleep(200_000)
  }
  try fail("not within \(Int(seconds)) s: \(what())")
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
@discardableResult func look<T>(_ name: String, _ what: String, _ answer: ([VNRecognizedTextObservation]) -> T?) throws -> T {
  var last = "nothing", asked = false
  let found = try until(40, "\(name): \(what); last seen: \(last)") { () -> T? in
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
@discardableResult func see(_ name: String, _ wanted: [String], gone: [String] = []) throws -> [CGPoint] {
  try look(name, "\(wanted) on the screen, \(gone) gone") { lines in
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
else { end("this Mac has no logged-in desktop, so the app has no screen to draw its window on") }

let page = out.appendingPathComponent("page.html")
try! FileManager.default.createDirectory(at: data, withIntermediateDirectories: true)
try! #"{"onboarding": "skipped"}"#.write(to: data.appendingPathComponent("gormlin.json"), atomically: true, encoding: .utf8)
try! "<title>witness page</title><body><script>document.body.style.background = '#ff00ff'</script>".write(to: page, atomically: true, encoding: .utf8)

run("/usr/bin/open", app, "--args", "--data-root", data.path, "--browser-mock-keychain", "--log-level=info")
pid = must { try until(90, "a Gormlin window on the screen") { appWindow()?.pid } }
print("window: pid \(pid), \(appWindow()!.frame)")
run("/usr/bin/open", "-a", app, page.path)

var seen = "nothing"
_ = must { try until(90, "the interface and the local page in the app's window; last seen: \(seen)") { () -> Bool? in
  guard let window = appWindow(), let image = picture(window.frame, "window.png") else { seen = "no window or no picture of it"; return nil }
  let text = words(textLines(image))
  if text.contains("macOS permissions") { end("the app asks about macOS permissions before computer use is needed") }
  guard let (box, middle) = magenta(image) else { seen = "no pixel of the page; words: \(text)"; return nil }
  seen = "page at \(box), its middle \(Int(middle * 100))% painted; words: \(text)"
  return box.width * box.height > 0.25 && middle > 0.99 && ["Board", "Jobs", "Admin"].allSatisfy(text.contains) ? true : nil
} }
print("seen: \(seen)")

let said = Pipe()
site.executableURL = URL(fileURLWithPath: "/usr/bin/env")
site.arguments = ["node", "tools/witness/popup-site.mjs"]
site.standardOutput = said
try! site.run()
let address = String(decoding: said.fileHandleForReading.availableData, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
let first = "This is the first page"
let downloads = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Downloads")

// What stands in the Downloads folder, each second, when it has changed: the names Chromium gives a file on its way.
DispatchQueue.global().async {
  var last = ""
  while true {
    let now = ((try? FileManager.default.contentsOfDirectory(atPath: downloads.path)) ?? []).sorted().map { name -> String in
      let size = (try? FileManager.default.attributesOfItem(atPath: downloads.appendingPathComponent(name).path))?[.size] as? Int
      return "\(name):\(size.map(String.init) ?? "gone")"
    }.joined(separator: " ")
    if now != last { last = now; print("in Downloads: \(now)") }
    sleep(1)
  }
}

// A step that breaks leaves its picture, and the walk goes on with the next one on a first page of its own.
var broken: [String] = []
var heading = first // what the first page says now
var closed = 0 // the windows it has seen closing
var tabs = 0 // N in the strip's "+N": the tabs it has no room for
func step(_ name: String, _ body: () throws -> Void) {
  do {
    try body()
    print("WORKS: \(name)")
  } catch {
    broken.append(name)
    print("BROKEN: \(name): \(error)")
    run("/usr/sbin/screencapture", "-x", out.appendingPathComponent("broken-\(broken.count).png").path)
    if let main = appWindow()?.frame {
      for left in appWindows().map({ $0.frame }) where left.height > 200 && left != main { press(CGPoint(x: left.minX + 14, y: left.minY + 14)) }
    }
    if let image = picture(screen, "after-broken-\(broken.count).png"), let clear = place("Clear finished", textLines(image)) { press(CGPoint(x: clear.x + 75, y: clear.y)) }
    openFirstPage()
    (heading, closed) = (first, 0)
  }
}

// The first page in a tab of its own, opened from outside as a link in a mail is.
func openFirstPage() { run("/usr/bin/open", "-a", app, address) }

func hidden(_ lines: [VNRecognizedTextObservation]) -> Int {
  lines.compactMap { $0.topCandidates(1).first?.string }.first { $0.range(of: "^\\+[0-9]+$", options: .regularExpression) != nil }.flatMap { Int($0.dropFirst()) } ?? 0
}

// The first page stands there with the link on it; answers where the link is, and notes the tabs.
func onFirstPage(_ name: String, _ link: String) throws -> CGPoint {
  try look(name, "\(link) on the first page, which says \(heading)") { lines in
    guard place(heading, lines) != nil, place(address, lines) != nil, place("DOWNLOADS", lines) == nil, let at = place(link, lines) else { return nil }
    tabs = hidden(lines)
    return at
  }
}

// It is there again, and the strip has no tab more than before.
func backOnFirstPage(_ name: String, _ link: String) throws {
  try look(name, "the first page with \(heading) and \(link), and no tab left over") { lines in
    [heading, link, address].allSatisfy { place($0, lines) != nil } && place("about:bl", lines) == nil && hidden(lines) == tabs ? () : nil
  }
}

// Clicks the link on the first page and waits for the file, whole, in the Downloads folder.
var files: [(name: String, size: Int)] = []
func save(_ link: String, _ file: String, pieces: Int = 1, back: Bool = false, with press: (CGPoint) throws -> Void = { click($0) }) throws {
  let saved = downloads.appendingPathComponent(file), whole = String(repeating: "bytes of \(file)", count: pieces)
  if FileManager.default.fileExists(atPath: saved.path) { try fail("\(saved.path) is there already; move it away first") }
  try press(onFirstPage("before-\(file)", link))
  if back { try backOnFirstPage("back-\(file)", link) }
  if pieces > 1 { print("\(file) while the first page is back: \((try? Data(contentsOf: saved).count) ?? 0) of \(whole.count) bytes") }
  try look("after-\(file)", "\(saved.path) with its bytes") { _ in (try? String(contentsOf: saved, encoding: .utf8)) == whole ? () : nil }
  print("saved: \(saved.path)")
  files.append((file, whole.count))
}

openFirstPage()
step("an ordinary file") { try save("Save an ordinary file", "plainfile.txt") }
step("an archive") { try save("Save an archive", "archive.zip") }
step("a program") { try save("Save a program", "program.dmg") }
step("a file the page made") { try save("Save what the page made", "madefile.txt") }

// The app has as many windows with one tab as with the next; one more is a window over it. Small ones are hints and lists.
func windows() -> Int { appWindows().filter { $0.frame.height > 200 }.count }
let usual = windows()
func need(_ count: Int, _ when: String) throws {
  _ = try until(10, "\(count) windows \(when), there are \(windows())") { windows() == count ? true : nil }
}

func press(middle at: CGPoint) {
  for type in [CGEventType.mouseMoved, .otherMouseDown, .otherMouseUp] {
    CGEvent(mouseEventSource: CGEventSource(stateID: .hidSystemState), mouseType: type, mouseCursorPosition: at, mouseButton: .center)!.post(tap: .cghidEventTap)
    usleep(100_000)
  }
}

// Presses the close button of the small window, which is as wide as the page asked for.
func closeSmallWindow(_ width: CGFloat) throws {
  guard let small = appWindows().first(where: { $0.frame.width == width })?.frame else { try fail("no window \(width) wide, as the page asked for: \(appWindows())") }
  print("small window: \(small)")
  press(CGPoint(x: small.minX + 14, y: small.minY + 14))
}

// The page's address stands in the app's own address bar.
step("a link that opens a tab, and one in that tab") {
  click(try onFirstPage("1-first-page", "Open the second page"))
  let next = try see("2-new-tab", ["Open the third page", "This is the second page", "\(address)second"], gone: [first])[0]
  try need(usual, "with the new tab")
  click(next)
  try see("3-tab-from-that-tab", ["This is the third page", "\(address)third"], gone: ["This is the second page"])
  try need(usual, "with the tab from that tab")
}
openFirstPage()
(heading, closed) = (first, 0)

step("a small window, closed by its page") {
  click(try onFirstPage("4-first-page", "Open a small window"))
  let link = try see("5-new-window", ["Close it again", "This is the small window", "Title of it"])[0]
  try need(usual + 1, "with the window a page asked for")
  click(link)
  closed += 1
  heading = "Windows closed: \(closed)"
  try see("6-closed-by-the-page", ["Open a small window", heading], gone: ["This is the small window"])
  try need(usual, "after the page closed the small one")
}
step("a small window, closed by its button") {
  click(try onFirstPage("6-first-page", "Open a small window"))
  try see("7-new-window-again", ["This is the small window", "Title of it"])
  try closeSmallWindow(520)
  closed += 1
  heading = "Windows closed: \(closed)"
  try see("8-closed-by-its-button", [heading], gone: ["This is the small window"])
  try need(usual, "after its button closed the small one")
}

step("a small window where the page asked for it") {
  click(try onFirstPage("8-before-placed", "Placed one"))
  try see("8-placed", ["This page stands apart"])
  guard let at = appWindows().first(where: { $0.frame.width == 400 })?.frame else { try fail("no window 400 wide: \(appWindows())") }
  if abs(at.minX - 60) > 2 || abs(at.minY - 300) > 2 { try fail("it stands at \(at.minX), \(at.minY), asked for was 60, 300") }
  try closeSmallWindow(400)
  try need(usual, "after the placed one was closed")
}

// A sign-in as with Google, on a stand-in for it: a small window goes to another site, the person agrees there, and the
// page is signed in with the window gone.
step("a sign-in in a small window") {
  click(try onFirstPage("8-before-sign-in", "Sign in"))
  let agree = try see("8-sign-in-window", ["Continue as Test Person", "Another site asks who you are"])[0]
  try need(usual + 1, "with the sign-in")
  if !appWindows().contains(where: { $0.frame.width == 500 }) { try fail("no sign-in window 500 wide: \(appWindows())") }
  click(agree)
  heading = "Signed in as Test Person"
  try see("8-signed-in", [heading, address], gone: ["Continue as Test Person", "Another site asks who you are"])
  try need(usual, "after the sign-in")
}

// Shift+click opens a window, as in every browser.
step("Shift+click on a page") {
  press(try onFirstPage("8-before-shift-click", "Shift page"), holding: .maskShift)
  try see("8-window-of-its-own", ["This page stands apart"])
  try need(usual + 1, "after Shift+click")
  try closeSmallWindow(1000)
  try see("8-after-shift-click", [heading, "Shift page", address], gone: ["This page stands apart"])
  try need(usual, "after the window of its own was closed")
}

// The tab and the window are gone by themselves, and the page the link was on is there again (gormlin_bugs:834).
step("a file from a new tab") {
  try save("Save from a new tab", "newtab.txt", back: true)
  try need(usual, "after the file from a new tab")
}
step("a file from a small window") {
  try save("Save from an own window", "windowfile.txt")
  closed += 1
  heading = "Windows closed: \(closed)"
  try backOnFirstPage("9-back-from-the-window", "Save from an own window")
  try need(usual, "after the file from an own window")
}
step("Command+click on a slow file") {
  try save("Command file", "besidefile.txt", pieces: 10, back: true) { press($0, holding: .maskCommand) }
  try backOnFirstPage("9-back-from-the-tab-beside", "Command file")
  try need(usual, "after the file from a tab beside")
}
step("a file by the page's menu") {
  try save("Menu file", "menufile.txt", back: true) {
    press($0, right: true)
    press(try see("9-menu", ["Open link in new tab"])[0])
  }
  try need(usual, "after the file from the page's menu")
}

// The list has its Close button right of "Clear finished".
func closeDownloads(_ name: String) throws { let clear = try see(name, ["Clear finished"])[0]; press(CGPoint(x: clear.x + 75, y: clear.y)) }
step("their rows in Downloads say Done") {
  command(38) // J
  // The newest stand on top; the list has room for four and a half.
  try see("10-downloads", files.suffix(4).flatMap { [$0.name, "Done, \($0.size) B"] }, gone: ["Cancelled", "Failed after", "Not saved"])
  try closeDownloads("10-close")
}

// Back on the page while the file still comes; its row moves, stops, goes on and ends.
func percent(_ lines: [VNRecognizedTextObservation]) -> Int? {
  let text = words(lines)
  guard let found = text.range(of: "[0-9]+ ?%", options: .regularExpression) else { return nil }
  return Int(text[found].filter(\.isNumber))
}
step("a slow file from a new tab: its row moves, stops, goes on and ends") {
  click(try onFirstPage("11-before-slow-file", "Slow file"))
  try backOnFirstPage("12-back-while-it-comes", "Slow file")
  command(38)
  let part = try look("13-it-comes", "how much of the file is there") { place("slowfile.txt", $0) == nil ? nil : percent($0) }
  try look("14-it-moves", "more than \(part)% of the file") { (percent($0) ?? 0) > part ? () : nil }
  click(try see("15-before-pause", ["Pause", "slowfile.txt"])[0])
  click(try see("16-paused", ["Resume", "Paused, "])[0])
  try see("17-done", ["slowfile.txt", "Done, \(30 * "bytes of slowfile.txt".count) B"], gone: ["Paused, "])
  files.append(("slowfile.txt", 0))
  try closeDownloads("17-close")
}
for file in files { try? FileManager.default.moveItem(at: downloads.appendingPathComponent(file.name), to: out.appendingPathComponent(file.name)) }

// The tab comes beside; the first page stays. The Trail and the tab both have its title.
step("Command+click on a page") {
  press(try onFirstPage("18-before-command-click", "Shift page"), holding: .maskCommand)
  try see("18-tab-beside", ["Apart", heading, "Shift page", address], gone: ["This page stands apart"])
  try need(usual, "after Command+click")
}

step("middle click on a page") {
  press(middle: try onFirstPage("18-before-middle-click", "Shift page"))
  try see("18-tab-by-middle-click", ["Apart", heading, "Shift page", address], gone: ["This page stands apart"])
  try look("18-one-tab-more", "a second Apart in the trail, after Command+click's") { $0.filter { $0.topCandidates(1).first?.string == "Apart" }.count > 1 ? () : nil }
}

// Quitting does not wait for a file that is still on its way.
step("quitting while a file comes") {
  click(try onFirstPage("19-before-endless-file", "Endless file"))
  try backOnFirstPage("19-back-while-it-comes", "Endless file")
  command(12) // Q
  let pressed = Date()
  _ = try until(60, "the app gone after Cmd+Q") { kill(pid, 0) == 0 ? nil : true }
  print("gone \(Int(Date().timeIntervalSince(pressed) * 1000)) ms after Cmd+Q")

  // macOS notes how an app that `open` started has ended: (0, 0, 0) by itself, (2, 9, 9) killed by signal 9.
  let ending = try until(20, "macOS's record of how the app ended") { () -> String? in
    run("/usr/bin/log", "show", "--last", "2m", "--style", "compact", "--predicate", "process == 'runningboardd' AND eventMessage CONTAINS ':\(pid)] termination reported by launchd'")
      .split(separator: "\n").last { $0.contains("reported by launchd (") }.map { String($0[$0.range(of: "launchd (")!.upperBound...]) }
  }
  if ending != "0, 0, 0)" { try fail("the app did not end by itself; macOS recorded (\(ending)") }

  // The app logs the key press it quits on (internal/browser/cef/mac_key_route_darwin.go). SIGTERM ends it just as cleanly.
  let hostLog = data.appendingPathComponent("logs/gormlin.log.jsonl")
  guard let lines = try? String(contentsOf: hostLog, encoding: .utf8) else { try fail("the app ended, but its log \(hostLog.path) cannot be read") }
  let quitKey = lines.split(separator: "\n").last {
    let record = (try? JSONSerialization.jsonObject(with: Data($0.utf8))) as? [String: Any]
    return record?["msg"] as? String == "cef.mac.key_route.quit" && record?["key"] as? String == "q" && record?["handled"] as? Bool == true
  }
  if quitKey == nil { try fail("the app ended, but not because of Cmd+Q: no handled cef.mac.key_route.quit for key q in \(hostLog.path)") }
  print("quit by Cmd+Q: \(quitKey!)")
}
if kill(pid, 0) == 0 { kill(pid, SIGKILL) }
site.terminate()

sleep(40) // a crash report was seen 24 s after its crash
let reports = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs/DiagnosticReports")
let crashes = (try? FileManager.default.contentsOfDirectory(at: reports, includingPropertiesForKeys: [.contentModificationDateKey]))?.filter {
  $0.lastPathComponent.lowercased().hasPrefix("gormlin") && (try! $0.resourceValues(forKeys: [.contentModificationDateKey])).contentModificationDate! > started
} ?? []
for file in crashes { try? FileManager.default.copyItem(at: file, to: out.appendingPathComponent(file.lastPathComponent)) }
if !crashes.isEmpty { print("BROKEN: crash reports: \(crashes.map(\.lastPathComponent))"); exit(1) }
if !broken.isEmpty { print("FAILED: \(broken.count) steps are broken: \(broken)"); exit(1) }
print("ended by itself, no crash report")
