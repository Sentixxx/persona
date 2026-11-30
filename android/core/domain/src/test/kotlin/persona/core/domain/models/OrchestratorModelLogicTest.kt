package persona.core.domain.models

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.LocalCLIDefault
import persona.core.contracts.api.OrchestratorConfig
import persona.core.contracts.api.OrchestratorSpec

class OrchestratorModelLogicTest {
    @Test fun identifiesOrchestratorModelIdsCaseInsensitively() {
        assertTrue(OrchestratorModelLogic.isOrchestratorModelId("gemini-pro-orchestrator"))
        assertTrue(OrchestratorModelLogic.isOrchestratorModelId("gemini-pro-orchestrator-neon"))
        assertTrue(OrchestratorModelLogic.isOrchestratorModelId("Gemini-Orchestrator-2"))
        assertFalse(OrchestratorModelLogic.isOrchestratorModelId("gemini-4-neon-high"))
        assertFalse(OrchestratorModelLogic.isOrchestratorModelId("orchestrator"))
        assertFalse(OrchestratorModelLogic.isOrchestratorModelId("  "))
    }

    @Test fun groupsRoleFamiliesFromEffortModelsAndVariantIdsWithoutFabricating() {
        val models = listOf(
            AgentModel(id = "default", name = "Default"),
            AgentModel(
                id = "gemini-pro-orchestrator",
                name = "Gemini Pro Orchestrator",
                orchestrator = OrchestratorSpec(defaultPlanner = "claude-4-high"),
            ),
            AgentModel(
                id = "claude-4",
                name = "Claude 4",
                efforts = listOf("low", "high"),
                defaultEffort = "high",
                effortModels = mapOf("high" to "claude-4-high", "low" to "claude-4-low"),
            ),
            AgentModel(id = "gpt-5", name = "GPT 5", efforts = listOf("low", "high")),
            AgentModel(id = "gemini-4-neon-high", name = "Gemini 4 Neon (high)"),
            AgentModel(id = "gemini-4-neon-low", name = "Gemini 4 Neon (low)"),
            AgentModel(id = "gemini-4-neon", name = "Gemini 4 Neon"),
        )
        val families = OrchestratorModelLogic.roleFamilies(models)
        assertEquals(listOf("claude-4", "gpt-5", "gemini-4-neon"), families.map { it.baseId })

        val claude = families.first { it.baseId == "claude-4" }
        assertEquals(listOf("claude-4-low", "claude-4-high"), claude.variants.map { it.id })
        assertEquals("claude-4-high", OrchestratorModelLogic.defaultVariantId(claude))

        // No effortModels map: never fabricates "$id-$level" ids
        val gpt5 = families.first { it.baseId == "gpt-5" }
        assertEquals(listOf("gpt-5"), gpt5.variants.map { it.id })
        assertNull(gpt5.variants.single().effort)

        val gemini = families.first { it.baseId == "gemini-4-neon" }
        assertEquals("Gemini 4 Neon", gemini.name)
        assertEquals(listOf("gemini-4-neon", "gemini-4-neon-low", "gemini-4-neon-high"), gemini.variants.map { it.id })
    }

    @Test fun resolvesRoleDefaultsWithInheritedThenLocalDefaultThenModelSpec() {
        val models = listOf(
            AgentModel(
                id = "gemini-pro-orchestrator",
                orchestrator = OrchestratorSpec(
                    defaultPlanner = "model-planner",
                    defaultExecutor = "model-executor",
                ),
            ),
        )
        val resolved = OrchestratorModelLogic.resolveRoleDefaults(
            modelId = "gemini-pro-orchestrator",
            models = models,
            inherited = OrchestratorConfig(planner = "inherited-planner"),
            localDefault = LocalCLIDefault(
                orchestrator = OrchestratorConfig(planner = "local-planner", executor = "local-executor"),
            ),
        )
        assertEquals(OrchestratorConfig(planner = "inherited-planner", executor = "local-executor"), resolved)

        val fromSpec = OrchestratorModelLogic.resolveRoleDefaults(
            modelId = "gemini-pro-orchestrator",
            models = models,
        )
        assertEquals(OrchestratorConfig(planner = "model-planner", executor = "model-executor"), fromSpec)
    }

    @Test fun validatesRoleIdsAgainstInvalidSyntaxAndRecursion() {
        val models = listOf(
            AgentModel(id = "custom-orch", orchestrator = OrchestratorSpec(defaultPlanner = "claude-4")),
            AgentModel(id = "claude-4"),
        )
        assertNull(OrchestratorModelLogic.validateRole("", models).problem)
        assertNull(OrchestratorModelLogic.validateRole("claude-4", models).problem)
        assertEquals(OrchestratorRoleProblem.Invalid, OrchestratorModelLogic.validateRole("bad model", models).problem)
        assertEquals(
            OrchestratorRoleProblem.Recursive,
            OrchestratorModelLogic.validateRole("gemini-pro-orchestrator-neon", models).problem,
        )
        assertEquals(OrchestratorRoleProblem.Recursive, OrchestratorModelLogic.validateRole("custom-orch", models).problem)
        assertTrue(OrchestratorModelLogic.hasProblems(OrchestratorConfig(planner = "custom-orch"), models))
        assertFalse(OrchestratorModelLogic.hasProblems(OrchestratorConfig(planner = "claude-4"), models))
    }

    @Test fun formatsSummaryUsingDisplayNames() {
        val models = listOf(
            AgentModel(id = "gemini-4-neon-high", name = "Gemini 4 Neon (high)"),
            AgentModel(id = "gemini-4-neon-low", name = "Gemini 4 Neon (low)"),
            AgentModel(id = "claude-4", name = "Claude 4"),
        )
        assertEquals(
            "Planner: Gemini 4 Neon (high) · Executor: Claude 4",
            OrchestratorModelLogic.formatSummary(
                OrchestratorConfig(planner = "gemini-4-neon-high", executor = "claude-4"),
                models,
                plannerLabel = "Planner",
                executorLabel = "Executor",
            ),
        )
    }
}
