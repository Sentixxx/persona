package persona.feature.settings

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.ClaudeSetting
import persona.core.contracts.api.ModelBinding
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelProfile
import persona.core.contracts.api.ModelProfileSave
import persona.core.contracts.api.ModelProfileSaveInput
import persona.core.contracts.api.ModelProfilesView
import persona.core.contracts.api.ModelProvider
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.OrchestratorConfig
import persona.core.contracts.api.OrchestratorSpec
import persona.core.contracts.api.ProviderModels
import persona.core.contracts.api.ResolvedBinding

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class OrchestratorSettingsTest {
    private val res get() = RuntimeEnvironment.getApplication().resources

    private val agyWrapper = ModelProvider(
        id = "launcher.agy-work",
        name = "Antigravity Work",
        kind = "launcher",
        agent = "agy",
    )
    private val claudeProvider = ModelProvider(
        id = "launcher.claude",
        name = "Claude",
        kind = "launcher",
        agent = "claude",
    )
    private val orchPurpose = ModelPurpose(
        id = "assistant",
        name = "Main chat",
        kind = "launcher",
        fields = listOf("provider", "model", "effort", "orchestrator"),
        override = ModelBinding(provider = "launcher.agy-work", model = "gemini-4-neon", effort = "high"),
        effective = ModelBinding(provider = "launcher.agy-work", model = "gemini-4-neon", effort = "high"),
    )
    private val agyModels = ProviderModels(
        agent = "agy",
        models = listOf(
            AgentModel(
                id = "gemini-pro-orchestrator",
                name = "Gemini Pro Orchestrator",
                orchestrator = OrchestratorSpec(defaultPlanner = "gemini-4-neon-high", defaultExecutor = "claude-4"),
            ),
            AgentModel(id = "gemini-4-neon", name = "Gemini 4 Neon", efforts = listOf("low", "high")),
            AgentModel(id = "claude-4", name = "Claude 4"),
        ),
    )

    @Test fun multiAccountAgyPurposeStateSwitchesCleanlyAndBlocksInvalidRoleOnSave() = runBlocking {
        val savedDrafts = mutableListOf<ModelConfigurationDraft>()
        val api = object : ModelConfiguration {
            override suspend fun catalog() = persona.core.contracts.api.ModelCatalog(listOf(orchPurpose), listOf(agyWrapper, claudeProvider))
            override suspend fun purpose(id: String) = ModelPurposeDetail(orchPurpose, listOf(agyWrapper, claudeProvider))
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft): ModelPurposeSave {
                savedDrafts += draft
                return ModelPurposeSave.Saved(
                    ModelPurposeDetail(
                        purpose.copy(override = ModelBinding(draft.provider, draft.model, draft.effort.ifEmpty { null }, draft.permissionMode.ifEmpty { null }, draft.orchestrator)),
                        listOf(agyWrapper, claudeProvider),
                    ),
                )
            }
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? =
                if (provider == "launcher.agy-work") agyModels else null
        }

        val model = ModelPurposeModel(api, "assistant")
        model.load()
        model.loadModels()
        assertFalse(model.state.value.isOrchestratorActive)

        // Switching to Orchestrator clears stale effort and exposes defaults
        model.edit(model.state.value.draftPickingModel("gemini-pro-orchestrator"))
        assertTrue(model.state.value.isOrchestratorActive)
        assertEquals("", model.state.value.draft.effort)
        assertEquals(
            OrchestratorConfig(planner = "gemini-4-neon-high", executor = "claude-4"),
            model.state.value.resolvedOrchestratorDefaults,
        )

        // Recursive role blocks save()
        model.edit(model.state.value.draft.copy(orchestrator = OrchestratorConfig(planner = "gemini-pro-orchestrator")))
        assertTrue(model.state.value.orchestratorProblem)
        assertNull(model.save())
        assertTrue(savedDrafts.isEmpty())

        // Valid role saves cleanly without stale effort
        model.edit(model.state.value.draft.copy(effort = "high", orchestrator = OrchestratorConfig(planner = "claude-4")))
        assertNotNull(model.save())
        assertEquals(1, savedDrafts.size)
        assertEquals("", savedDrafts.single().effort)
        assertEquals(OrchestratorConfig(planner = "claude-4"), savedDrafts.single().orchestrator)

        // Switching back to non-Orchestrator model clears orchestrator
        val nonOrchDraft = model.state.value.draftPickingModel("gemini-4-neon")
        assertNull(nonOrchDraft.orchestrator)
    }

    @Test fun profileProblemsAndInputHonorMultiAccountAgyAndSuppressEffort() {
        val draft = ModelProfileDraft(
            name = "Orch",
            purposes = mapOf(
                "assistant" to ModelProfilePurposeDraft(
                    included = true,
                    provider = "launcher.agy-work",
                    model = "gemini-pro-orchestrator",
                    effort = "high",
                    orchestrator = OrchestratorConfig(planner = "claude-4", executor = "gemini-pro-orchestrator-neon"),
                ),
                "kb" to ModelProfilePurposeDraft(
                    included = true,
                    provider = "launcher.claude",
                    model = "opus",
                    orchestrator = OrchestratorConfig(planner = "sonnet"),
                ),
            ),
            tiers = listOf(
                ModelProfileTierDraft(
                    key = "t1",
                    name = "orch",
                    launcher = "agy-work",
                    model = "gemini-pro-orchestrator",
                    effort = "high",
                    orchestrator = OrchestratorConfig(planner = "claude-4"),
                ),
            ),
        )
        val problems = profileDraftProblems(draft, listOf(agyWrapper, claudeProvider))
        // Purpose assistant effort not supported + recursive role; purpose kb non-agy; tier orch effort not supported.
        assertEquals(4, problems.size)

        val validDraft = ModelProfileDraft(
            name = "Orch",
            purposes = mapOf(
                "assistant" to ModelProfilePurposeDraft(
                    included = true,
                    provider = "launcher.agy-work",
                    model = "gemini-pro-orchestrator",
                    orchestrator = OrchestratorConfig(planner = "claude-4"),
                ),
            ),
            tiers = listOf(
                ModelProfileTierDraft(
                    key = "t1",
                    name = "orch",
                    launcher = "agy-work",
                    model = "gemini-pro-orchestrator",
                    orchestrator = OrchestratorConfig(executor = "gemini-4-neon-high"),
                ),
            ),
        )
        assertTrue(profileDraftProblems(validDraft, listOf(agyWrapper, claudeProvider)).isEmpty())
        val staleEffortDraft = ModelProfileDraft(
            name = "Orch",
            purposes = mapOf(
                "assistant" to validDraft.purposes.getValue("assistant").copy(effort = "high"),
            ),
            tiers = listOf(
                validDraft.tiers.single().copy(effort = "medium"),
            ),
        )
        val input = draftToProfileInput(staleEffortDraft, revision = 2)
        assertNull(input.purposes!!["assistant"]!!.effort)
        assertEquals(OrchestratorConfig(planner = "claude-4"), input.purposes!!["assistant"]!!.orchestrator)
        assertNull(input.tiers!!["orch"]!!.effort)
        assertEquals(OrchestratorConfig(executor = "gemini-4-neon-high"), input.tiers!!["orch"]!!.orchestrator)
    }

    @Test fun summariesSuppressEffortAndShowOrchestratorRolesAndClaudeEnumsFilterRecursiveModels() {
        val purpose = orchPurpose.copy(
            effective = ModelBinding(
                provider = "launcher.agy-work",
                model = "gemini-pro-orchestrator",
                effort = "high",
                orchestrator = OrchestratorConfig(planner = "gemini-4-neon-high", executor = "claude-4"),
            ),
            effectiveResolved = ResolvedBinding(
                provider = "launcher.agy-work",
                providerName = "Antigravity Work",
                model = "gemini-pro-orchestrator",
                effort = "high",
                orchestrator = OrchestratorConfig(planner = "gemini-4-neon-high", executor = "claude-4"),
            ),
        )
        val words = summaryWords(res, purpose, listOf(agyWrapper))
        assertTrue(words.any { "gemini-4-neon-high" in it && "claude-4" in it })
        assertFalse(words.any { "high" == it || it.contains("thinking", ignoreCase = true) })
        assertFalse(showsEffort(purpose, agyWrapper, isOrchestrator = true))

        val setting = ClaudeSetting(
            key = "orchestrator.planner",
            options = listOf("gemini-pro-orchestrator", "gemini-4-neon-high", "claude-4"),
        )
        assertEquals(listOf("gemini-4-neon-high", "claude-4"), setting.visibleEnumOptions())
    }
}
