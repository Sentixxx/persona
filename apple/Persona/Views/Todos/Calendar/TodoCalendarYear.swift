import SwiftUI

/// The year (#18857, as the system Calendar's): its months as small grids, three across, this month's name and today in
/// red, a dot under each day with an open to-do, the year's Chinese name under it in Simplified Chinese. A month opens
/// on a tap; up and down it goes on to the years around.
struct TodoCalendarYear: View {
    var anchor: Date
    /// The open to-dos' entries of the years shown.
    var entries: [CalendarEntry]
    /// Changed by Today: back to this year.
    var refocus = 0
    var pickMonth: (Date) -> Void

    private let calendar = TodoCalendar.userCalendar
    /// Years shown either side of the anchor's.
    static let around = 2

    var body: some View {
        let year = calendar.component(.year, from: anchor)
        let due = Set(entries.filter { !$0.done }.map { calendar.startOfDay(for: $0.start) })
        ScrollViewReader { proxy in
            ScrollView(.vertical) {
                LazyVStack(alignment: .leading, spacing: Theme.Space.xl) {
                    ForEach((year - Self.around)...(year + Self.around), id: \.self) { y in
                        if let first = calendar.date(from: DateComponents(year: y, month: 1, day: 1)) {
                            yearBlock(first, due: due)
                                .id(y)
                        }
                    }
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.s)
            }
            .scrollIndicators(.hidden)
            .onAppear { proxy.scrollTo(year, anchor: .top) }
            .onChange(of: refocus) {
                withAnimation(Theme.Motion.layout) { proxy.scrollTo(calendar.component(.year, from: .now), anchor: .top) }
            }
        }
        .accessibilityIdentifier("todo.calendar.year")
    }

    private func yearBlock(_ first: Date, due: Set<Date>) -> some View {
        let thisYear = calendar.isDate(first, equalTo: .now, toGranularity: .year)
        let columns = Array(repeating: GridItem(.flexible(), spacing: Theme.Space.m, alignment: .top), count: 3)
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            VStack(alignment: .leading, spacing: Theme.Space.flush) {
                Text(first.formatted(.dateTime.year()))
                    .font(Theme.Font.display)
                    .foregroundStyle(thisYear ? Theme.CalendarGrid.today : Color.primary)
                // the Chinese year that begins in this one (its new year falls by mid-February)
                if let spring = calendar.date(byAdding: .month, value: 2, to: first), let lunar = CalendarLunar.year(spring) {
                    Text(verbatim: lunar)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isHeader)
            LazyVGrid(columns: columns, alignment: .leading, spacing: Theme.Space.l) {
                ForEach(TodoCalendar.days(.year, anchor: first, calendar: calendar), id: \.self) { month in
                    monthGrid(month, due: due)
                }
            }
        }
    }

    private func monthGrid(_ month: Date, due: Set<Date>) -> some View {
        let grid = TodoCalendar.monthGrid(month, calendar: calendar)
        let current = calendar.isDate(month, equalTo: .now, toGranularity: .month)
        let count = entries.filter { !$0.done && calendar.isDate($0.start, equalTo: month, toGranularity: .month) }.count
        let cells = Array(repeating: GridItem(.flexible(), spacing: Theme.Space.flush), count: 7)
        return Button { pickMonth(month) } label: {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(month.formatted(.dateTime.month(.abbreviated)))
                    .font(Theme.Font.heading)
                    .foregroundStyle(current ? Theme.CalendarGrid.today : Color.primary)
                    .lineLimit(1)
                LazyVGrid(columns: cells, spacing: Theme.Space.xxs) {
                    ForEach(0..<grid.lead, id: \.self) { _ in Color.clear.frame(height: Theme.Space.flush) }
                    ForEach(grid.days, id: \.self) { day in
                        let today = calendar.isDateInToday(day)
                        VStack(spacing: Theme.Space.flush) {
                            Text(verbatim: String(calendar.component(.day, from: day)))
                                .font(today ? Theme.Font.labelHeavy : Theme.Font.label)
                                .foregroundStyle(today ? Theme.onSolid : calendar.isDateInWeekend(day) ? Color.secondary : Color.primary)
                                .lineLimit(1)
                                .minimumScaleFactor(0.5)
                                .scaledFrame(width: Theme.CalendarGrid.yearDay, height: Theme.CalendarGrid.yearDay)
                                .background {
                                    if today { Circle().fill(Theme.CalendarGrid.today) }
                                }
                            Circle()
                                .fill(due.contains(day) ? Color.secondary : Color.clear)
                                .frame(width: Theme.CalendarGrid.yearDot, height: Theme.CalendarGrid.yearDot)
                        }
                    }
                }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(month.formatted(.dateTime.year().month(.wide)))
        .accessibilityValue(count > 0 ? String(localized: "\(count) to-dos") : "")
        .accessibilityAddTraits(.isButton)
        .accessibilityIdentifier("todo.calendar.yearMonth")
    }
}
