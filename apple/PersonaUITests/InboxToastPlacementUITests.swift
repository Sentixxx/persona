import XCTest

/// The Inbox's toasts sit at the bottom of the list's column, above its search field (#19082): under the top bar,
/// "Marked 1 item as done · Undo" covered the section bar and the source chips for its eight seconds. On an iPad the
/// toast stays over the list's column beside the item. Against scripts/mock/mock_hub.py (PERSONA_MOCK_HUB).
/// `TEST_RUNNER_PERSONA_SHOTS=<dir>` keeps the screens there; `TEST_RUNNER_PERSONA_SHOTS_SCHEME=light|dark` and
/// `TEST_RUNNER_PERSONA_TEXT_SIZE=<content size category>` pick the look.
final class InboxToastPlacementUITests: XCTestCase {
    override func setUp() {
        continueAfterFailure = true
    }

    @MainActor private func launch(_ args: [String]) throws -> XCUIApplication {
        let env = ProcessInfo.processInfo.environment
        guard let hub = env["PERSONA_MOCK_HUB"] else { throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)") }
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        var common = ["-pairURL", pair, "-ui.scheme", env["PERSONA_SHOTS_SCHEME"] ?? "light"]
        if let size = env["PERSONA_TEXT_SIZE"] { common += ["-UIPreferredContentSizeCategoryName", size] }
        let app = XCUIApplication()
        app.launchArguments = common + ["-dev.openChat", ""]
        app.launchPinned()
        acceptIconAlert()
        app.terminate()
        // The same look as the launch before: no icon alert to wait for, and the toast's eight seconds are not spent on one.
        app.launchArguments = common + ["-tab", "mail", "-inbox.kind", "", "-inbox.source", ""] + args
        app.launchPinned()
        return app
    }

