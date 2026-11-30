import Foundation

/// The Chinese calendar beside the days (#18857, as the system Calendar shows it in Simplified Chinese): only while the
/// app speaks Simplified Chinese. Worked out on the device by the system's Chinese calendar, with the locale's own day
/// numerals (`numbers=hanidays`) and month names, so nothing here spells them out; the date line's pattern is the
/// locale's long one without its Gregorian year.
@MainActor enum CalendarLunar {
    /// Whether the days carry it: the app's language is Simplified Chinese.
    static var shown: Bool { Bundle.main.preferredLocalizations.first?.hasPrefix("zh-Hans") == true }

    private static let locale = Locale(identifier: "zh_CN@numbers=hanidays")
    private static let chinese: Calendar = {
        var c = Calendar(identifier: .chinese)
        c.timeZone = TodoCalendar.userCalendar.timeZone
        return c
    }()

    private static func formatter(_ pattern: String? = nil, long: Bool = false) -> DateFormatter {
        let f = DateFormatter()
        f.calendar = chinese
        f.locale = locale
        f.timeZone = chinese.timeZone
        if long {
            f.dateStyle = .long
            // the long pattern starts with the related Gregorian year (`r`), which the day's own line already says
            f.dateFormat = (f.dateFormat ?? "").replacingOccurrences(of: "r", with: "")
        } else if let pattern {
            f.dateFormat = pattern
        }
        return f
    }

    private static let dayNumber = formatter("d")
    private static let monthName = formatter("MMM")
    private static let dateLine = formatter(long: true)
    /// The long pattern up to its month: the year's cyclic name.
    private static let yearName: DateFormatter = {
        let f = formatter(long: true)
        let pattern = f.dateFormat ?? ""
        f.dateFormat = String(pattern.prefix { $0 != "M" })
        return f
    }()
    /// The days already named, by their start: a strip, a month and a year ask for the same days again and again.
    private static var named: [Date: String] = [:]

    /// The day's name under its date, or its month's on the month's first day; nil when not shown.
    static func day(_ date: Date, calendar: Calendar = TodoCalendar.userCalendar) -> String? {
        guard shown else { return nil }
        let start = calendar.startOfDay(for: date)
        if let name = named[start] { return name }
        let name = chinese.component(.day, from: start) == 1 ? monthName.string(from: start) : dayNumber.string(from: start)
        if named.count > 1000 { named.removeAll() }
        named[start] = name
        return name
    }

    /// The whole date (year, month and day), under the day view's; nil when not shown.
    static func date(_ date: Date) -> String? {
        shown ? dateLine.string(from: date) : nil
    }

    /// The year's name, under the year view's; nil when not shown.
    static func year(_ date: Date) -> String? {
        shown ? yearName.string(from: date) : nil
    }
}
