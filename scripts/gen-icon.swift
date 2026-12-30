#!/usr/bin/swift
// gen-icon.swift draws the Agent Lite brand emblem and writes every asset
// that is made from it. Run it from anywhere:
//
//     /usr/bin/swift scripts/gen-icon.swift [preview.png]
//
//   app/resources/icon.png   1024x1024 RGBA app icon (824pt body, Apple grid)
//   app/resources/icon.svg   the same icon as a vector
//   preview.png              QA contact sheet (/tmp/al_logo_preview_sheet.png)
//
// The emblem: four curved leaves, one per quadrant, each the last one turned
// by 90 degrees. Every leaf's swept edge nests into the hollow of the next, and
// their rounded inner corners leave a four-pointed star open in the middle.
//
// `facet` and `fold` below are the one geometry. The app draws the same
// numbers in app/internal/theme/theme.go (markFacet, markFold); the menu bar
// icon rasterizes theme.MarkOutline. Change them together.

import AppKit
import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

// MARK: - Geometry

typealias P = CGPoint
func pt(_ x: Double, _ y: Double) -> P { P(x: x, y: y) }

/// A closed outline: a start and cubic segments (control, control, end).
struct Outline {
    let start: P
    let curves: [(P, P, P)]
}

/// The top-left leaf in its cell: (0,0) is the emblem's outer corner and
/// (1,1) the corner nearest its center; y points down. The leading tip
/// reaches past x = 1, over the hollow of the next leaf.
let facet = Outline(start: pt(0, 0.62), curves: [
    (pt(0, 0.25), pt(0.25, 0), pt(0.64, 0)),                    // broad outer shoulder
    (pt(0.83, 0), pt(1.02, 0), pt(1.208, 0)),                   // top edge
    (pt(1.265, 0), pt(1.303, 0.034), pt(1.305, 0.085)),         // leading tip
    (pt(1.31, 0.247), pt(1.289, 0.397), pt(1.239, 0.546)),      // swept edge
    (pt(1.158, 0.787), pt(0.882, 0.873), pt(0.546, 0.761)),     // inner corner: the star
    (pt(0.397, 0.711), pt(0.247, 0.69), pt(0.085, 0.695)),      // hollow for the next leaf
    (pt(0.034, 0.697), pt(0, 0.667), pt(0, 0.62)),              // heel
])

/// The leaf's lit outer plane, down to the crease from tip to heel.
let fold = Outline(start: pt(0, 0.62), curves: [
    (pt(0, 0.25), pt(0.25, 0), pt(0.64, 0)),
    (pt(0.83, 0), pt(1.02, 0), pt(1.208, 0)),
    (pt(1.236, 0), pt(1.26, 0.009), pt(1.277, 0.023)),
    (pt(0.738, 0.232), pt(0.312, 0.454), pt(0.023, 0.676)),     // crease
    (pt(0.009, 0.662), pt(0, 0.643), pt(0, 0.62)),
])

/// Turns a cell point into canvas space for leaf `turn` (clockwise from the
/// top left). `unit` is the cell's size, `channel` the space between cells.
func place(_ p: P, turn: Int, center: P, unit: CGFloat, channel: CGFloat) -> P {
    var x = (p.x - 1) * unit - channel / 2, y = (p.y - 1) * unit - channel / 2
    for _ in 0..<turn { (x, y) = (-y, x) }
    return P(x: center.x + x, y: center.y + y)
}

func placed(_ o: Outline, turn: Int, center: P, unit: CGFloat, channel: CGFloat) -> Outline {
    func f(_ p: P) -> P { place(p, turn: turn, center: center, unit: unit, channel: channel) }
    return Outline(start: f(o.start), curves: o.curves.map { (f($0.0), f($0.1), f($0.2)) })
}