    /// An open FYI item's title, as the mock lists it.
    private func fyiTitle() throws -> String {
        let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] ?? ""
        let data = try Data(contentsOf: URL(string: hub + "/api/v1/inbox?sources=all")!)
        let items = (try JSONSerialization.jsonObject(with: data) as? [String: Any])?["items"] as? [[String: Any]] ?? []
        let fyi = items.first { ($0["status"] as? String ?? $0["tier"] as? String) == "fyi" && $0["done_at"] == nil }
        return try XCTUnwrap(fyi?["title"] as? String, "the mock has no open FYI item")
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        let image = app.screenshot()
        let a = XCTAttachment(screenshot: image)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        let env = ProcessInfo.processInfo.environment
        guard let dir = env["PERSONA_SHOTS"] else { return }
        let device = UIDevice.current.userInterfaceIdiom == .pad ? "ipad" : "iphone"
        let size = env["PERSONA_TEXT_SIZE"] == nil ? "" : "-largest"
        let file = "\(name)-\(device)-\(env["PERSONA_SHOTS_SCHEME"] ?? "light")\(size).png"
        try? image.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(file))
    }

    private func toast(_ app: XCUIApplication) -> XCUIElement { app.descendants(matching: .any)["toast"].firstMatch }

    /// The toast covers neither the section bar nor the source chips under it, sits low on the screen above the search
    /// field (where that is at the bottom), and within the list's column.
    @MainActor private func expectClearOfTheTop(_ app: XCUIApplication, _ what: String) {
        let toast = toast(app), bar = app.descendants(matching: .any)["inbox.bar"].firstMatch
        XCTAssertTrue(bar.waitForExistence(timeout: 10), "no section bar (\(what))")
        let t = toast.frame, b = bar.frame, window = app.windows.firstMatch.frame
        XCTAssertFalse(t.intersects(b), "the toast \(t) covers the section bar \(b) (\(what))")
        // The source chips' All, the first chip under the bar.
        let all = app.buttons.matching(NSPredicate(format: "label == %@", "全部")).allElementsBoundByIndex
        if let chips = all.first(where: { $0.frame.minY >= b.maxY - 1 }) {
            XCTAssertFalse(t.intersects(chips.frame), "the toast \(t) covers the source chips \(chips.frame) (\(what))")
        } else {
            XCTFail("no 全部 chip under the section bar (\(what))")
        }
        XCTAssertGreaterThan(t.minY, window.midY, "the toast \(t) is not at the bottom of \(window) (\(what))")
        XCTAssertLessThanOrEqual(t.maxY, window.maxY, "the toast \(t) is off the screen (\(what))")
        let search = app.searchFields.firstMatch
        if search.exists, search.frame.minY > window.midY {
            XCTAssertLessThanOrEqual(t.maxY, search.frame.minY + 0.5, "the toast \(t) covers the search field \(search.frame) (\(what))")
        }
        // Over the list's column, in its middle (on an iPad the column beside the app's sidebar): the bar's capsule, from
        // its first choice to the grouping menu at its end, spans the column less the page's margins on both sides.
        let grouping = app.buttons["inbox.grouping"].firstMatch
        XCTAssertTrue(grouping.exists, "no grouping menu at the bar's end (\(what))")
        let column = CGRect(x: b.minX - 16, y: b.minY, width: grouping.frame.maxX + 16 - (b.minX - 16), height: b.height)
        XCTAssertGreaterThanOrEqual(t.minX, column.minX - 0.5, "the toast \(t) runs past the list's column \(column) (\(what))")
        XCTAssertLessThanOrEqual(t.maxX, column.maxX + 0.5, "the toast \(t) runs past the list's column \(column) (\(what))")
        XCTAssertEqual(t.midX, column.midX, accuracy: 1, "the toast \(t) is not in the middle of the list's column \(column) (\(what))")
    }

    /// Done on rows picked in the list (FYI chosen, as the owner had it): the toast with Undo at the list's bottom.
    @MainActor func testMarkedDoneToastSitsAtTheListsBottom() throws {
        let app = try launch(["-showInboxSection", "fyi", "-showInboxPicked", "1", "-showInboxPickedDone", "YES"])
        let toast = toast(app)
        XCTAssertTrue(toast.waitForExistence(timeout: 20), "no toast after Done:\n\(app.debugDescription)")
        XCTAssertTrue(app.buttons["toast-action"].exists, "no Undo on the toast")
        usleep(700_000) // its slide in
        shot(app, "inbox-toast-list")
        expectClearOfTheTop(app, "Done in the list")
        app.terminate()
    }

    /// Add to To-Dos on an item's page: the toast with Undo comes as the page closes, before the list is back, and moves
    /// to the list's bottom once it is.
    @MainActor func testAToastRaisedAsAnItemsPageClosesLandsAtTheListsBottom() throws {
        let title = try fyiTitle()
        let app = try launch(["-showInboxSection", "fyi"])
        // Opened from its row, as a finger does: the item's page over the list in the list's own stack.
        let row = app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", String(title.prefix(6)))).firstMatch
        XCTAssertTrue(row.waitForExistence(timeout: 20), "no row 「\(title)」 in FYI:\n\(app.debugDescription)")
        row.tap()
        let more = app.buttons["inbox.detail.more"].firstMatch
        XCTAssertTrue(more.waitForExistence(timeout: 10), "the item did not open:\n\(app.debugDescription)")
        more.tap()
        let add = app.buttons["加入待办"].firstMatch
        XCTAssertTrue(add.waitForExistence(timeout: 5), "no 加入待办 in the item's ⋯")
        add.tap()
        let today = app.buttons["今天，全天"].firstMatch
        XCTAssertTrue(today.waitForExistence(timeout: 5), "no 今天，全天 under 加入待办")
        today.tap()
        let toast = toast(app)
        XCTAssertTrue(toast.waitForExistence(timeout: 20), "no toast after 加入待办:\n\(app.debugDescription)")
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "已加入待办")).firstMatch.exists,
                      "not the to-do's toast:\n\(toast.debugDescription)")
        XCTAssertTrue(app.descendants(matching: .any)["inbox.bar"].firstMatch.waitForExistence(timeout: 5), "the list did not come back")
        sleep(1) // the page's close and the toast's move
        shot(app, "inbox-toast-from-item")
        expectClearOfTheTop(app, "Add to To-Dos on the item's page")
        app.terminate()
    }
}
