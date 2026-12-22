import Foundation
import UIKit

// The CarPlay owner list and call screen as plain data: what the server's
// voice directory becomes on the car screen, which alert a failure shows and
// which voice state a call event selects. No CarPlay types here, so XCTest
// runs it without a car; CarPlaySceneDelegate and CarPlayCall only render it.

// MARK: Texts

// The car never asks to pick up the iPhone (CarPlay guide p.5): an error
// names the condition and nothing else.
enum CarPlayText {
    static var title: String { NSLocalizedString("CARPLAY_TITLE", value: "moa", comment: "CarPlay list title") }
    static var closed: String { NSLocalizedString("CARPLAY_OWNER_CLOSED", value: "Closed", comment: "CarPlay: owner whose conversation is closed; calling reopens it") }
    static var notSetUp: String { NSLocalizedString("CARPLAY_NOT_SET_UP", value: "moa isn't set up for calls yet", comment: "CarPlay: this iPhone has no voice credential") }
    static var noPlan: String { NSLocalizedString("CARPLAY_ERROR_NO_PLAN", value: "No voice plan available", comment: "CarPlay alert") }
    static var callActive: String { NSLocalizedString("CARPLAY_ERROR_CALL_ACTIVE", value: "A call is already in progress", comment: "CarPlay alert") }
    static var unreachable: String { NSLocalizedString("CARPLAY_ERROR_UNREACHABLE", value: "Can't reach your moa server", comment: "CarPlay alert") }
    static var callFailed: String { NSLocalizedString("CARPLAY_ERROR_CALL_FAILED", value: "Call failed, try again", comment: "CarPlay alert: the call could not start for a reason other than a missing plan") }
    static var micOff: String { NSLocalizedString("CARPLAY_ERROR_MIC_OFF", value: "Microphone access is off for moa", comment: "CarPlay alert") }
    static var ok: String { NSLocalizedString("CARPLAY_OK", value: "OK", comment: "CarPlay alert button") }
    static var connecting: String { NSLocalizedString("CARPLAY_CONNECTING", value: "Connecting…", comment: "CarPlay voice state") }
    static var listening: String { NSLocalizedString("CARPLAY_LISTENING", value: "Listening", comment: "CarPlay voice state") }
    static var muted: String { NSLocalizedString("CARPLAY_MUTED", value: "Muted", comment: "CarPlay voice state") }
    static var end: String { NSLocalizedString("CARPLAY_END", value: "End", comment: "CarPlay: end the call") }
    static var mute: String { NSLocalizedString("CARPLAY_MUTE", value: "Mute", comment: "CarPlay: mute the microphone") }
    static var unmute: String { NSLocalizedString("CARPLAY_UNMUTE", value: "Unmute", comment: "CarPlay: unmute the microphone") }

    static func speaking(_ name: String) -> String {
        String(format: NSLocalizedString("CARPLAY_SPEAKING", value: "%@ is speaking", comment: "CarPlay voice state; %@ is the owner's name"), name)
    }

    static func message(_ alert: CarPlayAlert) -> String {
        switch alert {
        case .noPlan: return noPlan
        case .callActive: return callActive
        case .unreachable: return unreachable
        case .callFailed: return callFailed
        case .micOff: return micOff
        }
    }
}

enum CarPlayAlert: Equatable {
    case noPlan, callActive, unreachable, callFailed, micOff
}

// MARK: Directory → list

struct CarPlayDirectory: Decodable, Equatable {
    struct Avatar: Decodable, Equatable {
        var shape: String?
        var color: String?
        var tone: String?
    }
    struct Owner: Decodable, Equatable {
        var id: String
        var name: String
        var avatar: Avatar?
        var state: String
    }
    var owners: [Owner]
}

struct CarPlayRow: Equatable {
    let id: String
    let name: String
    let subtitle: String?
    // false: the owner has no conversation to call (state "none").
    let enabled: Bool
    let avatar: CarPlayDirectory.Avatar?
}

enum CarPlayListContent: Equatable {
    case owners([CarPlayRow])
    // A single line instead of the owners.
    case message(String)
}