/// The app icon body on Apple's grid: straight sides joined by continuous
/// corners. Each corner is a quarter of the superellipse |x|^n + |y|^n = 1.
/// Its curvature starts from zero, so it leaves the side without a seam. The
/// reach (1.528665 r for a nominal radius r) is that of Apple's own corner,
/// and n = 3.25 puts its diagonal where a circle of radius r has it.
func squircle(center c: P, half a: CGFloat, radius r: CGFloat, n: Double = 3.25, steps: Int = 8) -> Outline {
    let reach = 1.528665 * r
    // The bottom-right quarter by polar angle, from the right side down.
    func at(_ t: Double) -> P {
        let k = pow(pow(abs(cos(t)), n) + pow(abs(sin(t)), n), -1 / n)
        return P(x: a - reach + reach * k * cos(t), y: a - reach + reach * k * sin(t))
    }
    func slope(_ t: Double) -> P {
        let h = 1e-5, p = at(t + h), q = at(t - h)
        return P(x: (p.x - q.x) / (2 * h), y: (p.y - q.y) / (2 * h))
    }
    let dt = Double.pi / 2 / Double(steps)
    var curves: [(P, P, P)] = []
    for turn in 0..<4 {
        func f(_ p: P) -> P {
            var (x, y) = (p.x, p.y)
            for _ in 0..<turn { (x, y) = (-y, x) }
            return P(x: c.x + x, y: c.y + y)
        }
        for i in 0..<steps {
            let t0 = Double(i) * dt, t1 = t0 + dt
            let p0 = at(t0), p1 = at(t1), d0 = slope(t0), d1 = slope(t1)
            curves.append((f(P(x: p0.x + d0.x * dt / 3, y: p0.y + d0.y * dt / 3)),
                           f(P(x: p1.x - d1.x * dt / 3, y: p1.y - d1.y * dt / 3)), f(p1)))
        }
        // The straight side to the next corner.
        let s = P(x: a - reach, y: a), e = P(x: reach - a, y: a)
        curves.append((f(P(x: s.x + (e.x - s.x) / 3, y: a)), f(P(x: e.x - (e.x - s.x) / 3, y: a)), f(e)))
    }
    return Outline(start: P(x: c.x + a, y: c.y + a - reach), curves: curves)
}

extension Outline {
    var cg: CGPath {
        let p = CGMutablePath()
        p.move(to: start)
        for c in curves { p.addCurve(to: c.2, control1: c.0, control2: c.1) }
        p.closeSubpath()
        return p
    }
    var svg: String {
        func n(_ v: CGFloat) -> String {
            let r = (v * 100).rounded() / 100
            return r == r.rounded() ? String(Int(r)) : String(format: "%g", r)
        }
        func s(_ p: P) -> String { n(p.x) + " " + n(p.y) }
        return "M" + s(start) + curves.map { "C\(s($0.0)) \(s($0.1)) \(s($0.2))" }.joined() + "Z"
    }
}

// MARK: - Color

let space = CGColorSpace(name: CGColorSpace.sRGB)!

func hex(_ s: String, _ a: CGFloat = 1) -> CGColor {
    let v = Int(s.dropFirst(), radix: 16)!
    return CGColor(colorSpace: space, components: [
        CGFloat(v >> 16 & 255) / 255, CGFloat(v >> 8 & 255) / 255, CGFloat(v & 255) / 255, a])!
}

func gradient(_ stops: [(CGFloat, CGColor)]) -> CGGradient {
    CGGradient(colorsSpace: space, colors: stops.map { $0.1 } as CFArray, locations: stops.map { $0.0 })!
}

/// One leaf's colors. `light` to `deep` is the icon's body gradient, `mid`
/// and `lit` the two flat planes the app paints (theme.go markTones).
struct Tone { let name, light, deep, mid, lit: String }

/// Clockwise from the top left.
let tones = [
    Tone(name: "coral", light: "#F09C82", deep: "#D96548", mid: "#DE7053", lit: "#F0A087"),
    Tone(name: "ochre", light: "#ECC778", deep: "#C9963B", mid: "#D09F45", lit: "#EAC36F"),
    Tone(name: "teal", light: "#7ED0D6", deep: "#3B9BA3", mid: "#46A4AC", lit: "#7CCDD3"),
    Tone(name: "iris", light: "#94B4EE", deep: "#4D74CC", mid: "#5F84D7", lit: "#97B5EE"),
]

// MARK: - App icon

let canvas: CGFloat = 1024
let mid = P(x: 512, y: 512)
let bodyHalf: CGFloat = 412           // [100, 924]
let emblemUnit: CGFloat = 260, emblemChannel: CGFloat = 40
let body = squircle(center: mid, half: bodyHalf, radius: 185.4)

func clipped(_ c: CGContext, _ path: CGPath, _ draw: () -> Void) {
    c.saveGState(); c.addPath(path); c.clip(); draw(); c.restoreGState()
}

