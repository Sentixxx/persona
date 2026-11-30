package persona.core.domain.models

import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.LocalCLIDefault
import persona.core.contracts.api.OrchestratorConfig

/** Variant option belonging to an [OrchestratorRoleFamily]. */
data class OrchestratorRoleVariant(
    val id: String,
    val effort: String? = null,
    val label: String,
    val isDefault: Boolean = false,
)

/** Logical model family grouping effort-suffixed role candidates. */
data class OrchestratorRoleFamily(
    val baseId: String,
    val name: String,
    val variants: List<OrchestratorRoleVariant>,
)

enum class OrchestratorRoleProblem {
    Invalid,
    Recursive,
}

data class OrchestratorRoleValidation(
    val id: String,
    val problem: OrchestratorRoleProblem? = null,
)

/**
 * Pure domain helpers mirroring Go/Web/Apple rules for Antigravity Orchestrator
 * Planner & Executor sub-model selection.
 */
object OrchestratorModelLogic {
    private val orchestratorModelRegex = Regex(
        "^gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$",
        RegexOption.IGNORE_CASE,
    )
    private val roleEffortOrder = listOf("low", "medium", "high", "xhigh", "max")
    private val effortSuffixNameRegex = Regex(
        "\\s*\\((?:low|medium|high|xhigh|max)\\)\\s*$",
        RegexOption.IGNORE_CASE,
    )

    fun isOrchestratorModelId(id: String?): Boolean {
        val trimmed = id?.trim().orEmpty()
        return trimmed.isNotEmpty() && orchestratorModelRegex.matches(trimmed)
    }

    fun isOrchestratorModelRow(row: AgentModel?): Boolean =
        row != null && (row.orchestrator != null || isOrchestratorModelId(row.id))

    fun normalize(config: OrchestratorConfig?): OrchestratorConfig? = config?.normalized()

    fun equal(a: OrchestratorConfig?, b: OrchestratorConfig?): Boolean = a?.normalized() == b?.normalized()

    fun resolveCandidate(models: List<AgentModel>, id: String?): AgentModel? {
        val target = id?.trim().orEmpty()
        if (target.isEmpty()) return null
        return models.firstOrNull { it.id == target }
            ?: models.firstOrNull { target in it.aliases }
            ?: models.firstOrNull { it.id.equals(target, ignoreCase = true) }
    }

    private fun splitRoleVariant(id: String): Pair<String, String?> {
        val lower = id.lowercase()
        for (level in roleEffortOrder) {
            val suffix = "-$level"
            if (lower.endsWith(suffix) && id.length > suffix.length) {
                return id.dropLast(suffix.length) to level
            }
        }
        return id to null
    }

    private fun stripEffortNameSuffix(name: String): String =
        name.replace(effortSuffixNameRegex, "").trim()

    fun roleFamilies(models: List<AgentModel>): List<OrchestratorRoleFamily> {
        val order = mutableListOf<String>()
        val byKey = LinkedHashMap<String, Pair<String, String>>()
        val variantsByKey = LinkedHashMap<String, MutableList<OrchestratorRoleVariant>>()

        fun ensureFamily(baseId: String, name: String): String {
            val key = baseId.lowercase()
            val cleanName = stripEffortNameSuffix(name).ifEmpty { baseId }
            val existing = byKey[key]
            if (existing != null) {
                if (existing.second.isEmpty() && cleanName.isNotEmpty()) {
                    byKey[key] = existing.first to cleanName
                }
                return key
            }
            order.add(key)
            byKey[key] = baseId to cleanName
            variantsByKey[key] = mutableListOf()
            return key
        }

        for (row in models) {
            if (row.id.isBlank() || row.id == "default" || isOrchestratorModelRow(row)) continue
            val effortModels = row.effortModels.orEmpty()
            if (effortModels.isNotEmpty()) {
                val baseId = row.id
                val key = ensureFamily(baseId, row.label)
                val list = variantsByKey.getValue(key)
                for ((level, targetId) in effortModels) {
                    val cleanTarget = targetId.trim()
                    if (cleanTarget.isEmpty() || isOrchestratorModelId(cleanTarget)) continue
                    val isDefault = !row.defaultEffort.isNullOrBlank() && row.defaultEffort == level
                    if (list.none { it.id.equals(cleanTarget, ignoreCase = true) }) {
                        list.add(
                            OrchestratorRoleVariant(
                                id = cleanTarget,
                                effort = level,
                                label = level,
                                isDefault = isDefault,
                            ),
                        )
                    }
                }
                if (list.isEmpty()) {
                    list.add(
                        OrchestratorRoleVariant(
                            id = row.id,
                            effort = null,
                            label = row.label,
                            isDefault = true,
                        ),
                    )
                }
                continue
            }
            val (baseId, effort) = splitRoleVariant(row.id)
            val key = ensureFamily(baseId, if (effort != null) row.label else row.label)
            val list = variantsByKey.getValue(key)
            if (list.none { it.id.equals(row.id, ignoreCase = true) }) {
                list.add(
                    OrchestratorRoleVariant(
                        id = row.id,
                        effort = effort,
                        label = effort ?: row.label,
                        isDefault = if (effort != null) effort == "high" else true,
                    ),
                )
            }
        }

        fun effortRank(effort: String?): Int {
            if (effort == null) return -1
            val idx = roleEffortOrder.indexOf(effort.lowercase())
            return if (idx >= 0) idx else roleEffortOrder.size
        }

        return order.mapNotNull { key ->
            val (baseId, name) = byKey[key] ?: return@mapNotNull null
            val rawVariants = variantsByKey[key].orEmpty()
            val sorted = rawVariants.sortedWith { a, b ->
                val cmp = effortRank(a.effort).compareTo(effortRank(b.effort))
                if (cmp != 0) cmp else a.id.compareTo(b.id)
            }
            OrchestratorRoleFamily(baseId = baseId, name = name, variants = sorted)
        }.filter { it.variants.isNotEmpty() }
    }

