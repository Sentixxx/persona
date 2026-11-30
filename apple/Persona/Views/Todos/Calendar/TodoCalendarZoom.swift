import SwiftUI

/// The levels' zoom (#18857, the system Calendar's): a month opens out of its place in the year and a day out of its
/// place in the month, and going up they close back into it; a fade under Reduce Motion and for a change of level made
/// elsewhere (an iPad's levels, a phone's Single / Multi-Day). Not observed: the transition reads it as the change
/// starts, so the level that goes, drawn before it, zooms the right way too.
@MainActor final class CalendarZoom {
    /// Where the level below sits in the one above, as a fraction of the calendar's frame.
    var anchor = UnitPoint.center
    /// 1 down a level, -1 up one, 0 neither (a fade).
    var way = 0

    /// The scale a level starts from (`comes`) or ends at (goes) on the way `way`; 1 at rest and for a fade. Down, the
    /// level below comes small out of its place and the one above grows as it goes; up the other way round.
    static func scale(way: Int, comes: Bool?) -> CGFloat {
        guard let comes, way != 0 else { return 1 }
        return (way > 0) == comes ? Theme.CalendarGrid.zoomIn : Theme.CalendarGrid.zoomOut
    }

    /// Where `day` sits in its month, going up from it: its weekday's column, its week's row under the month's name
    /// (the month opens with it at the top), roughly; the list style's picked week in the middle above the list.
    func place(of day: Date, inMonthStyle style: TodoCalendarMonthStyle, calendar: Calendar) -> UnitPoint {
        let grid = TodoCalendar.monthGrid(day, calendar: calendar)
        let i = grid.lead + calendar.component(.day, from: day) - 1
        let x = (Double(i % 7) + 0.5) / 7
        return UnitPoint(x: x, y: style == .list ? 0.25 : (Double(i / 7) + 1) / 7)
    }

    /// Where `month` sits in its year, going up from it: three months across, four down, under the year's name.
    func place(ofMonth month: Date, calendar: Calendar) -> UnitPoint {
        let i = calendar.component(.month, from: month) - 1
        return UnitPoint(x: (Double(i % 3) + 0.5) / 3, y: (Double(i / 3) + 0.75) / 4.5)
    }
}

/// A level as it comes or goes (`comes`; nil at rest): scaled about the zoom's anchor, faded.
struct CalendarZoomStep: ViewModifier {
    let zoom: CalendarZoom
    let comes: Bool?

    func body(content: Content) -> some View {
        content
            .scaleEffect(CalendarZoom.scale(way: zoom.way, comes: comes), anchor: zoom.anchor)
            .opacity(comes == nil ? 1 : 0)
    }
}

extension AnyTransition {
    /// A calendar level's change (`CalendarZoom`).
    static func calendarZoom(_ zoom: CalendarZoom) -> AnyTransition {
        .asymmetric(insertion: .modifier(active: CalendarZoomStep(zoom: zoom, comes: true), identity: CalendarZoomStep(zoom: zoom, comes: nil)),
                    removal: .modifier(active: CalendarZoomStep(zoom: zoom, comes: false), identity: CalendarZoomStep(zoom: zoom, comes: nil)))
    }
}
