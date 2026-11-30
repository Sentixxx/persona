import Foundation
import Testing
@testable import Persona
import PersonaWire

struct OrchestratorModelLogicTests {
    private static let catalogModels: [AgentModel] = [
        AgentModel(id: "default", name: "Default", isDefault: true),
        AgentModel(
            id: "gemini-4-neon",
            name: "Gemini 4 Neon",
            efforts: ["low", "high", "xhigh"],
            defaultEffort: "high",
            effortModels: [
                "low": "gemini-4-neon-low",
                "high": "gemini-4-neon-high",
                "xhigh": "gemini-4-neon-xhigh",
            ]
        ),
        AgentModel(id: "gemini-4-hydrogen-medium", name: "Gemini 4 Hydrogen (Medium)"),
        AgentModel(id: "gemini-4-hydrogen-high", name: "Gemini 4 Hydrogen (High)"),
        AgentModel(
            id: "gemini-pro-orchestrator-neon",
            name: "Gemini Pro Orchestrator Neon",
            orchestrator: OrchestratorSpec(
                defaultPlanner: "gemini-4-neon-xhigh",
                defaultExecutor: "gemini-4-hydrogen-medium"
            )
        ),
    ]

    @Test func detectsOrchestratorModelIDsCaseInsensitively() {
        #expect(OrchestratorModelLogic.isOrchestratorModelID("gemini-orchestrator"))
        #expect(OrchestratorModelLogic.isOrchestratorModelID("Gemini-Pro-Orchestrator-Neon"))
        #expect(!OrchestratorModelLogic.isOrchestratorModelID("gemini-4-neon-high"))
        #expect(!OrchestratorModelLogic.isOrchestratorModelID("  "))
        #expect(!OrchestratorModelLogic.isOrchestratorModelID(nil))
    }

