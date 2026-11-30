import SwiftUI
import UIKit

/// Where the app's toast sits while a page keeps its top for its own controls (#19082): the Inbox list, whose section
/// bar and source chips are just where the toast floats under the top bar (docs/apple/shell.md「Connection status and
/// toasts」). While such a page is in front, it says where its column ends above what is docked at its bottom (the
/// search field, the keyboard), and the toast window (`ToastWindow`) puts the toast there, over that column alone (the
/// list's on an iPad with an item beside it). Every other page keeps the toast under the top bar.
@MainActor @Observable final class ToastDock {
    static let shared = ToastDock()

    /// A column's bottom: its left and right edges and the top of what is docked under it, in its window's coordinates
    /// (the toast window lies over the page's window, so the two share them).
    nonisolated struct Spot: Equatable, Sendable {
        var minX: CGFloat
        var maxX: CGFloat
        var bottom: CGFloat

        /// Narrower than this a column has no room for a toast: the top it is, as everywhere else (a list column slid
        /// away, mostly off the window).
        static let narrowest: CGFloat = 240

        /// The spot as the toast window can use it: cut to the window's part the toast may use (`area`, its safe area),
        /// nil when too little of the column is in it.
        func fitted(in area: CGRect) -> Spot? {
            let left = max(minX, area.minX), right = min(maxX, area.maxX)
            guard right - left >= Self.narrowest, bottom > area.minY else { return nil }
            return Spot(minX: left, maxX: right, bottom: min(bottom, area.maxY))
        }
    }

    private struct Claim {
        let window: ObjectIdentifier
        var spot: Spot
    }

    /// One per page in front that asks (`toastsAtBottom()`), by its probe.
    private var claims: [ObjectIdentifier: Claim] = [:]

    /// `probe`'s page is in front in `window` with its column's bottom at `spot`; nil: it is not (gone, behind another
    /// page, its window or tab not in front).
    func claim(_ spot: Spot?, by probe: AnyObject, in window: UIWindow?) {
        let key = ObjectIdentifier(probe)
        guard let spot, let window else {
            if claims[key] != nil { claims[key] = nil }
            return
        }
        let claim = Claim(window: ObjectIdentifier(window), spot: spot)
        if claims[key]?.window != claim.window || claims[key]?.spot != spot { claims[key] = claim }
    }

    /// Where a toast over `window` sits: the bottom of the column a page in front there asked for; nil, under the top
    /// bar. Nothing while a sheet, a cover or a popover is up over the page: the toast is over that, at the top as
    /// before, not low on it where its keyboard would cover it.
    func spot(over window: UIWindow) -> Spot? {
        let id = ObjectIdentifier(window)
        guard let spot = claims.values.first(where: { $0.window == id })?.spot, !Self.presents(over: window) else { return nil }
        return spot
    }

    /// A sheet, a cover or a popover is up over the window's root (not one going away).
    private static func presents(over window: UIWindow) -> Bool {
        var next = window.rootViewController?.presentedViewController
        while let p = next {
            if !p.isBeingDismissed { return true }
            next = p.presentedViewController
        }
        return false
    }
}

/// Which place a toast takes in the toast window, apart from the view so the rule is tested (`ToastDockTests`): a toast
/// takes the dock there is as it comes (none: the top). A dock that comes or moves while it shows takes it (the list
/// back in front as an item's page closes with Done, the keyboard); one that goes leaves it where it is, so a toast
/// never jumps up the screen while it shows (an item opened from the list over it). Gone, it leaves from where it was.
nonisolated struct ToastPlace: Equatable, Sendable {
    /// The toast placed last and where (nil: the top).
    private(set) var toast: UUID?
    private(set) var spot: ToastDock.Spot?

    /// Where `toast` sits with `dock` as it is now.
    func place(_ toast: UUID?, dock: ToastDock.Spot?) -> ToastDock.Spot? {
        guard let toast else { return spot }
        return toast == self.toast ? dock ?? spot : dock
    }

    mutating func update(_ toast: UUID?, dock: ToastDock.Spot?) {
        spot = place(toast, dock: dock)
        if let toast { self.toast = toast }
    }
}

extension View {
    /// While this page is in front (in its window, its tab or shell page picked), the app's toasts sit at the bottom
    /// of its column, above its search field and the keyboard, instead of under the top bar where its own controls
    /// are (`ToastDock`). On a list whose safe area ends where its bottom bar starts.
    func toastsAtBottom() -> some View { modifier(ToastsAtBottom()) }
}

private struct ToastsAtBottom: ViewModifier {
    @State private var inFront = false

    func body(content: Content) -> some View {
        content
            // Zero tall at the foot of the page's safe area: the top of its search field, or of the keyboard.
            .safeAreaInset(edge: .bottom, spacing: Theme.Space.flush) {
                ToastDockProbe(inFront: inFront)
                    .accessibilityHidden(true)
                    .allowsHitTesting(false)
            }
            .onTabVisibility(appear: { inFront = true }, disappear: { inFront = false })
    }
}

/// Tells `ToastDock` where it is in its window while its page is in front: as it is laid out or moved, and once more as
/// a push or pop under way ends (the list comes back from an item's page sliding in from the side).
private struct ToastDockProbe: UIViewRepresentable {
    var inFront: Bool

    func makeUIView(context: Context) -> Probe {
        let v = Probe(frame: .zero)
        v.isUserInteractionEnabled = false
        v.isAccessibilityElement = false
        return v
    }

    func updateUIView(_ v: Probe, context: Context) {
        v.inFront = inFront
    }

    /// As wide as offered and zero tall: a line across the page's column.
    func sizeThatFits(_ proposal: ProposedViewSize, uiView: Probe, context: Context) -> CGSize? {
        CGSize(width: proposal.width ?? .zero, height: .zero)
    }

    static func dismantleUIView(_ v: Probe, coordinator: ()) {
        ToastDock.shared.claim(nil, by: v, in: nil)
    }

    final class Probe: UIView {
        var inFront = false {
            didSet { if inFront != oldValue { measureSoon() } }
        }
        private var measuring = false

        override var frame: CGRect {
            didSet { measureSoon() }
        }

        override var center: CGPoint {
            didSet { measureSoon() }
        }

        override var bounds: CGRect {
            didSet { measureSoon() }
        }

        override func didMoveToWindow() {
            super.didMoveToWindow()
            measureSoon()
        }

        /// After the update under way (SwiftUI lays this out inside its own), once for any number of changes; and again
        /// when a transition under way ends: at its start the page may still stand where it slides in from.
        private func measureSoon() {
            guard !measuring else { return }
            measuring = true
            DispatchQueue.main.async { [weak self] in
                guard let self else { return }
                measuring = false
                measure()
                if inFront, window != nil, let transition = owner?.transitionCoordinator {
                    transition.animate(alongsideTransition: nil) { [weak self] _ in self?.measure() }
                }
            }
        }

        private func measure() {
            guard let window, inFront else {
                ToastDock.shared.claim(nil, by: self, in: nil)
                return
            }
            let r = convert(bounds, to: window)
            ToastDock.shared.claim(ToastDock.Spot(minX: r.minX, maxX: r.maxX, bottom: r.minY), by: self, in: window)
        }

        /// The controller whose page this is (its transitions move it).
        private var owner: UIViewController? {
            var next: UIResponder? = self
            while let r = next {
                if let vc = r as? UIViewController { return vc }
                next = r.next
            }
            return nil
        }
    }
}
