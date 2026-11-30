package persona.core.contracts

import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.LocalCLIDefault
import persona.core.contracts.api.ModelBinding
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelProfileSaveInput
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.OrchestratorConfig
import persona.core.contracts.api.PickerTier

class OrchestratorContractTest {
    @Test fun orchestratorConfigNormalizesAndOmitsEmptyValues() {
        assertTrue(OrchestratorConfig().isEmpty)
        assertTrue(OrchestratorConfig(planner = "  ", executor = "").isEmpty)
        assertNull(OrchestratorConfig(planner = "  ", executor = null).normalized())

        val normalized = OrchestratorConfig(planner = " claude-4 ", executor = "  ").normalized()
        assertEquals(OrchestratorConfig(planner = "claude-4", executor = null), normalized)
        val obj = normalized!!.toJson()
        assertEquals("claude-4", obj["planner"]?.jsonPrimitive?.content)
        assertFalse("executor" in obj)
    }

    @Test fun modelConfigurationDraftPatchOmitsUnsetAndSendsNullOnlyWhenClearingExisting() {
        val basePurpose = ModelPurpose(
            id = "assistant",
            kind = "launcher",
            revision = 7,
            fields = listOf("provider", "model", "effort", "orchestrator"),
        )
        val unsetDraft = ModelConfigurationDraft(provider = "launcher.agy", model = "gemini-pro-orchestrator")
        val unsetPatch = unsetDraft.patch(basePurpose)
        assertFalse("orchestrator" in unsetPatch)

        val setPatch = unsetDraft.copy(
            orchestrator = OrchestratorConfig(planner = " gemini-4-neon-high ", executor = "gemini-4-neon-medium"),
        ).patch(basePurpose)
        val orchObj = setPatch["orchestrator"]!!.jsonObject
        assertEquals("gemini-4-neon-high", orchObj["planner"]?.jsonPrimitive?.content)
        assertEquals("gemini-4-neon-medium", orchObj["executor"]?.jsonPrimitive?.content)

        val withExistingOverride = basePurpose.copy(
            override = ModelBinding(
                provider = "launcher.agy",
                model = "gemini-pro-orchestrator",
                orchestrator = OrchestratorConfig(planner = "gemini-4-neon-high"),
            ),
        )
        val clearedPatch = ModelConfigurationDraft(
            provider = "launcher.agy",
            model = "gemini-pro-orchestrator",
            orchestrator = null,
        ).patch(withExistingOverride)
        assertEquals(JsonNull, clearedPatch["orchestrator"])

        val restoreWithExisting = ModelConfigurationDraft.Restore.patch(withExistingOverride)
        assertEquals(JsonNull, restoreWithExisting["orchestrator"])
        val restoreWithoutExisting = ModelConfigurationDraft.Restore.patch(basePurpose)
        assertFalse("orchestrator" in restoreWithoutExisting)
    }

    @Test fun modelConfigurationDraftPatchEmitsOrchestratorWithStandardHubFieldsAndSkipsReadOnly() {
        val hubLauncherPurpose = ModelPurpose(
            id = "assistant",
            kind = "launcher",
            revision = 9,
            override = ModelBinding(provider = "launcher.agy", model = "gemini-pro-orchestrator"),
            fields = listOf("provider", "model", "effort", "permission_mode"),
        )
        val freshPatch = ModelConfigurationDraft(
            provider = "launcher.agy",
            model = "gemini-pro-orchestrator",
            orchestrator = OrchestratorConfig(planner = " gemini-4-neon-high ", executor = "claude-4"),
        ).patch(hubLauncherPurpose)
        val orchObj = freshPatch["orchestrator"]!!.jsonObject
        assertEquals("gemini-4-neon-high", orchObj["planner"]?.jsonPrimitive?.content)
        assertEquals("claude-4", orchObj["executor"]?.jsonPrimitive?.content)

        val readOnlyPurpose = hubLauncherPurpose.copy(fields = emptyList())
        val readOnlyPatch = ModelConfigurationDraft(
            provider = "launcher.agy",
            model = "gemini-pro-orchestrator",
            orchestrator = OrchestratorConfig(planner = "gemini-4-neon-high"),
        ).patch(readOnlyPurpose)
        assertFalse("orchestrator" in readOnlyPatch)
    }