    @Test func groupsRoleFamiliesWithoutOrchestratorOrDefaultRows() {
        let families = OrchestratorModelLogic.roleFamilies(from: Self.catalogModels)
        #expect(families.map(\.baseId) == ["gemini-4-neon", "gemini-4-hydrogen"])
        #expect(families[0].variants.map(\.id) == [
            "gemini-4-neon-low",
            "gemini-4-neon-high",
            "gemini-4-neon-xhigh",
        ])
        #expect(families[1].variants.map(\.id) == [
            "gemini-4-hydrogen-medium",
            "gemini-4-hydrogen-high",
        ])
    }

    @Test func resolvesRoleDefaultsWithInheritedThenLocalDefaultThenCatalogSpec() {
        let fromSpec = OrchestratorModelLogic.resolveRoleDefaults(
            models: Self.catalogModels,
            selectedModel: "gemini-pro-orchestrator-neon"
        )
        #expect(fromSpec == OrchestratorConfig(
            planner: "gemini-4-neon-xhigh",
            executor: "gemini-4-hydrogen-medium"
        ))

        let withLocalDefault = OrchestratorModelLogic.resolveRoleDefaults(
            models: Self.catalogModels,
            selectedModel: "gemini-pro-orchestrator-neon",
            localDefault: OrchestratorConfig(planner: "gemini-4-neon-high", executor: nil)
        )
        #expect(withLocalDefault == OrchestratorConfig(
            planner: "gemini-4-neon-high",
            executor: "gemini-4-hydrogen-medium"
        ))

        let withInherited = OrchestratorModelLogic.resolveRoleDefaults(
            models: Self.catalogModels,
            selectedModel: "gemini-pro-orchestrator-neon",
            inherited: OrchestratorConfig(planner: "gemini-4-hydrogen-high"),
            localDefault: OrchestratorConfig(planner: "gemini-4-neon-high", executor: "gemini-4-hydrogen-high")
        )
        #expect(withInherited == OrchestratorConfig(
            planner: "gemini-4-hydrogen-high",
            executor: "gemini-4-hydrogen-high"
        ))
    }

    @Test func validationRejectsRecursiveAndInvalidRoleModels() {
        let valid = OrchestratorModelLogic.validationProblems(
            for: OrchestratorConfig(planner: "gemini-4-neon-high", executor: "gemini-4-hydrogen-high"),
            selectedModel: "gemini-pro-orchestrator-neon",
            models: Self.catalogModels
        )
        #expect(valid.isEmpty)

        let recursive = OrchestratorModelLogic.validateRoleModelID("gemini-pro-orchestrator-neon", models: Self.catalogModels)
        #expect(recursive.problem == .recursive)

        let invalid = OrchestratorModelLogic.validateRoleModelID("bad model name", models: Self.catalogModels)
        #expect(invalid.problem == .invalid)

        let nonOrchProblems = OrchestratorModelLogic.validationProblems(
            for: OrchestratorConfig(planner: "gemini-4-neon-high"),
            selectedModel: "gemini-4-neon-high",
            models: Self.catalogModels
        )
        #expect(!nonOrchProblems.isEmpty)
    }

    @Test func patchAndProfileSerializationStayRollingUpgradeSafe() throws {
        // Omitting orchestrator when nil and nothing needs clearing.
        let omittedPatch = ModelConfigurationPatch(
            revision: 1,
            binding: ModelBinding(provider: "launcher.agy", model: "gemini-pro-orchestrator-neon"),
            fields: ["provider", "model", "orchestrator"],
            includeOrchestrator: false
        )
        let omittedJSON = try decodeDict(JSON.encoder.encode(omittedPatch))
        #expect(omittedJSON["orchestrator"] == nil)

        // Emitting explicit null ONLY when clearing an existing orchestrator override.
        let clearPatch = ModelConfigurationPatch(
            revision: 1,
            binding: ModelBinding(provider: "launcher.agy", model: "gemini-4-neon-high"),
            fields: ["provider", "model", "orchestrator"],
            includeOrchestrator: true
        )
        let clearJSON = try decodeDict(JSON.encoder.encode(clearPatch))
        #expect(clearJSON["orchestrator"] is NSNull)

        // StartRequest omits empty/nil orchestrator and encodes non-empty orchestrator.
        let bareStart = try decodeDict(JSON.encoder.encode(
            APIClient.StartRequest(machineID: "box", cwd: "/w", launcher: "agy")
        ))
        #expect(bareStart["orchestrator"] == nil)

        let orchStart = try decodeDict(JSON.encoder.encode(
            APIClient.StartRequest(
                machineID: "box",
                cwd: "/w",
                launcher: "agy",
                model: "gemini-pro-orchestrator-neon",
                orchestrator: OrchestratorConfig(planner: "gemini-4-neon-xhigh")
            )
        ))
        let sentOrch = try #require(orchStart["orchestrator"] as? [String: Any])
        #expect(sentOrch["planner"] as? String == "gemini-4-neon-xhigh")
        #expect(sentOrch["executor"] == nil)

        // Profile purpose & tier omit empty orchestrator configs.
        let saveInput = ModelProfileSaveInput(
            revision: 2,
            name: "Orch Profile",
            purposes: [
                "assistant": ModelBinding(provider: "launcher.agy", model: "gemini-pro-orchestrator-neon", orchestrator: OrchestratorConfig()),
                "agent.new": ModelBinding(provider: "launcher.agy", model: "gemini-pro-orchestrator-neon", orchestrator: OrchestratorConfig(executor: "gemini-4-hydrogen-medium")),
            ],
            tiers: [
                "clean": ModelProfileTier(launcher: "agy", model: "gemini-4-neon-high", orchestrator: OrchestratorConfig()),
                "orch": ModelProfileTier(launcher: "agy", model: "gemini-pro-orchestrator-neon", orchestrator: OrchestratorConfig(planner: "gemini-4-neon-high")),
            ]
        )
        let profileJSON = try decodeDict(JSON.encoder.encode(saveInput))
        let purposes = try #require(profileJSON["purposes"] as? [String: [String: Any]])
        #expect(purposes["assistant"]?["orchestrator"] == nil)
        #expect((purposes["agent.new"]?["orchestrator"] as? [String: Any])?["executor"] as? String == "gemini-4-hydrogen-medium")
        let tiers = try #require(profileJSON["tiers"] as? [String: [String: Any]])
        #expect(tiers["clean"]?["orchestrator"] == nil)
        #expect((tiers["orch"]?["orchestrator"] as? [String: Any])?["planner"] as? String == "gemini-4-neon-high")
    }

    @Test func profileDraftValidationBlocksRecursiveRolesAndEffortOnOrchestrator() {
        var draft = ModelProfileDraft(
            name: "Scheme",
            purposeOrder: ["assistant"],
            purposes: [
                "assistant": ModelProfilePurposeDraft(
                    included: true,
                    provider: "launcher.agy",
                    model: "gemini-pro-orchestrator-neon",
                    effort: "high",
                    orchestrator: OrchestratorConfig(planner: "gemini-pro-orchestrator-neon")
                )
            ],
            tiers: [
                ModelProfileTierDraft(
                    id: "t1",
                    name: "orch",
                    launcher: "agy",
                    model: "gemini-pro-orchestrator-neon",
                    effort: "xhigh",
                    orchestrator: OrchestratorConfig(executor: "bad model")
                )
            ]
        )
        let problems = ModelProfilesLogic.draftProblems(draft)
        #expect(problems.count >= 4)

        draft.purposes["assistant"]?.effort = ""
        draft.purposes["assistant"]?.orchestrator = OrchestratorConfig(planner: "gemini-4-neon-high")
        draft.tiers[0].effort = ""
        draft.tiers[0].orchestrator = OrchestratorConfig(executor: "gemini-4-hydrogen-medium")
        #expect(ModelProfilesLogic.draftProblems(draft).isEmpty)
    }

    @Test func agentSettingEnumOptionsFilterRecursiveValuesAndPreserveUnlisted() {
        let setting = APIClient.ClaudeSetting(
            key: "orchestrator.planner",
            title: "Planner",
            detail: "Default planner",
            type: "enum",
            options: ["gemini-4-neon-high", "gemini-pro-orchestrator-neon"],
            default: nil,
            value: .string("custom-planner-v1"),
            ignoredValue: nil
        )
        let options = AgentSettingOptions.enumOptions(for: setting, currentValue: setting.value?.string)
        #expect(options.map { $0.value } == ["gemini-4-neon-high", "custom-planner-v1"])
    }

    private func decodeDict(_ data: Data) throws -> [String: Any] {
        try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
    }
}
