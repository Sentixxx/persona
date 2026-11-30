import XCTest

/// Close Space… (#19202): from an idle space's long press, the hub's preview in a sheet, the close, its Undo, and the
/// Archived Agents page that restores one Agent after it. Against scripts/mock/mock_hub.py with MOCK_LOOSE=1
/// MOCK_AGENT_ARCHIVES=1 MOCK_SPACE_DIRTY=2 (PERSONA_CLOSE_SPACE_HUB). TEST_RUNNER_PERSONA_SHOTS=<dir> keeps each screen,
/// named with TEST_RUNNER_PERSONA_SHOT_TAG.
final class CloseSpaceUITests: XCTestCase {
    private var app: XCUIApplication!
    /// The Agents list's column, from the window's left edge (an iPad shows the page beside it).
    private var column: CGFloat = 0

    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    @MainActor func testCloseASpaceUndoItAndRestoreFromArchived() throws {
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_CLOSE_SPACE_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_LOOSE=1 MOCK_AGENT_ARCHIVES=1 MOCK_SPACE_DIRTY=2 (PERSONA_CLOSE_SPACE_HUB)")
        }
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-app.tab", "chats", "-tab", "dev", "-dev.openChat", "",
                               "-openAgentsFresh", "YES", "-dev.grouping", "space", "-dev.compact", "NO",
                               "-ui.style", ProcessInfo.processInfo.environment["PERSONA_UI_STYLE"] ?? "beautiful",
                               "-ui.scheme", "system"]
        app.launchPinned()
        XCTAssertTrue(app.buttons["agents.filter.all"].waitForExistence(timeout: 20), "no Agents list")
        column = app.buttons["agents.filter.all"].frame.midX - app.windows.firstMatch.frame.minX

        // The sheet: the hub's preview, the workspace's uncommitted files named as staying.
        try openCloseSheet()
        let confirm = app.buttons["closeSpace.confirm"]
        XCTAssertTrue(confirm.waitForExistence(timeout: 10), "no Close Space sheet:\n\(app.debugDescription)")
        XCTAssertTrue(app.staticTexts["closeSpace.dirty"].exists || app.descendants(matching: .any)["closeSpace.dirty"].exists,
                      "the uncommitted files are not named")
        XCTAssertEqual(app.descendants(matching: .any).matching(identifier: "closeSpace.agent").count, 2, "not both of course's Agents")
        try shot("close-space-sheet")

        // Closed: the space leaves the list, the toast offers Undo, and Undo brings it back.
        confirm.tap()
        let undo = app.buttons.matching(NSPredicate(format: "label IN %@", ["撤销", "Undo"])).firstMatch
        XCTAssertTrue(undo.waitForExistence(timeout: 10), "no Undo after the close")
        try shot("close-space-done")
        XCTAssertFalse(quietRow("course").exists, "course still listed after the close")
        undo.tap()
        XCTAssertTrue(quietRow("course").waitForExistence(timeout: 10), "Undo did not bring course back")

        // On an iPad the list is the sidebar, whose foot covers its last rows; Archived Agents is the phone's page too.
        guard UIDevice.current.userInterfaceIdiom == .phone else { return }

        // Closed again, its Agents are in Archived Agents, and one is restored from there.
        try openCloseSheet()
        XCTAssertTrue(app.buttons["closeSpace.confirm"].waitForExistence(timeout: 10))
        app.buttons["closeSpace.confirm"].tap()
        XCTAssertTrue(undo.waitForExistence(timeout: 10))
        try openArchived()
        let restore = app.buttons["archivedAgents.restore"].firstMatch
        XCTAssertTrue(restore.waitForExistence(timeout: 10), "no archived Agent to restore:\n\(app.debugDescription)")
        let before = app.buttons.matching(identifier: "archivedAgents.restore").count
        try shot("archived-agents")
        restore.tap()
        for _ in 0..<20 where app.buttons.matching(identifier: "archivedAgents.restore").count >= before { usleep(250_000) }
        XCTAssertLessThan(app.buttons.matching(identifier: "archivedAgents.restore").count, before, "the restored Agent is still listed")
    }

    /// The idle "course" space's long press, then Close Space….
    @MainActor private func openCloseSheet() throws {
        let course = quietRow("course")
        scrollDown(to: course)
        for _ in 0..<20 where !(course.exists && course.isHittable) { usleep(250_000) }
        course.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).press(forDuration: 1.2)
        let item = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@ OR label BEGINSWITH %@", "关闭空间", "Close Space")).firstMatch
        XCTAssertTrue(item.waitForExistence(timeout: 5), "no Close Space in the menu")
        item.tap()
    }

    /// Agents › ⋯ › Archived Agents (on a phone the shell's Agents button holds the list's menu).
    @MainActor private func openArchived() throws {
        let menu = app.buttons.matching(identifier: "shell-agents").allElementsBoundByIndex.first(where: \.isHittable)
            ?? app.buttons.matching(NSPredicate(format: "label CONTAINS %@ OR label CONTAINS %@", "分组：", "Grouping:")).firstMatch
        menu.tap()
        let item = app.buttons.matching(NSPredicate(format: "label IN %@", ["已归档的 Agent", "Archived Agents"])).firstMatch
        for _ in 0..<3 where !item.exists { app.swipeUp(velocity: .slow) }
        XCTAssertTrue(item.waitForExistence(timeout: 5), "no Archived Agents in the Agents menu")
        item.tap()
    }

    /// Idle Spaces close the list: drags in the list's own column until the row is on screen.
    @MainActor private func scrollDown(to element: XCUIElement) {
        let window = app.windows.firstMatch
        let from = window.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: column, dy: window.frame.height * 0.7))
        for _ in 0..<40 where !element.exists {
            from.press(forDuration: 0.05, thenDragTo: from.withOffset(CGVector(dx: 0, dy: -420)), withVelocity: .fast, thenHoldForDuration: 0.2)
        }
        let bottom = window.frame.maxY - 48 // clear of the home indicator (the list may end here)
        for _ in 0..<12 where element.exists && element.frame.maxY > bottom {
            from.press(forDuration: 0.05, thenDragTo: from.withOffset(CGVector(dx: 0, dy: -200)), withVelocity: .slow, thenHoldForDuration: 0.3)
        }
        XCTAssertTrue(element.exists && element.frame.maxY <= bottom, "\(element) is not on screen")
    }

    @MainActor private func quietRow(_ name: String) -> XCUIElement {
        app.buttons.matching(identifier: "agents.quietSpace").matching(NSPredicate(format: "label CONTAINS %@", name)).firstMatch
    }

    @MainActor private func shot(_ name: String) throws {
        let screenshot = XCUIScreen.main.screenshot()
        let attachment = XCTAttachment(screenshot: screenshot)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            let tag = ProcessInfo.processInfo.environment["PERSONA_SHOT_TAG"].map { "-" + $0 } ?? ""
            try screenshot.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + tag + ".png"))
        }
    }
}
