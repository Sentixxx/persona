import XCTest

/// End-to-end UI tests for the WeChat-style "Hold to Transcribe" composer capsule (`ComposerTalkCapsule`):
/// toggling between keyboard and capsule modes, keeping Voice Chat (`shell-composer-voice`) distinct on the right,
/// holding the capsule to send, sliding up to cancel, sliding up-right to edit in the field, and long-pressing the
/// collapsed input strip directly. Runs against `scripts/mock/mock_hub.py` (`TEST_RUNNER_PERSONA_MOCK_HUB`).
final class ComposerTalkCapsuleUITests: XCTestCase {
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let sampleWords = "voice capsule transcript"
    private var app: XCUIApplication!
    private var hub = ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let mockHub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        hub = mockHub
    }

    override func tearDown() {
        app?.terminate()
        super.tearDown()
    }

    private var modeToggle: XCUIElement { app.buttons["shell-composer-talk-mode"].firstMatch }
    private var capsule: XCUIElement { app.buttons["shell-composer-talk-capsule"].firstMatch }
    private var field: XCUIElement { app.descendants(matching: .any)["shell-composer-field"].firstMatch }
    private var voice: XCUIElement { app.buttons["shell-composer-voice"].firstMatch }
    private var plus: XCUIElement { app.buttons["shell-composer-add"].firstMatch }

    @MainActor private var draft: String {
        let value = field.value as? String ?? ""
        return value == field.placeholderValue ? "" : value
    }

    @MainActor private func openMain(_ extra: [String] = []) {
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app = XCUIApplication()
        app.launchArguments = [
            "-pairURL", pair,
            "-app.tab", "assistant",
            "-tab", "assistant",
            "-openAssistant", main,
            "-showDictationSample", sampleWords,
        ] + extra
        app.launchPinned()
        XCTAssertTrue(field.waitForExistence(timeout: 30), "composer field missing")
        clearDraftIfNeeded()
    }

    @MainActor private func clearDraftIfNeeded() {
        guard !draft.isEmpty else { return }
        let hide = app.buttons["shell-composer-dismiss-keyboard"].firstMatch
        field.tap()
        _ = hide.waitForExistence(timeout: 5)
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.95, dy: 0.9)).tap()
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: draft.count + 2))
        if hide.exists { hide.tap() }
        sleep(2)
    }

    private func sentMessages() throws -> [String] {
        let data = try Data(contentsOf: URL(string: hub + "/mock/sent")!)
        let json = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        return ((json?["sent"] as? [Any]) ?? []).map { "\($0)" }
    }

    @MainActor private func centerCoordinate(of element: XCUIElement) -> XCUICoordinate {
        let frame = element.frame
        return app.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: frame.midX, dy: frame.midY))
    }

    @MainActor func testModeToggleSwitchesCapsuleAndKeepsVoiceCallButtonDistinct() {
        openMain()
        XCTAssertTrue(modeToggle.exists && modeToggle.isHittable, "talk mode toggle missing")
        let hadVoice = voice.exists

        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5) && capsule.isHittable, "hold-to-talk capsule did not appear")
        XCTAssertTrue(plus.exists && plus.isHittable, "+ button must stay reachable")
        if hadVoice {
            XCTAssertTrue(voice.exists && voice.isHittable, "right-side Voice Chat handset must stay separate and hittable")
            XCTAssertLessThanOrEqual(capsule.frame.maxX, voice.frame.minX + 2, "capsule overlapped Voice Chat button")
        }

        modeToggle.tap()
        XCTAssertTrue(field.waitForExistence(timeout: 5), "field did not return when switching back to keyboard")
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), "switching back to keyboard should focus field")
    }

    @MainActor func testHoldCapsuleAndReleaseSendsTranscript() throws {
        openMain()
        let before = try sentMessages().count
        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5))

        capsule.press(forDuration: 2.2)

        let deadline = Date.now.addingTimeInterval(5)
        while try sentMessages().count == before, Date.now < deadline { usleep(200_000) }
        let all = try sentMessages()
        XCTAssertEqual(all.count, before + 1, "releasing on the capsule did not send")
        XCTAssertTrue(all.last?.contains(sampleWords) == true, "unexpected sent payload: \(all.last ?? "")")
        XCTAssertTrue(capsule.exists, "persistent capsule mode should remain active for consecutive holds")
    }

    @MainActor func testHoldCapsuleAndSlideUpCancelsWithoutSending() throws {
        openMain()
        let before = try sentMessages().count
        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5))

        let start = centerCoordinate(of: capsule)
        start.press(forDuration: 2.0, thenDragTo: start.withOffset(CGVector(dx: 0, dy: -110)))
        sleep(1)

        XCTAssertEqual(try sentMessages().count, before, "sliding up should cancel without sending")
    }

    @MainActor func testHoldCapsuleAndSlideUpRightFillsDraftForEditing() throws {
        openMain()
        let before = try sentMessages().count
        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5))

        let start = centerCoordinate(of: capsule)
        start.press(forDuration: 2.2, thenDragTo: start.withOffset(CGVector(dx: 84, dy: -110)))

        XCTAssertTrue(field.waitForExistence(timeout: 5), "edit release should return to text field")
        XCTAssertEqual(draft, sampleWords, "edit release did not populate draft")
        XCTAssertEqual(try sentMessages().count, before, "edit release must not send immediately")
        clearDraftIfNeeded()
    }

    @MainActor func testDirectLongPressOnCollapsedFieldTranscribesAndSends() throws {
        openMain()
        let before = try sentMessages().count
        let start = centerCoordinate(of: field)

        start.press(forDuration: 2.4)

        let deadline = Date.now.addingTimeInterval(5)
        while try sentMessages().count == before, Date.now < deadline { usleep(200_000) }
        let all = try sentMessages()
        XCTAssertEqual(all.count, before + 1, "direct long-press on collapsed field did not send")
        XCTAssertTrue(all.last?.contains(sampleWords) == true, "unexpected sent payload: \(all.last ?? "")")
        XCTAssertFalse(capsule.exists, "transient field hold should return to text mode after release")
    }
}
