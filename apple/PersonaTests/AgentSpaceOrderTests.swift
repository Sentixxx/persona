import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The Agents list's spaces in the hub's order (#19150, #19276; docs/protocol/agent-states.md "Space order"): asked for
/// only from a hub that has it, kept through refreshes, pages and query changes, read again for a pin's hint (once for a
/// burst), drawn by By Project with the unnamed spaces after; an older hub's list keeps the app's own order. Made-up values.
@MainActor struct AgentSpaceOrderTests {
    private static let feature = SpaceOrder.feature

    private func session(_ id: String, state: String, space: String?, workspace: String? = nil, cwd: String = "/code/app",
                         updated: TimeInterval, machine: String = "box", group: String = "") throws -> Session {
        let f = ISO8601DateFormatter()
        var fields: [String: Any] = ["machine_id": machine, "session_id": id, "title": id, "cwd": cwd, "status": "idle", "state": state,
                                     "updated_at": f.string(from: Date(timeIntervalSince1970: updated)),
                                     "state_since": f.string(from: Date(timeIntervalSince1970: updated))]
        if let space { fields["space_id"] = space; fields["space_name"] = space }
        if let workspace { fields["workspace_id"] = workspace }
        var row = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: fields))
        row.group = group
        return row
    }

    private func order(_ spaces: [(String, String)]) -> SpaceOrder {
        SpaceOrder(spaces.map { SpaceOrder.Space(machineID: $0.0, id: $0.1) })
    }

    /// Needs you (`a`), unread (`b`), working (`c`), idle (`d`), and `e`, idle but for a pinned Agent that needs you.
    private func fixture() throws -> [Session] {
        [try session("a1", state: "needs_you", space: "a", updated: 100),
         try session("b1", state: "unread", space: "b", updated: 400),
         try session("c1", state: "working", space: "c", updated: 500),
         try session("d1", state: "idle", space: "d", updated: 300),
         try session("e1", state: "idle", space: "e", updated: 200),
         try session("pinned", state: "needs_you", space: "e", updated: 600)]
    }

    private func settings(_ orders: [String: SpaceOrder] = [:], filter: AgentFilter = .all, sort: String = "state",
                          pinnedSpaces: [String] = []) -> AgentListProjection.Settings {
        var settings = AgentListProjection.Settings(grouping: "space", sort: sort, filter: filter)
        var pins = Pins()
        pins.sessions = ["box/pinned"]
        pins.spaces = pinnedSpaces
        settings.preferences[""] = .init(pins: pins, mutes: Pins())
        settings.spaceOrders = orders
        return settings
    }

    private func spaces(_ sessions: [Session], _ settings: AgentListProjection.Settings) -> (active: [String], quiet: [String]) {
        let projection = AgentListProjection.build(.init(sessions: sessions, machines: [], settings: settings))
        return (projection.active.map(\.spaceID), projection.quiet.map(\.spaceID))
    }

    // MARK: drawing

    /// An older hub (no order): the app's own rule, the pinned Agent counting for no space, as before.
    @Test func withoutTheHubsOrderTheAppOrdersSpacesItself() throws {
        let local = spaces(try fixture(), settings())
        #expect(local.active == ["a", "b", "c"])
        #expect(local.quiet == ["d", "e"], "e is idle: its pinned Agent that needs you counts for no space")
    }

    /// The hub's order wins over the rows the app holds; a space it does not name follows the named ones.
    @Test func spacesFollowTheHubsOrderAndTheUnnamedOnesFollowThem() throws {
        let rows = try fixture() + [try session("f1", state: "working", space: "f", updated: 700)]
        let hub = order([("box", "c"), ("box", "e"), ("box", "a"), ("box", "b"), ("box", "d")])
        let drawn = spaces(rows, settings(["": hub]))
        #expect(drawn.active == ["c", "a", "b", "f"])
        #expect(drawn.quiet == ["e", "d"])
        #expect(spaces(rows, settings()).active == ["a", "b", "f", "c"], "the app's own order differs, so the hub's is the one drawn")
    }

    /// Pinned spaces still come first, in the hub's order; a quick filter and Recently Updated keep their latest first.
    @Test func pinnedSpacesQuickFiltersAndRecentlyUpdatedKeepTheirRules() throws {
        let rows = try fixture() + [try session("f1", state: "working", space: "f", updated: 700)]
        let hub = order([("box", "c"), ("box", "e"), ("box", "a"), ("box", "b"), ("box", "d")])
        #expect(spaces(rows, settings(["": hub], pinnedSpaces: ["box/b", "box/c"])).active == ["c", "b", "a", "f"])
        #expect(spaces(rows, settings(["": hub], filter: .working)).active == ["f", "c"], "latest first, not the hub's c, f")
        #expect(spaces(rows, settings(filter: .working)).active == ["f", "c"])
        #expect(spaces(rows, settings(["": hub], sort: "updated")).active == ["f", "c", "b", "a"])
        #expect(spaces(rows, settings(sort: "updated")).active == ["f", "c", "b", "a"])
    }

    /// By Project's groups by the hub's names: a workspace by its id, the agents in no space (each folder of them) by "".
    @Test func workspaceAndFolderGroupsTakeTheHubsPlaces() throws {
        let rows = [try session("w", state: "needs_you", space: nil, workspace: "w1", updated: 900),
                    try session("n1", state: "working", space: nil, cwd: "/code/notes", updated: 100),
                    try session("n2", state: "working", space: nil, cwd: "/code/site", updated: 200)]
        let groups = SpaceGroup.build(rows, byProject: true)
        #expect(Set(groups.map(\.orderID)) == ["w1", ""])
        let drawn = AgentListProjection.inHubOrder(groups, orders: ["": order([("box", ""), ("box", "w1")])])
        #expect(drawn.map(\.orderID) == ["", "", "w1"])
        #expect(drawn.prefix(2).map(\.looseFolder) == groups.filter { $0.looseFolder != nil }.map(\.looseFolder),
                "the folders keep the app's order between them")
    }

    /// Several hubs: each hub's spaces keep its order (none: the app's), the app's order choosing between their next ones.
    @Test func eachHubKeepsItsOwnOrderAmongSeveral() throws {
        let rows = [try session("x1", state: "needs_you", space: "x", updated: 900),
                    try session("p1", state: "needs_you", space: "p", updated: 800, group: "other"),
                    try session("q1", state: "unread", space: "q", updated: 700, group: "other"),
                    try session("y1", state: "working", space: "y", updated: 600)]
        let groups = SpaceGroup.build(rows, byProject: true)
        #expect(groups.map(\.spaceID) == ["x", "p", "q", "y"])
        let drawn = AgentListProjection.inHubOrder(groups, orders: ["": order([("box", "y"), ("box", "x")])])
        #expect(drawn.map(\.spaceID) == ["p", "q", "y", "x"])
    }

    /// The DEBUG shadow does not compare By Project's spaces in a hub's order with the core's own rule.
    @Test func theSortShadowLeavesTheHubsOrderOut() async throws {
        let reports = Reports()
        let shadow = AgentSortShadow(report: { mismatch in Task { await reports.add(mismatch.rule) } },
                                     project: { _ in Issue.record("the core was asked"); return "{}" })
        let input = AgentListProjection.Input(sessions: try fixture(), machines: [],
                                              settings: settings(["": order([("box", "c")])]))
        shadow.submit(input)
        let end = ContinuousClock.now + .seconds(10)
        while await reports.rules.count < 2, ContinuousClock.now < end { // the scope's report and the summary
            try await Task.sleep(for: .milliseconds(5))
        }
        #expect(Set(await reports.rules) == ["space-order-scope", "summary-compared-0-mismatches-0"])
    }

    private actor Reports {
        var rules: [String] = []
        func add(_ rule: String) { rules.append(rule) }
    }

    // MARK: the hub's answers and hints

    @Test func aPageCarriesTheOrderOnlyWhenTheListAsks() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"remove":[],"revision":"r1","total":0,"has_more":false,"space_order":[{"machine_id":"box","id":"c"},{"machine_id":"box","id":""}]}"#)
        var client = hub.client
        client.sessionList = true
        _ = try await client.sessionListPage(SessionListQuery())
        #expect(hub.sent("GET", "/api/v1/sessions").last?.query["with_space_order"] == nil, "an older hub is never sent it")
        client.sessionsSpaceOrder = true
        let page = try await client.sessionListPage(SessionListQuery(), cursor: "next")
        #expect(hub.sent("GET", "/api/v1/sessions").last?.query["with_space_order"] == "1", "every page of the list, a cursor's too")
        #expect(page.spaceOrder == order([("box", "c"), ("box", "")]))
        #expect(page.spaceOrder?.place(machineID: "box", id: "") == 1 && page.spaceOrder?.place(machineID: "box", id: "x") == nil)
        _ = try await client.sessionListPage(SessionListQuery(legacy: true))
        #expect(hub.sent("GET", "/api/v1/sessions").last?.query["with_space_order"] == "1", "a complete copy's too")

        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[],"remove":[],"revision":"r1","total":0,"has_more":false,"space_order":{"box":"c"}}"#)
        let odd = try await client.sessionListPage(SessionListQuery())
        #expect(odd.isPaged && odd.spaceOrder == nil, "an order of another shape loses the order, not the page")
    }

    @Test func aHintSaysWhenOnlyTheOrderChanged() {
        func flag(_ json: String) -> Bool? {
            guard case .sessionsList(_, _, let spaceOrder)? = ServerEvent.decode(Data(json.utf8)) else { return nil }
            return spaceOrder
        }
        #expect(flag(#"{"type":"sessions_list","revision":"r1","space_order":true}"#) == true)
        #expect(flag(#"{"type":"sessions_list","revision":"r1"}"#) == false)
        #expect(flag(#"{"type":"sessions_list","revision":"r1","space_order":"yes"}"#) == false)
    }

    /// A pin moves spaces and no row: its hint, at the revision the list holds, reads once however many come, and a
    /// pull to refresh or a query change keeps the order until the next answer brings one.
    @Test func aPinsHintsReadTheOrderOnceAndTheOrderOutlivesReads() async throws {
        var current = order([("box", "a"), ("box", "b")])
        var sends = true
        var firsts = 0, deltas = 0
        let list = SessionListModel<Session>(id: { $0.id }, removalID: { SessionListIdentity.runtime($0, group: "")?.path },
            fetch: { _, _, since in
                if since == nil { firsts += 1 } else { deltas += 1 }
                return SessionListPage(sessions: [], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 0,
                                       spaceOrder: sends ? current : nil)
            },
            counts: { _ in SessionListCounts(total: 0, machine: [:], project: [:], group: [:], state: [:], revision: "r1") },
            waitForHints: {})
        await list.load()
        #expect(list.spaceOrder == current && firsts == 1)

        current = order([("box", "b"), ("box", "a")])
        for _ in 0..<12 { list.invalidate(revision: "r1", spaceOrder: true) }
        for _ in 0..<500 where list.spaceOrder != current { try await Task.sleep(for: .milliseconds(2)) }
        for _ in 0..<20 { await Task.yield() }
        #expect(list.spaceOrder == current)
        #expect(deltas == 1, "one read for the burst")

        list.invalidate(revision: "r1")
        for _ in 0..<20 { await Task.yield() }
        #expect(deltas == 1, "a row hint at the held revision reads nothing")

        sends = false // an answer without the order (a manager away from the set) keeps the last one
        await list.refresh()
        #expect(deltas == 2 && list.spaceOrder == current)
        await list.select(SessionListQuery(state: "working"))
        #expect(firsts == 2 && list.spaceOrder == current, "a new query starts over its rows, not the order")
    }

    /// The app asks for, reads again for a pin's hint, and draws the order only while the hub's hello has the feature;
    /// without it, its own order, and a hint about the order at the held revision reads nothing.
    @Test func theOrderIsTheHubsOnlyWhileItsHelloHasIt() async throws {
        let hub = FakeHub()
        var current = #"[{"machine_id":"box","id":"c"}]"#
        hub.on("GET", "/api/v1/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":0,"machine":{},"project":{},"group":{},"state":{},"revision":"r1"}"#.utf8)
            }
            let order = req.query["with_space_order"] == "1" ? #","space_order":\#(current)"# : ""
            return Data(#"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0\#(order)}"#.utf8)
        }
        func pages() -> [LocalRequest] { hub.sent("GET", "/api/v1/sessions").filter { $0.query["counts"] == nil } }
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "space-order-" + UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        let link = try #require(model.link(""))
        link.received(HubHello(features: ["sessions_list"]))
        await model.sessionLists.select(SessionListQuery(), hub: nil, model: model)
        #expect(pages().count == 1 && pages().last?.query["with_space_order"] == nil)
        #expect(model.sessionLists.spaceOrders.isEmpty)
        for _ in 0..<3 { model.handle(.sessionsList(revision: "r1", spaceOrder: true), group: "") }
        try await Task.sleep(for: .milliseconds(600)) // past the hint's wait (150 ms): nothing is read in it
        #expect(pages().count == 1, "an older hub's list holds its revision")

        link.received(HubHello(features: ["sessions_list", Self.feature]))
        current = #"[{"machine_id":"box","id":"d"},{"machine_id":"box","id":"c"}]"#
        for _ in 0..<3 { model.handle(.sessionsList(revision: "r1", spaceOrder: true), group: "") }
        for _ in 0..<500 where model.sessionLists.spaceOrders.isEmpty { try await Task.sleep(for: .milliseconds(5)) }
        #expect(model.sessionLists.spaceOrders == ["": order([("box", "d"), ("box", "c")])])
        #expect(pages().count == 2, "one read for the hints")
        #expect(pages().last?.query["since"] == "r1" && pages().last?.query["with_space_order"] == "1")

        link.received(HubHello(features: ["sessions_list"])) // rolled back, or a manager without it joined
        #expect(model.sessionLists.spaceOrders.isEmpty, "the app's own order at once, not the last one the hub sent")
    }
}