enum CarPlayListModel {
    // rows keeps the API's order and every owner, up to what the car shows.
    static func rows(_ directory: CarPlayDirectory, limit: Int) -> [CarPlayRow] {
        directory.owners.prefix(max(0, limit)).map { owner in
            switch owner.state {
            case "open":
                return CarPlayRow(id: owner.id, name: owner.name, subtitle: nil, enabled: true, avatar: owner.avatar)
            case "closed":
                return CarPlayRow(id: owner.id, name: owner.name, subtitle: CarPlayText.closed, enabled: true, avatar: owner.avatar)
            default:
                return CarPlayRow(id: owner.id, name: owner.name, subtitle: nil, enabled: false, avatar: owner.avatar)
            }
        }
    }

    // content answers what the list shows after a directory request.
    // status nil: no response (network); data is the body.
    static func content(hasCredential: Bool, status: Int?, data: Data?, limit: Int) -> CarPlayListContent {
        guard hasCredential else { return .message(CarPlayText.notSetUp) }
        switch status {
        case 200:
            guard let data, let directory = try? JSONDecoder().decode(CarPlayDirectory.self, from: data) else {
                return .message(CarPlayText.unreachable)
            }
            return .owners(rows(directory, limit: limit))
        case 401, 403:
            // The server no longer knows this iPhone's voice credential.
            return .message(CarPlayText.notSetUp)
        default:
            return .message(CarPlayText.unreachable)
        }
    }
}

// MARK: Creating the call

enum CarPlayCallStart: Equatable {
    // sessionId: the owner's conversation, so the phone's page can adopt
    // the call ("" from a server that does not send it).
    case started(wsPath: String, sessionId: String)
    case alert(CarPlayAlert)
    // The owner changed under the list (deleted, no conversation) or the
    // credential stopped working: back to a fresh list, which says so.
    case reload
}

enum CarPlayCallStartModel {
    static func outcome(status: Int?, data: Data?) -> CarPlayCallStart {
        guard let status else { return .alert(.unreachable) }
        let body = data.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] } ?? [:]
        let error = body["error"] as? String ?? ""
        switch (status, error) {
        case (201, _):
            guard let ws = body["ws_url"] as? String, ws.hasPrefix("/api/voice/calls/"), ws.hasSuffix("/ws") else {
                return .alert(.unreachable)
            }
            return .started(wsPath: ws, sessionId: body["session_id"] as? String ?? "")
        case (409, "owner_busy"):
            // The owner is being reopened by another request: retryable, but
            // the car does not retry on its own.
            return .alert(.callFailed)
        case (409, "call_active"):
            return .alert(.callActive)
        case (503, "plan_unavailable") where body["reason"] as? String == "no_plan", (503, "no_plan"):
            // No payment is offered in the car, even when the server names a
            // paid alternative.
            return .alert(.noPlan)
        case (503, "plan_unavailable"), (502, "provider_unavailable"):
            // A plan exists but its provider refused the call: saying there
            // is no plan would be false.
            return .alert(.callFailed)
        case (404, _), (409, "owner_has_no_conversation"), (401, _), (403, _):
            return .reload
        default:
            return .alert(.unreachable)
        }
    }
}

extension CarPlayCallStartModel {
    // discarded answers which call to hang up on the server, without ever
    // opening it here, when the user tapped End before it was created. A
    // screen that went away without End (CarPlay disconnected) keeps its
    // call (P5): nil.
    static func discarded(_ outcome: CarPlayCallStart, userEnded: Bool) -> String? {
        guard userEnded, case .started(let wsPath, _) = outcome else { return nil }
        let parts = wsPath.split(separator: "/")
        guard parts.count == 5, parts[3] != "", parts[4] == "ws" else { return nil }
        return String(parts[3])
    }
}

// MARK: Call events → voice state

enum CarPlayCallPhase: String, CaseIterable {
    case connecting, listening, speaking, muted
}

enum CarPlayCallEvent: Equatable {
    case open
    case playback(String)
    case mute(Bool)
    // userEnded: the user tapped End (or left the screen); serverEnded: the
    // server ended the call itself, which is not a failure either.
    case close(reason: String, serverEnded: Bool, userEnded: Bool)
}