    fun selectedFamily(families: List<OrchestratorRoleFamily>, id: String?): Pair<OrchestratorRoleFamily?, String?> {
        val clean = id?.trim().orEmpty()
        if (clean.isEmpty()) return null to null
        val lower = clean.lowercase()
        for (family in families) {
            val match = family.variants.firstOrNull { it.id.lowercase() == lower }
            if (match != null) return family to match.id
            if (family.baseId.lowercase() == lower) {
                return family to defaultVariantId(family)
            }
        }
        return null to null
    }

    fun defaultVariantId(family: OrchestratorRoleFamily): String {
        return family.variants.firstOrNull { it.isDefault }?.id
            ?: family.variants.firstOrNull { it.effort == "high" }?.id
            ?: family.variants.firstOrNull { it.effort == "medium" }?.id
            ?: family.variants.firstOrNull()?.id
            ?: ""
    }

    fun roleDisplayName(id: String?, models: List<AgentModel>): String {
        val clean = id?.trim().orEmpty()
        if (clean.isEmpty()) return ""
        val lower = clean.lowercase()
        for (family in roleFamilies(models)) {
            val match = family.variants.firstOrNull { it.id.lowercase() == lower }
            if (match != null) {
                return if (!match.effort.isNullOrBlank() && family.variants.size > 1) {
                    "${family.name} (${match.effort})"
                } else {
                    family.name
                }
            }
            if (family.baseId.lowercase() == lower) return family.name
        }
        return resolveCandidate(models, clean)?.label ?: clean
    }

    fun resolveRoleDefaults(
        modelId: String?,
        models: List<AgentModel>,
        inherited: OrchestratorConfig? = null,
        localDefault: LocalCLIDefault? = null,
    ): OrchestratorConfig? {
        val row = resolveCandidate(models, modelId)
        val planner = inherited?.planner?.trim()?.takeIf(String::isNotEmpty)
            ?: localDefault?.orchestrator?.planner?.trim()?.takeIf(String::isNotEmpty)
            ?: row?.orchestrator?.defaultPlanner?.trim()?.takeIf(String::isNotEmpty)
        val executor = inherited?.executor?.trim()?.takeIf(String::isNotEmpty)
            ?: localDefault?.orchestrator?.executor?.trim()?.takeIf(String::isNotEmpty)
            ?: row?.orchestrator?.defaultExecutor?.trim()?.takeIf(String::isNotEmpty)
        return normalize(OrchestratorConfig(planner = planner, executor = executor))
    }

    fun validateRole(raw: String, models: List<AgentModel> = emptyList()): OrchestratorRoleValidation {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return OrchestratorRoleValidation(id = "")
        val valid = ModelPanel.typedModelId(trimmed)
            ?: return OrchestratorRoleValidation(id = trimmed, problem = OrchestratorRoleProblem.Invalid)
        val row = resolveCandidate(models, valid)
        if (isOrchestratorModelId(valid) || isOrchestratorModelRow(row)) {
            return OrchestratorRoleValidation(id = valid, problem = OrchestratorRoleProblem.Recursive)
        }
        return OrchestratorRoleValidation(id = valid)
    }

    fun hasProblems(config: OrchestratorConfig?, models: List<AgentModel> = emptyList()): Boolean {
        val p = config?.planner?.let { validateRole(it, models).problem != null } == true
        val e = config?.executor?.let { validateRole(it, models).problem != null } == true
        return p || e
    }

    fun formatSummary(
        config: OrchestratorConfig?,
        models: List<AgentModel>,
        plannerLabel: String,
        executorLabel: String,
    ): String {
        val norm = normalize(config) ?: return ""
        val parts = mutableListOf<String>()
        norm.planner?.let { parts.add("$plannerLabel: ${roleDisplayName(it, models)}") }
        norm.executor?.let { parts.add("$executorLabel: ${roleDisplayName(it, models)}") }
        return parts.joinToString(" · ")
    }
}