    @Test fun profileAndStartRequestOmitNullOrchestratorOnWire() {
        val tierEmpty = ModelProfileTier(launcher = "agy", model = "gemini-pro-orchestrator", orchestrator = OrchestratorConfig())
        assertFalse("orchestrator" in tierEmpty.toJson())

        val tierSet = ModelProfileTier(
            launcher = "agy",
            model = "gemini-pro-orchestrator",
            orchestrator = OrchestratorConfig(planner = "gemini-4-neon-high"),
        )
        val saveInput = ModelProfileSaveInput(
            revision = 1,
            name = "Orch",
            purposes = mapOf(
                "assistant" to ModelBinding(
                    provider = "launcher.agy",
                    model = "gemini-pro-orchestrator",
                    orchestrator = OrchestratorConfig(executor = "gemini-4-neon-medium"),
                ),
            ),
            tiers = mapOf("orch" to tierSet),
        ).toJson()
        assertEquals(
            "gemini-4-neon-medium",
            saveInput["purposes"]!!.jsonObject["assistant"]!!.jsonObject["orchestrator"]!!.jsonObject["executor"]?.jsonPrimitive?.content,
        )
        assertEquals(
            "gemini-4-neon-high",
            saveInput["tiers"]!!.jsonObject["orch"]!!.jsonObject["orchestrator"]!!.jsonObject["planner"]?.jsonPrimitive?.content,
        )

        val omittedReq = JsonCodec.parseToJsonElement(
            JsonCodec.encodeToString(AgentStartRequest(machineId = "m1", cwd = "/code", launcher = "agy")),
        ).jsonObject
        assertFalse("orchestrator" in omittedReq)

        val withOrchReq = JsonCodec.parseToJsonElement(
            JsonCodec.encodeToString(
                AgentStartRequest(
                    machineId = "m1",
                    cwd = "/code",
                    launcher = "agy",
                    model = "gemini-pro-orchestrator",
                    orchestrator = OrchestratorConfig(planner = "gemini-4-neon-high"),
                ),
            ),
        ).jsonObject
        assertEquals("gemini-4-neon-high", withOrchReq["orchestrator"]!!.jsonObject["planner"]?.jsonPrimitive?.content)
    }

    @Test fun decodesEffortModelsLocalDefaultAndTierOrchestratorFields() {
        val model = JsonCodec.decodeFromString<AgentModel>(
            """{"id":"gemini-4-neon","name":"Gemini 4","effort_models":{"high":"gemini-4-neon-high"},"orchestrator":{"default_planner":"claude-4","default_executor":"gpt-5"}}""",
        )
        assertEquals(mapOf("high" to "gemini-4-neon-high"), model.effortModels)
        assertEquals("claude-4", model.orchestrator?.defaultPlanner)
        assertEquals("gpt-5", model.orchestrator?.defaultExecutor)

        val localDefault = JsonCodec.decodeFromString<LocalCLIDefault>(
            """{"model":"gemini-pro-orchestrator","orchestrator":{"planner":"gemini-4-neon-high"}}""",
        )
        assertEquals("gemini-4-neon-high", localDefault.orchestrator?.planner)

        val tier = JsonCodec.decodeFromString<PickerTier>(
            """{"name":"orch","launcher":"agy","model":"gemini-pro-orchestrator","orchestrator":{"executor":"gemini-4-neon-medium"}}""",
        )
        assertEquals("gemini-4-neon-medium", tier.orchestrator?.executor)
    }
}
