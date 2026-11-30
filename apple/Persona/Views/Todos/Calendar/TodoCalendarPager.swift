import SwiftUI

/// Pages that follow the finger (#18857, as the system Calendar's days do): the page before, this one and the one after
/// side by side, dragged sideways and let go to settle on one of them by how far and how fast it was let go. The pages
/// either side are made only while a swipe is on (at rest only this one is drawn and read, and VoiceOver turns pages
/// with its three-finger swipe).
///
/// The screen's leading edge is the system's: a touch that starts within `Theme.CalendarGrid.backEdge` of it never moves
/// a page, so the swipe from there stays Back on a pushed page (the owner's rule, `TodoCalendarTests.testLeftEdgeSwipeGoesBack`).
/// Neither does an up-and-down drag, the axis's scroll, nor anything while `enabled` is off (a to-do carried across, a
/// new one placed, the axis pinched).
struct CalendarPager<Page: View>: View {
    /// Off while a to-do is carried or a new one placed (a sideways move carries it, it doesn't turn the page) and while
    /// the axis is pinched.
    var enabled = true
    /// Once a page has settled, without animation: 1 the one after, -1 the one before.
    var turn: (Int) -> Void
    @ViewBuilder var page: (Int) -> Page

    /// How far the pages are dragged from where they rest.
    @State private var offset: CGFloat = 0
    /// A sideways drag that started away from the edge has taken this touch.
    @State private var paging = false
    /// The pages either side are drawn: from a swipe's start until it has settled.
    @State private var neighbors = false

    var body: some View {
        GeometryReader { geo in
            let width = geo.size.width
            HStack(spacing: Theme.Space.flush) {
                side(-1).frame(width: width)
                page(0).frame(width: width)
                side(1).frame(width: width)
            }
            .offset(x: offset - width)
            .simultaneousGesture(swipe(width: width), including: enabled ? .all : .subviews)
        }
        .clipped()
        // turned off mid-swipe (two fingers that began as one, a pinch): the swipe ends nowhere, so back to rest
        .onChange(of: enabled) { _, on in
            guard !on, paging else { return }
            paging = false
            withAnimation(Theme.Motion.layout) { offset = 0 } completion: { neighbors = false }
        }
        .accessibilityScrollAction { edge in
            switch edge {
            case .leading: turn(-1)
            case .trailing: turn(1)
            default: break
            }
        }
    }

    @ViewBuilder private func side(_ i: Int) -> some View {
        if neighbors {
            page(i).accessibilityHidden(true)
        } else {
            Color.clear
        }
    }

    private func swipe(width: CGFloat) -> some Gesture {
        DragGesture(minimumDistance: Theme.CalendarGrid.pageSlop, coordinateSpace: .global)
            .onChanged { drag in
                guard drag.startLocation.x > Theme.CalendarGrid.backEdge else { return }
                if !paging {
                    // an up-and-down drag is the axis's scroll
                    guard abs(drag.translation.width) > abs(drag.translation.height) else { return }
                    paging = true
                    neighbors = true
                }
                // from where it started to move, not with a jump of the slop
                let slop = drag.translation.width > 0 ? Theme.CalendarGrid.pageSlop : -Theme.CalendarGrid.pageSlop
                offset = drag.translation.width - slop
            }
            .onEnded { drag in
                guard paging else { return }
                paging = false
                let far = width / 2
                let way = offset < -far || drag.predictedEndTranslation.width < -far ? 1
                    : offset > far || drag.predictedEndTranslation.width > far ? -1 : 0
                withAnimation(Theme.Motion.layout) {
                    offset = CGFloat(-way) * width
                } completion: {
                    // the page it settled on becomes this one, in the same frame the pages move back under it
                    var still = Transaction()
                    still.disablesAnimations = true
                    withTransaction(still) {
                        if way != 0 { turn(way) }
                        offset = 0
                        neighbors = false
                    }
                }
            }
    }
}
