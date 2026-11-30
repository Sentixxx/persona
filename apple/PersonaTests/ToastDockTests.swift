import CoreGraphics
import Foundation
import Testing
@testable import Persona

/// Where the app's toast sits while a page asks for its bottom (#19082, `ToastDock`, `ToastPlace`): the Inbox list's
/// toasts sat on its section bar and source chips under the top bar.
@Suite struct ToastDockTests {
    private let list = ToastDock.Spot(minX: 0, maxX: 390, bottom: 760)
    private let keyboardUp = ToastDock.Spot(minX: 0, maxX: 390, bottom: 420)

    @Test func aToastTakesTheDockThereIsAsItComes() {
        var place = ToastPlace()
        let first = UUID(), second = UUID()
        #expect(place.place(first, dock: nil) == nil, "no page asks: under the top bar, as everywhere")
        place.update(first, dock: nil)
        #expect(place.place(second, dock: list) == list, "the list in front: at its bottom")
    }

    /// Done on an item's page closes it and the list comes back as the hub answers: the toast goes to the list's bottom
    /// whether it came before the list was back or after.
    @Test func aDockThatComesWhileItShowsTakesIt() {
        var place = ToastPlace()
        let toast = UUID()
        place.update(toast, dock: nil)
        #expect(place.spot == nil)
        place.update(toast, dock: list)
        #expect(place.spot == list, "the list came back in front: the toast moves to its bottom")
        place.update(toast, dock: keyboardUp)
        #expect(place.spot == keyboardUp, "it follows the dock as the keyboard comes")
    }

    /// An item opened from the list while its toast shows: the toast stays where it is, no jump up the screen.
    @Test func aDockThatGoesLeavesItWhereItIs() {
        var place = ToastPlace()
        let toast = UUID()
        place.update(toast, dock: list)
        place.update(toast, dock: nil)
        #expect(place.spot == list)
        #expect(place.place(toast, dock: nil) == list)
    }

    /// Gone, it leaves from where it was; the next one, with no page asking, is at the top again.
    @Test func theNextToastWithoutADockIsAtTheTop() {
        var place = ToastPlace()
        let first = UUID(), second = UUID()
        place.update(first, dock: list)
        place.update(nil, dock: nil)
        #expect(place.spot == list, "the one going leaves from the bottom")
        #expect(place.place(second, dock: nil) == nil)
        place.update(second, dock: nil)
        #expect(place.spot == nil)
    }

    /// The column as the toast window can use it: cut to its safe area, nothing when too little of it is on screen.
    @Test func aSpotIsCutToTheWindowAndNeedsRoom() {
        let area = CGRect(x: 0, y: 59, width: 390, height: 751)
        #expect(list.fitted(in: area) == list)
        // Below the safe area's foot (a page with nothing docked under it): at that foot.
        #expect(ToastDock.Spot(minX: 0, maxX: 390, bottom: 844).fitted(in: area)?.bottom == area.maxY)
        // An iPad's list column beside an item: that column alone.
        let iPad = CGRect(x: 0, y: 24, width: 1180, height: 796)
        #expect(ToastDock.Spot(minX: 0, maxX: 420, bottom: 760).fitted(in: iPad) == ToastDock.Spot(minX: 0, maxX: 420, bottom: 760))
        // A list column slid mostly off the window: the top.
        #expect(ToastDock.Spot(minX: -380, maxX: 40, bottom: 760).fitted(in: iPad) == nil)
        #expect(ToastDock.Spot(minX: 0, maxX: 390, bottom: 760).fitted(in: .zero) == nil, "not measured yet")
        #expect(ToastDock.Spot(minX: 0, maxX: 390, bottom: 40).fitted(in: area) == nil, "above the safe area")
    }
}
