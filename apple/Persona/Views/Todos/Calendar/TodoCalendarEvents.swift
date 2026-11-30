import CoreGraphics
import EventKit
import SwiftUI

/// The phone's calendar events on the to-dos calendar (#18857, docs/assistant/todos.md "Calendar"): read on this device
/// only (EventKit), shown once the owner turned them on in Settings › Phone Data, where calendar access is asked for; the
/// calendar itself never asks, and nothing is written back. Off the main thread: each read is a call to EventKit's
/// daemon.
actor PhoneCalendarEvents {
    static let shared = PhoneCalendarEvents()
    /// The owner's switch (Settings › Phone Data › Calendar), kept per device; off by default.
    nonisolated static let enabledKey = "todos.calendar.phoneEvents"

    private var store: EKEventStore?

    /// The events that touch `range`; none without full access to the calendar (never asked for here).
    func entries(in range: DateInterval) -> [CalendarEntry] {
        #if DEBUG
        if Self.sampled { return Self.samples(in: range) }
        #endif
        guard EKEventStore.authorizationStatus(for: .event) == .fullAccess else { return [] }
        let store = self.store ?? EKEventStore()
        self.store = store
        let matching = store.predicateForEvents(withStart: range.start, end: range.end, calendars: nil)
        return store.events(matching: matching).map(Self.entry)
    }

    /// An event as the calendar draws it: its own start and end (a repeating one's occurrence, told apart by its start),
    /// all day or not, its calendar's color and name.
    nonisolated static func entry(_ event: EKEvent) -> CalendarEntry {
        let start: Date = event.startDate ?? .distantPast
        let id = (event.eventIdentifier ?? event.calendarItemIdentifier) + "@" + String(Int(start.timeIntervalSince1970))
        return CalendarEntry(source: .event(id), title: event.title ?? "", start: start, end: event.endDate, allDay: event.isAllDay,
                             state: .notStarted, stateLabel: "", done: false, overdue: false, highPriority: false, reminding: false,
                             tint: event.calendar?.cgColor.flatMap(tint), calendarName: event.calendar?.title)
    }

    nonisolated static func tint(_ color: CGColor) -> CalendarTint? {
        guard let srgb = CGColorSpace(name: CGColorSpace.sRGB),
              let c = color.converted(to: srgb, intent: .defaultIntent, options: nil)?.components, c.count >= 3 else { return nil }
        return CalendarTint(red: Double(c[0]), green: Double(c[1]), blue: Double(c[2]))
    }

    #if DEBUG
    /// `-calendarSampleEvents YES`: a few made-up events around today instead of the phone's (the UI tests and
    /// screenshots: no calendar access, so no system prompt); still only while the switch is on.
    nonisolated static var sampled: Bool { UserDefaults.standard.bool(forKey: "calendarSampleEvents") }

    private static func samples(in range: DateInterval) -> [CalendarEntry] {
        let calendar = TodoCalendar.userCalendar
        let today = calendar.startOfDay(for: .now)
        func at(_ day: Int, _ hour: Int, _ minute: Int = 0) -> Date {
            calendar.date(byAdding: .minute, value: day * 24 * 60 + hour * 60 + minute, to: today) ?? today
        }
        let work = CalendarTint(red: 0.2, green: 0.47, blue: 0.96), home = CalendarTint(red: 0.2, green: 0.72, blue: 0.4)
        let rows: [(String, Date, Date, Bool, CalendarTint, String)] = [
            ("站会", at(0, 9), at(0, 9, 30), false, work, "工作"), // i18n-ignore: DEBUG sample data
            ("设计评审", at(0, 13), at(0, 14, 30), false, work, "工作"), // i18n-ignore: DEBUG sample data
            ("和小林吃饭", at(0, 19), at(0, 20, 30), false, home, "家庭"), // i18n-ignore: DEBUG sample data
            ("周会", at(0, 19, 30), at(0, 20), false, work, "工作"), // i18n-ignore: DEBUG sample data
            ("深夜发布", at(0, 23), at(1, 0, 30), false, work, "工作"), // i18n-ignore: DEBUG sample data
            ("年假", at(1, 0), at(3, 0), true, home, "家庭"), // i18n-ignore: DEBUG sample data
            ("牙医", at(2, 15), at(2, 16), false, home, "家庭"), // i18n-ignore: DEBUG sample data
        ]
        return rows.enumerated().compactMap { i, r in
            guard r.1 < range.end, r.2 > range.start else { return nil }
            return CalendarEntry(source: .event("sample-\(i)"), title: r.0, start: r.1, end: r.2, allDay: r.3, state: .notStarted,
                                 stateLabel: "", done: false, overdue: false, highPriority: false, reminding: false,
                                 tint: r.4, calendarName: r.5)
        }
    }
    #endif
}

extension CalendarTint {
    var color: Color { Color(.sRGB, red: red, green: green, blue: blue) }
}

/// One of the phone's events, tapped on the to-dos calendar (#18857): what it is and when, its calendar, and the way to
/// the system Calendar, where it is changed (read only here).
struct CalendarEventSheet: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openURL) private var openURL
    var event: CalendarEntry

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text(verbatim: event.title)
                            .font(Theme.Font.heading)
                        Text(when)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                    .accessibilityElement(children: .combine)
                    if let name = event.calendarName {
                        HStack(spacing: Theme.Space.s) {
                            Circle()
                                .fill(CalendarEntryLook(entry: event).color)
                                .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                            Text(verbatim: name)
                        }
                        .accessibilityElement(children: .combine)
                    }
                } footer: {
                    Text("From this iPhone's Calendar. Change it there; nothing is written back from here. [To-dos Calendar]")
                }
                Section {
                    Button("Open in Calendar [To-dos Calendar]") {
                        // the system Calendar at the event's day (its URL scheme takes seconds since 2001)
                        if let url = URL(string: "calshow:\(Int(event.start.timeIntervalSinceReferenceDate))") { openURL(url) }
                    }
                    .accessibilityIdentifier("todo.calendar.openInCalendar")
                }
            }
            .themedPage()
            .navigationTitle("Calendar")
            #if os(iOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                SheetClose { dismiss() }
            }
        }
        .formSheetDetents([.medium])
    }

    /// "Tuesday 1 December, 9:00 – 10:30", or the days of an all-day one.
    private var when: String {
        let end = event.end ?? event.start
        if event.allDay {
            // an all-day event ends at the start of the day after its last
            let last = Calendar.current.date(byAdding: .second, value: -1, to: end) ?? end
            return Calendar.current.isDate(event.start, inSameDayAs: last)
                ? event.start.formatted(date: .complete, time: .omitted)
                : (event.start..<max(last, event.start)).formatted(.interval.month(.wide).day().weekday(.wide))
        }
        return (event.start..<max(end, event.start)).formatted(.interval.weekday(.wide).month(.wide).day().hour().minute())
    }
}
