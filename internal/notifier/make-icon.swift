import AppKit

// Renders switcch's app icon — a rotary selector, orange on dark — into an
// .iconset directory for `iconutil`. Run by `switcch setup`, so no binary
// icon is checked in. Design: docs/superpowers/specs/2026-12-01-switcch-notifier-icon-design.md
//
//   make-icon <out.iconset>

let orangeTop = NSColor(srgbRed: 1.00, green: 0.62, blue: 0.22, alpha: 1) // #FF9E38
let orangeBot = NSColor(srgbRed: 0.96, green: 0.42, blue: 0.05, alpha: 1) // #F56B0D
let bgTop = NSColor(srgbRed: 0.17, green: 0.17, blue: 0.19, alpha: 1)     // #2B2B30
let bgBot = NSColor(srgbRed: 0.06, green: 0.06, blue: 0.07, alpha: 1)     // #0F0F12

guard CommandLine.arguments.count == 2 else {
    FileHandle.standardError.write("usage: make-icon <out.iconset>\n".data(using: .utf8)!)
    exit(2)
}
let out = URL(fileURLWithPath: CommandLine.arguments[1])
try FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)

func fillOrange(_ p: NSBezierPath) {
    NSGraphicsContext.saveGraphicsState()
    p.addClip()
    NSGradient(starting: orangeTop, ending: orangeBot)!.draw(in: p.bounds, angle: -90)
    NSGraphicsContext.restoreGraphicsState()
}

/// The macOS icon grid: an 824/1024 rounded square, centred, room for a shadow.
func background(_ s: CGFloat) {
    let tile = NSRect(x: 100 * s, y: 100 * s, width: 824 * s, height: 824 * s)
    let shape = NSBezierPath(roundedRect: tile, xRadius: 185 * s, yRadius: 185 * s)
    NSGraphicsContext.saveGraphicsState()
    let shadow = NSShadow()
    shadow.shadowColor = NSColor.black.withAlphaComponent(0.35)
    shadow.shadowBlurRadius = 18 * s
    shadow.shadowOffset = NSSize(width: 0, height: -8 * s)
    shadow.set()
    bgBot.setFill()
    shape.fill()
    NSGraphicsContext.restoreGraphicsState()
    NSGraphicsContext.saveGraphicsState()
    shape.addClip()
    NSGradient(starting: bgTop, ending: bgBot)!.draw(in: tile, angle: -90)
    NSGraphicsContext.restoreGraphicsState()
    NSColor.white.withAlphaComponent(0.08).setStroke()
    shape.lineWidth = 4 * s
    shape.stroke()
}

/// The rotary selector: two position marks, an orange knob, and its pointer
/// turned to the right-hand (active) mark.
func rotary(_ s: CGFloat) {
    let c = NSPoint(x: 512 * s, y: 490 * s)
    for deg in [-40.0, 40.0] {
        let a = (90 - deg) * .pi / 180
        let r1 = 300 * s, r2 = 350 * s
        let p = NSBezierPath()
        p.move(to: NSPoint(x: c.x + r1 * cos(a), y: c.y + r1 * sin(a)))
        p.line(to: NSPoint(x: c.x + r2 * cos(a), y: c.y + r2 * sin(a)))
        p.lineWidth = 34 * s
        p.lineCapStyle = .round
        (deg > 0 ? orangeTop : NSColor.white.withAlphaComponent(0.35)).setStroke()
        p.stroke()
    }
    fillOrange(NSBezierPath(ovalIn: NSRect(x: c.x - 230 * s, y: c.y - 230 * s, width: 460 * s, height: 460 * s)))
    let bar = NSBezierPath(roundedRect: NSRect(x: -30 * s, y: -10 * s, width: 60 * s, height: 220 * s), xRadius: 30 * s, yRadius: 30 * s)
    var t = AffineTransform(translationByX: c.x, byY: c.y)
    t.rotate(byDegrees: -40)
    bar.transform(using: t)
    bgBot.setFill()
    bar.fill()
}

func render(_ px: Int) -> Data {
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px, pixelsHigh: px, bitsPerSample: 8,
                               samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                               colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    let s = CGFloat(px) / 1024
    background(s)
    rotary(s)
    NSGraphicsContext.restoreGraphicsState()
    return rep.representation(using: .png, properties: [:])!
}

for base in [16, 32, 128, 256, 512] {
    try render(base).write(to: out.appendingPathComponent("icon_\(base)x\(base).png"))
    try render(base * 2).write(to: out.appendingPathComponent("icon_\(base)x\(base)@2x.png"))
}