func linear(_ c: CGContext, _ g: CGGradient, _ a: P, _ b: P) {
    c.drawLinearGradient(g, start: a, end: b, options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
}

func radial(_ c: CGContext, _ g: CGGradient, _ at: P, _ r: CGFloat) {
    c.drawRadialGradient(g, startCenter: at, startRadius: 0, endCenter: at, endRadius: r, options: [])
}

/// Fills a path with a drop shadow. CoreGraphics measures shadows in device
/// pixels with y up, whatever the transform; `scale` converts.
func shadowed(_ c: CGContext, _ path: CGPath, fill: CGColor, dy: CGFloat, blur: CGFloat, color: CGColor, scale: CGFloat) {
    c.saveGState()
    c.setShadow(offset: CGSize(width: 0, height: -dy * scale), blur: blur * scale, color: color)
    c.addPath(path); c.setFillColor(fill); c.fillPath()
    c.restoreGState()
}

/// A light line just inside a path's edge.
func rim(_ c: CGContext, _ path: CGPath, width: CGFloat, _ g: CGGradient, _ a: P, _ b: P) {
    clipped(c, path) {
        c.addPath(path); c.setLineWidth(width * 2); c.replacePathWithStrokedPath(); c.clip()
        linear(c, g, a, b)
    }
}

/// Draws the icon in a 1024-unit, y-down space.
func drawIcon(_ c: CGContext, scale: CGFloat) {
    // Body: two drop shadows that die out inside the 100-unit margin.
    let tile = body.cg
    shadowed(c, tile, fill: hex("#14131A"), dy: 14, blur: 44, color: hex("#0A0910", 0.34), scale: scale)
    shadowed(c, tile, fill: hex("#14131A"), dy: 4, blur: 10, color: hex("#0A0910", 0.26), scale: scale)
    clipped(c, tile) {
        linear(c, gradient([(0, hex("#35323F")), (0.45, hex("#211F2A")), (1, hex("#14131A"))]), pt(420, 100), pt(604, 924))
        radial(c, gradient([(0, hex("#FFE9D2", 0.13)), (1, hex("#FFE9D2", 0))]), pt(330, 90), 620)
        radial(c, gradient([(0, hex("#FFE3C4", 0.08)), (1, hex("#FFE3C4", 0))]), mid, 380)
    }
    rim(c, tile, width: 2.5, gradient([(0, hex("#FFFDF9", 0.42)), (0.35, hex("#FFFDF9", 0.14)), (1, hex("#FFFDF9", 0.13))]), pt(512, 100), pt(512, 924))

    // Leaves: shadows first, so that none falls on a neighbor.
    let leaves = (0..<4).map { placed(facet, turn: $0, center: mid, unit: emblemUnit, channel: emblemChannel).cg }
    let folds = (0..<4).map { placed(fold, turn: $0, center: mid, unit: emblemUnit, channel: emblemChannel).cg }
    for leaf in leaves {
        shadowed(c, leaf, fill: hex("#14131A"), dy: 18, blur: 36, color: hex("#07060B", 0.55), scale: scale)
        shadowed(c, leaf, fill: hex("#14131A"), dy: 4, blur: 8, color: hex("#07060B", 0.45), scale: scale)
    }
    // The core's light spills into the star.
    radial(c, gradient([(0, hex("#FFDDB8", 0.13)), (1, hex("#FFDDB8", 0))]), mid, 200)

    for i in 0..<4 {
        let t = tones[i]
        func at(_ x: Double, _ y: Double) -> P { place(pt(x, y), turn: i, center: mid, unit: emblemUnit, channel: emblemChannel) }
        clipped(c, leaves[i]) {
            // Lower plane, deepening away from the crease.
            linear(c, gradient([(0, hex(t.mid)), (1, hex(t.deep))]), at(0.45, 0.35), at(0.98, 0.80))
        }
        // Upper plane, casting a soft edge along the crease.
        clipped(c, leaves[i]) {
            shadowed(c, folds[i], fill: hex(t.light), dy: 5, blur: 20, color: hex("#1A0F14", 0.34), scale: scale)
        }
        clipped(c, folds[i]) {
            linear(c, gradient([(0, hex(t.lit)), (1, hex(t.light))]), at(0.15, 0.1), at(0.6, 0.5))
        }
        // One light from above for all four, whichever way a leaf is turned.
        clipped(c, leaves[i]) {
            linear(c, gradient([(0, hex("#FFFDF9", 0.16)), (0.5, hex("#FFFDF9", 0)), (1, hex("#14131A", 0.14))]), pt(400, 250), pt(624, 774))
        }
        rim(c, leaves[i], width: 2, gradient([(0, hex("#FFFDF9", 0.75)), (0.55, hex("#FFFDF9", 0.22)), (1, hex("#FFFDF9", 0.12))]), pt(460, 232), pt(564, 792))
    }
}

// MARK: - Rasterizing

func bitmap(_ w: Int, _ h: Int) -> CGContext {
    let c = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0, space: space,
                      bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    c.interpolationQuality = .high
    return c
}

/// Draws in a y-down space `size` units wide at `px` pixels. It draws
/// 2^halvings times larger, then halves: a bilinear half is an exact 2x2
/// average, so edges on the pixel grid stay sharp.
func render(_ px: Int, size: CGFloat, halvings: Int, _ draw: (CGContext, CGFloat) -> Void) -> CGImage {
    var side = px << halvings
    let big = bitmap(side, side)
    let scale = CGFloat(side) / size
    big.translateBy(x: 0, y: CGFloat(side)); big.scaleBy(x: scale, y: -scale)
    draw(big, scale)
    var img = big.makeImage()!
    while side > px {
        side /= 2
        let half = bitmap(side, side)
        half.interpolationQuality = .low
        half.draw(img, in: CGRect(x: 0, y: 0, width: side, height: side))
        img = half.makeImage()!
    }
    return img
}

func write(_ img: CGImage, _ url: URL) {
    let d = CGImageDestinationCreateWithURL(url as CFURL, UTType.png.identifier as CFString, 1, nil)!
    CGImageDestinationAddImage(d, img, nil)
    guard CGImageDestinationFinalize(d) else { fatalError("cannot write \(url.path)") }
    print("wrote \(url.path) (\(img.width)x\(img.height))")
}

// MARK: - SVG

func svgIcon() -> String {
    func leaf(_ o: Outline, _ i: Int) -> String { placed(o, turn: i, center: mid, unit: emblemUnit, channel: emblemChannel).svg }
    func grad(_ id: String, _ a: P, _ b: P, _ stops: [(Double, String, Double)]) -> String {
        let s = stops.map { "<stop offset=\"\($0.0)\" stop-color=\"\($0.1)\"" + ($0.2 < 1 ? " stop-opacity=\"\($0.2)\"" : "") + "/>" }.joined()
        func n(_ v: CGFloat) -> String { String(format: "%g", (v * 10).rounded() / 10) }
        return "    <linearGradient id=\"\(id)\" gradientUnits=\"userSpaceOnUse\" x1=\"\(n(a.x))\" y1=\"\(n(a.y))\" x2=\"\(n(b.x))\" y2=\"\(n(b.y))\">\(s)</linearGradient>\n"
    }
    func glow(_ id: String, _ at: P, _ r: Int, _ color: String, _ a: Double) -> String {
        "    <radialGradient id=\"\(id)\" gradientUnits=\"userSpaceOnUse\" cx=\"\(Int(at.x))\" cy=\"\(Int(at.y))\" r=\"\(r)\"><stop offset=\"0\" stop-color=\"\(color)\" stop-opacity=\"\(a)\"/><stop offset=\"1\" stop-color=\"\(color)\" stop-opacity=\"0\"/></radialGradient>\n"
    }
    var defs = grad("body", pt(420, 100), pt(604, 924), [(0, "#35323F", 1), (0.45, "#211F2A", 1), (1, "#14131A", 1)])
    defs += grad("bodyRim", pt(512, 100), pt(512, 924), [(0, "#FFFDF9", 0.42), (0.35, "#FFFDF9", 0.14), (1, "#FFFDF9", 0.13)])
    defs += grad("leafRim", pt(460, 232), pt(564, 792), [(0, "#FFFDF9", 0.75), (0.55, "#FFFDF9", 0.22), (1, "#FFFDF9", 0.12)])
    defs += grad("light", pt(400, 250), pt(624, 774), [(0, "#FFFDF9", 0.16), (0.5, "#FFFDF9", 0), (0.5, "#14131A", 0), (1, "#14131A", 0.14)])
    defs += glow("ambient", pt(330, 90), 620, "#FFE9D2", 0.13)
    defs += glow("halo", mid, 380, "#FFE3C4", 0.08)
    defs += glow("core", mid, 200, "#FFDDB8", 0.13)
    var leaves = "", shadows = ""
    for (i, t) in tones.enumerated() {
        func at(_ x: Double, _ y: Double) -> P { place(pt(x, y), turn: i, center: mid, unit: emblemUnit, channel: emblemChannel) }
        defs += grad("\(t.name)Low", at(0.45, 0.35), at(0.98, 0.80), [(0, t.mid, 1), (1, t.deep, 1)])
        defs += grad("\(t.name)High", at(0.15, 0.1), at(0.6, 0.5), [(0, t.lit, 1), (1, t.light, 1)])
        defs += "    <clipPath id=\"\(t.name)Clip\"><path id=\"\(t.name)\" d=\"\(leaf(facet, i))\"/></clipPath>\n"
        shadows += "    <use href=\"#\(t.name)\"/>\n"
        leaves += """
          <g clip-path="url(#\(t.name)Clip)">
            <use href="#\(t.name)" fill="url(#\(t.name)Low)"/>
            <path d="\(leaf(fold, i))" fill="url(#\(t.name)High)" filter="url(#creaseShadow)"/>
            <use href="#\(t.name)" fill="url(#light)" stroke="url(#leafRim)" stroke-width="4"/>
          </g>

        """
    }
    return """
    <svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024" role="img" aria-label="Agent Lite">
      <!-- Generated by scripts/gen-icon.swift; edit the script, not this file. -->
      <defs>
    \(defs)    <filter id="bodyShadow" x="-15%" y="-15%" width="130%" height="130%"><feDropShadow dx="0" dy="14" stdDeviation="22" flood-color="#0A0910" flood-opacity=".34"/><feDropShadow dx="0" dy="4" stdDeviation="5" flood-color="#0A0910" flood-opacity=".26"/></filter>
        <filter id="leafShadow" x="-20%" y="-20%" width="140%" height="140%"><feDropShadow dx="0" dy="4" stdDeviation="4" flood-color="#07060B" flood-opacity=".45"/><feDropShadow dx="0" dy="18" stdDeviation="18" flood-color="#07060B" flood-opacity=".55"/></filter>
        <filter id="creaseShadow" x="-20%" y="-20%" width="140%" height="140%"><feDropShadow dx="0" dy="5" stdDeviation="10" flood-color="#1A0F14" flood-opacity=".34"/></filter>
        <clipPath id="bodyClip"><path id="tile" d="\(body.svg)"/></clipPath>
      </defs>
      <use href="#tile" fill="#14131A" filter="url(#bodyShadow)"/>
      <g clip-path="url(#bodyClip)">
        <use href="#tile" fill="url(#body)"/>
        <use href="#tile" fill="url(#ambient)"/>
        <use href="#tile" fill="url(#halo)" stroke="url(#bodyRim)" stroke-width="5"/>
      </g>
      <g fill="#14131A" filter="url(#leafShadow)">
    \(shadows)  </g>
      <circle cx="512" cy="512" r="200" fill="url(#core)"/>
    \(leaves)</svg>

    """
}

// MARK: - The app's own drawings, for the contact sheet

/// What theme.MarkGap paints, in a y-down space with its box at `o`.
func drawMark(_ c: CGContext, at o: P, dot: CGFloat, gap: CGFloat) {
    let sz = dot * 2 + gap, channel = gap / 2, unit = (sz - channel) / 2
    let center = P(x: o.x + sz / 2, y: o.y + sz / 2)
    for i in 0..<4 {
        c.addPath(placed(facet, turn: i, center: center, unit: unit, channel: channel).cg)
        c.setFillColor(hex(tones[i].mid)); c.fillPath()
        c.addPath(placed(fold, turn: i, center: center, unit: unit, channel: channel).cg)
        c.setFillColor(hex(tones[i].lit)); c.fillPath()
    }
}

/// What shell.trayIcon rasterizes: 36px, 4x4 coverage, black on clear.
func drawTray(_ c: CGContext, at o: P, size: CGFloat, color: CGColor) {
    let u = size / 36, channel = 3 * u, unit = (32 * u - channel) / 2
    for i in 0..<4 {
        c.addPath(placed(facet, turn: i, center: P(x: o.x + size / 2, y: o.y + size / 2), unit: unit, channel: channel).cg)
    }
    c.setFillColor(color); c.fillPath()
}

func contactSheet(_ icon: CGImage) -> CGImage {
    let w = 1720, h = 1560
    let c = bitmap(w, h)
    c.translateBy(x: 0, y: CGFloat(h)); c.scaleBy(x: 1, y: -1)

    func fill(_ r: CGRect, _ color: CGColor, _ radius: CGFloat = 0) {
        c.addPath(CGPath(roundedRect: r, cornerWidth: radius, cornerHeight: radius, transform: nil))
        c.setFillColor(color); c.fillPath()
    }
    func image(_ img: CGImage, _ x: CGFloat, _ y: CGFloat, _ s: CGFloat, smooth: Bool = true) {
        c.saveGState()
        c.interpolationQuality = smooth ? .high : .none
        c.translateBy(x: x, y: y + s); c.scaleBy(x: 1, y: -1)
        c.draw(img, in: CGRect(x: 0, y: 0, width: s, height: s))
        c.restoreGState()
    }
    func label(_ s: String, _ x: CGFloat, _ y: CGFloat, _ color: CGColor) {
        let a = NSAttributedString(string: s, attributes: [
            .font: NSFont.systemFont(ofSize: 15, weight: .medium), .foregroundColor: NSColor(cgColor: color)!])
        c.saveGState()
        c.textMatrix = CGAffineTransform(scaleX: 1, y: -1)
        c.textPosition = P(x: x, y: y)
        CTLineDraw(CTLineCreateWithAttributedString(a), c)
        c.restoreGState()
    }

    for (col, dark) in [false, true].enumerated() {
        let x = CGFloat(col) * 860
        let ink = dark ? hex("#A9A6B5") : hex("#6A6875")
        fill(CGRect(x: x, y: 0, width: 860, height: CGFloat(h)), dark ? hex("#17151C") : hex("#F8F9FC"))
        label(dark ? "App icon on Dark Ink #17151C" : "App icon on Warm Paper #F8F9FC", x + 40, 44, ink)
        image(icon, x + 24, 60, 512)
        for (y, s) in [(100, 128), (270, 64), (370, 32)] as [(CGFloat, Int)] {
            // Reduce the way the system does: from the master, once.
            let small = bitmap(s, s)
            small.draw(icon, in: CGRect(x: 0, y: 0, width: s, height: s))
            image(small.makeImage()!, x + 590, y, CGFloat(s), smooth: false)
            label("\(s)px", x + 740, y + CGFloat(s) / 2 + 5, ink)
        }

        // Menu bar: true size, and the same pixels at 8x.
        label("Menu bar template 36x36: actual pixels, then 8x", x + 40, 620, ink)
        let bar = CGRect(x: x + 40, y: 640, width: 780, height: 340)
        fill(bar, dark ? hex("#2B2833") : hex("#E9E8ED"), 14)
        let tray = render(36, size: 36, halvings: 0) { g, _ in
            drawTray(g, at: .zero, size: 36, color: dark ? hex("#FFFFFF") : hex("#000000"))
        }
        image(tray, x + 80, 792, 36, smooth: false)
        image(tray, x + 200, 666, 288, smooth: false)

        // The in-app mark at 2x (Retina), as the app paints it.
        label("In-app Mark at 2x: dot 4 / 4.5 / 5.5 / 9 / 18", x + 40, 1030, ink)
        var mx = x + 40
        for dot in [4, 4.5, 5.5, 9, 18] as [CGFloat] {
            let gap = max(2, dot * 0.38), sz = (dot * 2 + gap) * 2
            drawMark(c, at: P(x: mx, y: 1110 - sz / 2), dot: dot * 2, gap: gap * 2)
            mx += sz + 44
        }
        label("Orb MarkGap(8, gap), 4x: rest 3, halfway 5, hover 7", x + 40, 1210, ink)
        for (i, gap) in [3, 5, 7].enumerated() {
            let r = CGRect(x: x + 40 + CGFloat(i) * 264, y: 1240, width: 240, height: 240)
            fill(r, dark ? hex("#23212E") : hex("#1A1C21"), [120, 108, 96][i])
            let sz = (16 + CGFloat(gap)) * 4
            drawMark(c, at: P(x: r.midX - sz / 2, y: r.midY - sz / 2), dot: 32, gap: CGFloat(gap) * 4)
        }
    }
    return c.makeImage()!
}

// MARK: - Main

let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
let resources = root.appendingPathComponent("app/resources")
let preview = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "/tmp/al_logo_preview_sheet.png"

let icon = render(1024, size: canvas, halvings: 2, drawIcon)
write(icon, resources.appendingPathComponent("icon.png"))
try svgIcon().write(to: resources.appendingPathComponent("icon.svg"), atomically: true, encoding: .utf8)
print("wrote \(resources.appendingPathComponent("icon.svg").path)")
write(contactSheet(icon), URL(fileURLWithPath: preview))