enum CarPlayCallEffect: Equatable {
    case show(CarPlayCallPhase)
    // Back to the list, with an alert unless the end was expected.
    case end(alert: CarPlayAlert?)
}

struct CarPlayCallMachine {
    private(set) var opened = false
    private(set) var playing = false
    private(set) var muted = false
    private(set) var ended = false

    var phase: CarPlayCallPhase {
        if !opened { return .connecting }
        if playing { return .speaking }
        return muted ? .muted : .listening
    }

    mutating func apply(_ event: CarPlayCallEvent) -> CarPlayCallEffect? {
        guard !ended else { return nil }
        let before = phase
        switch event {
        case .open:
            opened = true
        case .playback(let state):
            if state == "playing" { playing = true } else if state == "drained" { playing = false }
        case .mute(let value):
            muted = value
        case .close(let reason, let serverEnded, let userEnded):
            ended = true
            if userEnded || serverEnded || reason.contains("interrupted") { return .end(alert: nil) }
            if reason.contains("mic_") { return .end(alert: .micOff) }
            return .end(alert: .unreachable)
        }
        return phase == before ? nil : .show(phase)
    }
}

// MARK: HTTP

// What the car asks the server. status nil: no response.
protocol CarPlayServer: AnyObject {
    var origin: String { get }
    func directory(_ done: @escaping (Int?, Data?) -> Void)
    func call(owner id: String, _ done: @escaping (Int?, Data?) -> Void)
    // hangUp ends a created call on the server, with no socket or audio.
    func hangUp(call id: String)
    func socketURL(_ wsPath: String) -> URL?
    func invalidate()
}

// The two requests the car makes, with the locked iPhone's Moa-Voice
// credential. Never follows a redirect.
final class CarPlayClient: NSObject, URLSessionTaskDelegate, CarPlayServer {
    let origin: String
    private let authorization: String
    private var session: URLSession?
    private var invalidated = false

    init(origin: String, authorization: String) {
        self.origin = origin
        self.authorization = authorization
    }

    func directory(_ done: @escaping (Int?, Data?) -> Void) {
        request("GET", "/api/voice/directory", body: nil, done)
    }

    func call(owner id: String, _ done: @escaping (Int?, Data?) -> Void) {
        let escaped = id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? ""
        request("POST", "/api/voice/owners/\(escaped)/call", body: Data("{}".utf8), done)
    }

    func hangUp(call id: String) {
        let escaped = id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/"))) ?? ""
        request("POST", "/api/voice/calls/\(escaped)/hangup", body: Data("{}".utf8)) { _, _ in }
    }

    // The call's socket on the same server.
    func socketURL(_ wsPath: String) -> URL? {
        guard origin.hasPrefix("https://") else { return nil }
        return URL(string: "wss://" + origin.dropFirst("https://".count) + wsPath)
    }

    // A request in flight still completes: a call it creates must be
    // opened or hung up.
    func invalidate() {
        invalidated = true
        session?.finishTasksAndInvalidate()
        session = nil
    }

    private func makeEphemeralSession() -> URLSession {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.httpCookieAcceptPolicy = .never
        configuration.httpShouldSetCookies = false
        configuration.timeoutIntervalForRequest = 15
        return URLSession(configuration: configuration, delegate: self, delegateQueue: .main)
    }

    // A request after invalidate() (a call hung up once the car has gone)
    // uses a one-shot session invalidated immediately after the task starts so
    // it cannot create a permanent delegate retain cycle.
    private func request(_ method: String, _ path: String, body: Data?, _ done: @escaping (Int?, Data?) -> Void) {
        guard let request = makeRequest(method, path, body: body) else {
            done(nil, nil)
            return
        }
        let target: URLSession
        let oneShot = invalidated
        if oneShot {
            target = makeEphemeralSession()
        } else if let existing = session {
            target = existing
        } else {
            let created = makeEphemeralSession()
            session = created
            target = created
        }
        target.dataTask(with: request) { data, response, _ in
            done((response as? HTTPURLResponse)?.statusCode, data)
        }.resume()
        if oneShot {
            target.finishTasksAndInvalidate()
        }
    }

    // makeRequest is every request the car sends. A POST carries the
    // X-Moa-Request marker the server's CSRF check requires of every
    // non-GET, native credentials included.
    func makeRequest(_ method: String, _ path: String, body: Data?) -> URLRequest? {
        guard origin.hasPrefix("https://"), let url = URL(string: origin + path) else { return nil }
        var request = URLRequest(url: url)
        request.httpMethod = method
        request.setValue(authorization, forHTTPHeaderField: "Authorization")
        if method != "GET" { request.setValue("1", forHTTPHeaderField: "X-Moa-Request") }
        if let body {
            request.httpBody = body
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return request
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

// MARK: Avatars

// The owner's face as the web draws it (pkg/serve/frontend
// OwnerFace.jsx, OwnerFace.css and avatar-identity.js): a sheet of paper cut
// to the shape in a 32×32 box, one corner folded over, and two ink eyes. No
// motion, no state: always the web's idle face. The car draws it at 44 pt and
// up, so only the web's detail for faces above 32 px is here.
enum CarPlayAvatar {
    static let shapes = [
        "circle", "squircle", "blob", "hexagon", "drop", "pill",
        "triangle", "cloud", "flower", "ghost", "bean", "diamond", "shield", "bell",
    ]

    // SHAPE_PATHS, copied verbatim.
    static let paths: [String: String] = [
        "circle": "M16 1.5a14.5 14.5 0 1 1 0 29 14.5 14.5 0 0 1 0-29Z",
        "squircle": "M16 1C27.5 1 31 4.5 31 16S27.5 31 16 31 1 27.5 1 16 4.5 1 16 1Z",
        "blob": "M2 14C2 6 8 2 16 2S31 6 31 15 24 28 16 28Q13 28 10 27L4 30Q1 31 2 28L4 22Q2 19 2 14Z",
        "hexagon": "M13 2.2Q16 .6 19 2.2L27.4 7Q30 8.5 30 11.6V20.4Q30 23.5 27.4 25L19 29.8Q16 31.4 13 29.8L4.6 25Q2 23.5 2 20.4V11.6Q2 8.5 4.6 7Z",
        "drop": "M14 2Q16 0 18 2C23 7 29 10 29 18A13 13 0 0 1 3 18C3 10 9 7 14 2Z",
        "pill": "M12 5h8a11 11 0 0 1 0 22h-8a11 11 0 0 1 0-22Z",
        "triangle": "M10 5Q16 -1 22 5L30 20Q34 30 24 30H8Q-2 30 2 20Z",
        "cloud": "M8 28A7 7 0 0 1 7 14 9 9 0 0 1 24.9 12.2 8 8 0 0 1 23 28Z",
        "flower": "M9 6C11 -1 21 -1 23 6C31 4 35 14 29 19C33 26 24 33 16 28C8 33 -1 26 3 19C-3 14 1 4 9 6Z",
        "ghost": "M16 2C24 2 29 8 29 16V27Q29 31 26 29L24 27.5Q22.5 26.4 21 27.6L18 30Q16 31.4 14 30L11 27.6Q9.5 26.4 8 27.5L6 29Q3 31 3 27V16C3 8 8 2 16 2Z",
        "bean": "M16 7C8 -2 0 5 1 14Q2 21 13 29Q16 31 19 29Q30 21 31 14C32 5 24 -2 16 7Z",
        "diamond": "M12 3Q16 -1 20 3L29 12Q33 16 29 20L20 29Q16 33 12 29L3 20Q-1 16 3 12Z",
        "shield": "M3 9Q3 3 9 3H23Q29 3 29 9V15C29 22 23 28 16 31C9 28 3 22 3 15Z",
        "bell": "M3 6Q3 0 7 3L12 7Q16 6 20 7L25 3Q29 0 29 6L30 18C30 26 24 30 16 30S2 26 2 18Z",
    ]

    // CUTS: where the eyes sit and how big they are, and where the crease
    // crosses x = 16 and at what angle.
    struct Cut {
        let eyes: CGPoint
        let eyeScale: CGFloat
        let fold: CGFloat
        let degrees: CGFloat
    }
    static let cuts: [String: Cut] = [
        "circle": Cut(eyes: CGPoint(x: 16, y: 15.6), eyeScale: 1, fold: 28, degrees: -25),
        "squircle": Cut(eyes: CGPoint(x: 16, y: 15.6), eyeScale: 1, fold: 28, degrees: -24),
        "blob": Cut(eyes: CGPoint(x: 16, y: 14.6), eyeScale: 1, fold: 26, degrees: -23),
        "hexagon": Cut(eyes: CGPoint(x: 16, y: 15.6), eyeScale: 1, fold: 27, degrees: -24),
        "drop": Cut(eyes: CGPoint(x: 16, y: 18), eyeScale: 1, fold: 28, degrees: -22),
        "pill": Cut(eyes: CGPoint(x: 16, y: 15), eyeScale: 1, fold: 25, degrees: -15),
        "triangle": Cut(eyes: CGPoint(x: 16, y: 17.7), eyeScale: 0.94, fold: 28, degrees: -22),
        "cloud": Cut(eyes: CGPoint(x: 16, y: 18), eyeScale: 0.94, fold: 27, degrees: -19),
        "flower": Cut(eyes: CGPoint(x: 16, y: 15.7), eyeScale: 0.94, fold: 28, degrees: -22),
        "ghost": Cut(eyes: CGPoint(x: 16, y: 14.6), eyeScale: 1, fold: 27, degrees: -24),
        "bean": Cut(eyes: CGPoint(x: 16, y: 14.6), eyeScale: 0.94, fold: 24.7, degrees: -22),
        "diamond": Cut(eyes: CGPoint(x: 16, y: 15.7), eyeScale: 0.96, fold: 25.6, degrees: -24),
        "shield": Cut(eyes: CGPoint(x: 16, y: 14.4), eyeScale: 1, fold: 26, degrees: -24),
        "bell": Cut(eyes: CGPoint(x: 16, y: 17.2), eyeScale: 1, fold: 27, degrees: -24),
    ]

    // AVATAR_COLORS: hue.
    private static let hues: [String: Double] = [
        "peach": 56, "mauve": 314, "sage": 124, "sky": 198,
        "azure": 242, "rose": 345, "mint": 163, "lilac": 278,
    ]
    private static let renamedColors = ["sand": "sage"]

    static func shape(_ raw: String?) -> String {
        guard let raw, shapes.contains(raw) else { return "circle" }
        return raw
    }

    static func tone(_ raw: String?) -> String {
        guard let raw, ["deep", "dark", "pale"].contains(raw) else { return "deep" }
        return raw
    }

    // PAPER: L and C by tone, the colour's hue; an unknown colour is the
    // first one, as on the web.
    static func bodyOklch(color raw: String?, tone rawTone: String?) -> (l: Double, c: Double, h: Double) {
        let id = renamedColors[raw ?? ""] ?? raw ?? ""
        let hue = hues[id] ?? hues["peach"]!
        switch tone(rawTone) {
        case "dark": return (0.716, 0.143, hue)
        case "pale": return (0.883, 0.083, hue)
        default: return (0.81, 0.125, hue)
        }
    }

    // oklch → sRGB components in 0...1, clipped per channel as a browser does.
    static func srgb(l: Double, c: Double, h: Double) -> (r: Double, g: Double, b: Double) {
        let rad = h * .pi / 180
        let a = c * cos(rad), b = c * sin(rad)
        let l_ = l + 0.3963377774 * a + 0.2158037573 * b
        let m_ = l - 0.1055613458 * a - 0.0638541728 * b
        let s_ = l - 0.0894841775 * a - 1.2914855480 * b
        let (L, M, S) = (l_ * l_ * l_, m_ * m_ * m_, s_ * s_ * s_)
        let lr = 4.0767416621 * L - 3.3077115913 * M + 0.2309699292 * S
        let lg = -1.2684380046 * L + 2.6097574011 * M - 0.3413193965 * S
        let lb = -0.0041960863 * L - 0.7034186147 * M + 1.7076147010 * S
        func gamma(_ x: Double) -> Double {
            let v = x <= 0.0031308 ? 12.92 * x : 1.055 * pow(x, 1 / 2.4) - 0.055
            return min(1, max(0, v))
        }
        return (gamma(lr), gamma(lg), gamma(lb))
    }

    // The sheet's gradient, corner to corner, and the folded back's, from its
    // crease inwards.
    static func paperColors(_ avatar: CarPlayDirectory.Avatar?) -> (sheet: [UIColor], back: [UIColor]) {
        let (l, c, h) = bodyOklch(color: avatar?.color, tone: avatar?.tone)
        return (
            sheet: blend((l + 0.05, c * 0.88, h + 6), (l - 0.05, c * 1.12, h - 8)),
            back: blend((0.947 + (l - 0.81) * 0.49, c * 0.5, h + 9), (l + 0.048, c * 0.82, h))
        )
    }

    // blend is a gradient's evenly spaced stops. A browser mixes oklch stops
    // in OKLab, which Core Graphics cannot do between two sRGB ends.
    private static func blend(_ from: (l: Double, c: Double, h: Double), _ to: (l: Double, c: Double, h: Double)) -> [UIColor] {
        let (h1, h2) = (from.h * .pi / 180, to.h * .pi / 180)
        return (0...16).map { step -> UIColor in
            let t = Double(step) / 16
            let a = from.c * cos(h1) * (1 - t) + to.c * cos(h2) * t
            let b = from.c * sin(h1) * (1 - t) + to.c * sin(h2) * t
            let rgb = srgb(l: from.l * (1 - t) + to.l * t, c: hypot(a, b), h: atan2(b, a) * 180 / .pi)
            return UIColor(red: rgb.r, green: rgb.g, blue: rgb.b, alpha: 1)
        }
    }

    // path is the outline in the 32×32 box.
    static func path(_ rawShape: String?) -> UIBezierPath {
        SVGPath.parse(paths[shape(rawShape)]!)
    }

    static func image(_ avatar: CarPlayDirectory.Avatar?, size: CGSize, scale: CGFloat, enabled: Bool = true) -> UIImage {
        let format = UIGraphicsImageRendererFormat()
        format.scale = scale
        format.opaque = false
        return UIGraphicsImageRenderer(size: size, format: format).image { context in
            let side = min(size.width, size.height)
            let cg = context.cgContext
            cg.translateBy(x: (size.width - side) / 2, y: (size.height - side) / 2)
            cg.scaleBy(x: side / 32, y: side / 32)
            let name = shape(avatar?.shape)
            let cut = cuts[name]!
            let paper = paperColors(avatar)

            // One layer, so a dimmed sheet does not show through its fold.
            cg.saveGState()
            cg.setAlpha(enabled ? 1 : 0.4)
            cg.beginTransparencyLayer(auxiliaryInfo: nil)
            path(name).addClip()
            gradient(cg, paper.sheet, from: CGPoint(x: 6.4, y: 0), to: CGPoint(x: 23.04, y: 32))
            cg.translateBy(x: 16, y: cut.fold)
            cg.rotate(by: cut.degrees * .pi / 180)
            SVGPath.parse(foldPath).addClip()
            gradient(cg, paper.back, from: CGPoint(x: 0, y: -2), to: CGPoint(x: 0, y: 9))
            cg.endTransparencyLayer()
            cg.restoreGState()

            ink.withAlphaComponent(enabled ? 1 : 0.6).setFill()
            cg.translateBy(x: cut.eyes.x, y: cut.eyes.y)
            cg.scaleBy(x: cut.eyeScale, y: cut.eyeScale)
            for side: CGFloat in [-1, 1] {
                cg.saveGState()
                cg.translateBy(x: side * 4.9, y: side * 0.2)
                cg.rotate(by: (side * 4 - 7) * .pi / 180)
                eyePath().fill()
                cg.restoreGState()
            }
        }
    }

    static let ink = UIColor(red: 0x20 / 255, green: 0x19 / 255, blue: 0x2c / 255, alpha: 1)

    // .of-fold: the back of the paper, its crease along y = 0.
    private static let foldPath = "M-24 3 Q-7 3 0 0 T24 1 V30 H-24Z"

    private static func gradient(_ cg: CGContext, _ colors: [UIColor], from: CGPoint, to: CGPoint) {
        guard let gradient = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
                                        colors: colors.map(\.cgColor) as CFArray, locations: nil) else { return }
        cg.drawLinearGradient(gradient, start: from, end: to, options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
    }

    // .of-eye: 3.68×6.68 around the origin with the uneven corners of
    // border-radius 48% 52% 47% 53% / 43% 51% 49% 57%, which leave no straight
    // side: four quarter ellipses.
    static func eyePath() -> UIBezierPath {
        let w: CGFloat = 3.68, h: CGFloat = 6.68
        let k: CGFloat = 0.5522847498
        let top = CGPoint(x: w * (0.48 - 0.5), y: -h / 2)
        let right = CGPoint(x: w / 2, y: h * (0.51 - 0.5))
        let bottom = CGPoint(x: w * (0.53 - 0.5), y: h / 2)
        let left = CGPoint(x: -w / 2, y: h * (0.43 - 0.5))
        let path = UIBezierPath()
        func quarter(_ from: CGPoint, _ to: CGPoint, corner: CGPoint) {
            path.addCurve(to: to,
                          controlPoint1: CGPoint(x: from.x + (corner.x - from.x) * k, y: from.y + (corner.y - from.y) * k),
                          controlPoint2: CGPoint(x: to.x + (corner.x - to.x) * k, y: to.y + (corner.y - to.y) * k))
        }
        path.move(to: top)
        quarter(top, right, corner: CGPoint(x: right.x, y: top.y))
        quarter(right, bottom, corner: CGPoint(x: right.x, y: bottom.y))
        quarter(bottom, left, corner: CGPoint(x: left.x, y: bottom.y))
        quarter(left, top, corner: CGPoint(x: left.x, y: top.y))
        path.close()
        return path
    }
}

// SVGPath reads the subset of SVG path data the avatar outlines use:
// M L H V C S Q T A Z, absolute and relative, with implicit repeats.
// Arcs are circular here (rx == ry, no rotation); an elliptical one would be
// drawn as a straight line.
enum SVGPath {
    static func parse(_ d: String) -> UIBezierPath {
        let path = UIBezierPath()
        var tokens = tokenize(d)[...]
        var current = CGPoint.zero
        var start = CGPoint.zero
        var lastControl: CGPoint?
        var lastCommand: Character = " "
        var command: Character = " "

        func number() -> CGFloat? {
            guard case .number(let n)? = tokens.first else { return nil }
            tokens.removeFirst()
            return CGFloat(n)
        }

        while !tokens.isEmpty {
            if case .command(let c)? = tokens.first {
                tokens.removeFirst()
                command = c
            } else if command == " " {
                break
            }
            let relative = command.isLowercase
            let base = relative ? current : .zero
            let upper = Character(command.uppercased())
            switch upper {
            case "M":
                guard let x = number(), let y = number() else { return path }
                current = CGPoint(x: base.x + x, y: base.y + y)
                start = current
                path.move(to: current)
                // Further pairs are lines.
                command = relative ? "l" : "L"
                lastControl = nil
            case "L":
                guard let x = number(), let y = number() else { return path }
                current = CGPoint(x: base.x + x, y: base.y + y)
                path.addLine(to: current)
                lastControl = nil
            case "H":
                guard let x = number() else { return path }
                current = CGPoint(x: (relative ? current.x : 0) + x, y: current.y)
                path.addLine(to: current)
                lastControl = nil
            case "V":
                guard let y = number() else { return path }
                current = CGPoint(x: current.x, y: (relative ? current.y : 0) + y)
                path.addLine(to: current)
                lastControl = nil
            case "C":
                guard let x1 = number(), let y1 = number(), let x2 = number(), let y2 = number(),
                      let x = number(), let y = number() else { return path }
                let c1 = CGPoint(x: base.x + x1, y: base.y + y1)
                let c2 = CGPoint(x: base.x + x2, y: base.y + y2)
                current = CGPoint(x: base.x + x, y: base.y + y)
                path.addCurve(to: current, controlPoint1: c1, controlPoint2: c2)
                lastControl = c2
            case "S":
                guard let x2 = number(), let y2 = number(), let x = number(), let y = number() else { return path }
                let c1 = "CS".contains(Character(lastCommand.uppercased())) ? reflect(lastControl, current) : current
                let c2 = CGPoint(x: base.x + x2, y: base.y + y2)
                current = CGPoint(x: base.x + x, y: base.y + y)
                path.addCurve(to: current, controlPoint1: c1, controlPoint2: c2)
                lastControl = c2
            case "Q":
                guard let x1 = number(), let y1 = number(), let x = number(), let y = number() else { return path }
                let c = CGPoint(x: base.x + x1, y: base.y + y1)
                current = CGPoint(x: base.x + x, y: base.y + y)
                path.addQuadCurve(to: current, controlPoint: c)
                lastControl = c
            case "T":
                guard let x = number(), let y = number() else { return path }
                let c = "QT".contains(Character(lastCommand.uppercased())) ? reflect(lastControl, current) : current
                current = CGPoint(x: base.x + x, y: base.y + y)
                path.addQuadCurve(to: current, controlPoint: c)
                lastControl = c
            case "A":
                guard let rx = number(), let ry = number(), let _ = number(), let large = number(), let sweep = number(),
                      let x = number(), let y = number() else { return path }
                let end = CGPoint(x: base.x + x, y: base.y + y)
                arc(path, from: current, to: end, rx: rx, ry: ry, large: large != 0, sweep: sweep != 0)
                current = end
                lastControl = nil
            case "Z":
                path.close()
                current = start
                lastControl = nil
                lastCommand = command
                // Numbers right after Z are not valid path data.
                command = " "
                continue
            default:
                return path
            }
            lastCommand = command
        }
        return path
    }

    private static func reflect(_ control: CGPoint?, _ point: CGPoint) -> CGPoint {
        guard let control else { return point }
        return CGPoint(x: 2 * point.x - control.x, y: 2 * point.y - control.y)
    }

    // SVG 1.1 F.6.5, for a circle: endpoint form to centre and angles.
    private static func arc(_ path: UIBezierPath, from p1: CGPoint, to p2: CGPoint, rx rawRx: CGFloat, ry rawRy: CGFloat,
                            large: Bool, sweep: Bool) {
        var r = abs(rawRx)
        guard r > 0, abs(abs(rawRx) - abs(rawRy)) < 0.0001, p1 != p2 else {
            path.addLine(to: p2)
            return
        }
        let x1 = (p1.x - p2.x) / 2, y1 = (p1.y - p2.y) / 2
        let lambda = (x1 * x1 + y1 * y1) / (r * r)
        if lambda > 1 { r *= sqrt(lambda) }
        let num = r * r * r * r - r * r * y1 * y1 - r * r * x1 * x1
        let den = r * r * y1 * y1 + r * r * x1 * x1
        let coef = (large != sweep ? 1 : -1) * sqrt(max(0, num / den))
        let cx1 = coef * y1, cy1 = coef * -x1
        let center = CGPoint(x: cx1 + (p1.x + p2.x) / 2, y: cy1 + (p1.y + p2.y) / 2)
        let a1 = atan2(y1 - cy1, x1 - cx1)
        let a2 = atan2(-y1 - cy1, -x1 - cx1)
        path.addArc(withCenter: center, radius: r, startAngle: a1, endAngle: a2, clockwise: sweep)
    }

    private enum Token {
        case command(Character)
        case number(Double)
    }

    private static func tokenize(_ d: String) -> [Token] {
        var out: [Token] = []
        var buffer = ""
        var seenDot = false
        func flush() {
            if !buffer.isEmpty, let n = Double(buffer) { out.append(.number(n)) }
            buffer = ""
            seenDot = false
        }
        for ch in d {
            if ch.isLetter && ch != "e" && ch != "E" {
                flush()
                out.append(.command(ch))
            } else if ch == "-" || ch == "+" {
                if let last = buffer.last, last == "e" || last == "E" {
                    buffer.append(ch)
                } else {
                    flush()
                    buffer.append(ch)
                }
            } else if ch == "." {
                if seenDot { flush() }
                buffer.append(ch)
                seenDot = true
            } else if ch.isNumber || ch == "e" || ch == "E" {
                buffer.append(ch)
            } else {
                flush()
            }
        }
        flush()
        return out
    }
}
