import SwiftUI
import PersonaWire

nonisolated struct OrchestratorRoleVariant: Equatable, Hashable, Sendable, Identifiable {
    var id: String
    var effort: String?
    var label: String
    var isDefault = false
}

nonisolated struct OrchestratorRoleFamily: Equatable, Hashable, Sendable, Identifiable {
    var baseId: String
    var name: String
    var variants: [OrchestratorRoleVariant]
    var id: String { baseId }
}

nonisolated enum OrchestratorRoleProblem: Equatable, Sendable {
    case invalid
    case recursive
}

nonisolated struct OrchestratorRoleValidation: Equatable, Sendable {
    var id: String
    var problem: OrchestratorRoleProblem? = nil
}

/// Pure helpers matching Web & Go rules for Antigravity Orchestrator sub-model selection.
nonisolated enum OrchestratorModelLogic {
    private static let modelPattern = try! NSRegularExpression(pattern: #"^gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$"#, options: [.caseInsensitive])
    private static let effortOrder = ["low", "medium", "high", "xhigh", "max"]
    private static let effortSuffixNamePattern = try! NSRegularExpression(pattern: #"\s*\((?:low|medium|high|xhigh|max)\)\s*$"#, options: [.caseInsensitive])

    static func isOrchestratorModelID(_ id: String?) -> Bool {
        let trimmed = id?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        guard !trimmed.isEmpty else { return false }
        let range = NSRange(trimmed.startIndex..<trimmed.endIndex, in: trimmed)
        return modelPattern.firstMatch(in: trimmed, range: range) != nil
    }

    static func isOrchestratorModelRow(_ row: AgentModel?) -> Bool {
        guard let row else { return false }
        return row.orchestrator != nil || isOrchestratorModelID(row.id)
    }

    static func resolveCandidate(_ models: [AgentModel], id: String?) -> AgentModel? {
        guard let target = clean(id) else { return nil }
        return models.first(where: { $0.id == target })
            ?? models.first(where: { ($0.aliases ?? []).contains(target) })
            ?? models.first(where: { $0.id.caseInsensitiveCompare(target) == .orderedSame })
    }

    static func roleFamilies(from models: [AgentModel]) -> [OrchestratorRoleFamily] {
        var order: [String] = []
        var byKey: [String: OrchestratorRoleFamily] = [:]

        func ensureFamily(baseId: String, name: String) -> String {
            let key = baseId.lowercased()
            if var existing = byKey[key] {
                if existing.name.isEmpty, !name.isEmpty {
                    existing.name = name
                    byKey[key] = existing
                }
                return key
            }
            order.append(key)
            byKey[key] = OrchestratorRoleFamily(baseId: baseId, name: name.isEmpty ? baseId : name, variants: [])
            return key
        }

        func appendVariant(key: String, variant: OrchestratorRoleVariant) {
            guard var family = byKey[key] else { return }
            if family.variants.contains(where: { $0.id.caseInsensitiveCompare(variant.id) == .orderedSame }) { return }
            family.variants.append(variant)
            byKey[key] = family
        }

        for m in models where !m.id.isEmpty && m.id != "default" && !isOrchestratorModelRow(m) {
            if let effortMap = m.effortModels, !effortMap.isEmpty {
                let rawName = m.name.isEmpty ? m.id : m.name
                let baseName = stripEffortSuffix(rawName)
                let key = ensureFamily(baseId: m.id, name: baseName)
                for (effort, targetId) in effortMap where !targetId.isEmpty && !isOrchestratorModelID(targetId) {
                    appendVariant(key: key, variant: OrchestratorRoleVariant(
                        id: targetId,
                        effort: effort,
                        label: SessionModes.effortLabel(effort) ?? effort,
                        isDefault: m.defaultEffort == effort
                    ))
                }
                if byKey[key]?.variants.isEmpty == true {
                    appendVariant(key: key, variant: OrchestratorRoleVariant(id: m.id, effort: nil, label: rawName, isDefault: true))
                }
                continue
            }

            let split = splitRoleVariant(m.id)
            let rawName = m.name.isEmpty ? m.id : m.name
            let baseName = split.effort != nil ? stripEffortSuffix(rawName) : rawName
            let key = ensureFamily(baseId: split.baseId, name: baseName)
            let label = split.effort.map { SessionModes.effortLabel($0) ?? $0 } ?? rawName
            appendVariant(key: key, variant: OrchestratorRoleVariant(
                id: m.id,
                effort: split.effort,
                label: label,
                isDefault: split.effort.map { $0 == "high" } ?? true
            ))
        }

        return order.compactMap { key in
            guard var family = byKey[key] else { return nil }
            family.variants.sort { effortSortIndex($0.effort) < effortSortIndex($1.effort) }
            return family
        }
    }

    static func selectedRole(families: [OrchestratorRoleFamily], id: String?) -> (family: OrchestratorRoleFamily?, variant: OrchestratorRoleVariant?, unlistedID: String?) {
        guard let target = clean(id) else { return (nil, nil, nil) }
        for family in families {
            if let variant = family.variants.first(where: { $0.id.caseInsensitiveCompare(target) == .orderedSame }) {
                return (family, variant, nil)
            }
        }
        return (nil, nil, target)
    }

    static func selectVariant(in family: OrchestratorRoleFamily, preferredEffort: String? = nil) -> String {
        if let preferred = clean(preferredEffort),
           let match = family.variants.first(where: { $0.effort?.caseInsensitiveCompare(preferred) == .orderedSame }) {
            return match.id
        }
        return family.variants.first(where: \.isDefault)?.id
            ?? family.variants.first(where: { $0.effort == "high" })?.id
            ?? family.variants.first(where: { $0.effort == "medium" })?.id
            ?? family.variants.first?.id
            ?? ""
    }

    static func resolveRoleDefaults(
        models: [AgentModel],
        selectedModel: String?,
        inherited: OrchestratorConfig? = nil,
        localDefault: OrchestratorConfig? = nil
    ) -> OrchestratorConfig? {
        let row = resolveCandidate(models, id: selectedModel)
        let planner = clean(inherited?.planner) ?? clean(localDefault?.planner) ?? clean(row?.orchestrator?.defaultPlanner)
        let executor = clean(inherited?.executor) ?? clean(localDefault?.executor) ?? clean(row?.orchestrator?.defaultExecutor)
        return OrchestratorConfig(planner: planner, executor: executor).normalized()
    }

    static func validateRoleModelID(_ raw: String?, models: [AgentModel]) -> OrchestratorRoleValidation {
        guard let trimmed = clean(raw) else { return OrchestratorRoleValidation(id: "") }
        let cleaned = ModelID.cleaned(trimmed)
        guard ModelID.isValid(cleaned) else {
            return OrchestratorRoleValidation(id: trimmed, problem: .invalid)
        }
        let row = resolveCandidate(models, id: cleaned)
        if isOrchestratorModelID(cleaned) || isOrchestratorModelRow(row) {
            return OrchestratorRoleValidation(id: cleaned, problem: .recursive)
        }
        return OrchestratorRoleValidation(id: cleaned)
    }

    static func validationProblems(for config: OrchestratorConfig?, selectedModel: String?, models: [AgentModel]) -> [String] {
        guard let norm = config?.normalized() else { return [] }
        if clean(selectedModel) != nil && !isOrchestratorModelID(selectedModel) {
            return [String(localized: "Planner and Executor roles require an Orchestrator model.")]
        }
        var out: [String] = []
        for roleValue in [norm.planner, norm.executor].compactMap({ $0 }) {
            switch validateRoleModelID(roleValue, models: models).problem {
            case .recursive:
                out.append(String(localized: "Planner and Executor cannot use an Orchestrator model."))
            case .invalid:
                out.append(String(localized: "Orchestrator role model ID is invalid."))
            case nil:
                break
            }
        }
        return out
    }

    static func roleDisplayName(_ id: String?, models: [AgentModel]) -> String {
        guard let target = clean(id) else { return "" }
        if let row = resolveCandidate(models, id: target) {
            return row.displayName
        }
        for family in roleFamilies(from: models) {
            if let v = family.variants.first(where: { $0.id.caseInsensitiveCompare(target) == .orderedSame }) {
                return v.effort != nil ? "\(family.name) (\(v.label))" : family.name
            }
        }
        return target
    }

    static func formatSummary(_ config: OrchestratorConfig?, models: [AgentModel] = []) -> String {
        guard let norm = config?.normalized() else { return "" }
        var parts: [String] = []
        if let p = norm.planner {
            parts.append("\(String(localized: "Planner [Orchestrator Short]")): \(roleDisplayName(p, models: models))")
        }
        if let e = norm.executor {
            parts.append("\(String(localized: "Executor [Orchestrator Short]")): \(roleDisplayName(e, models: models))")
        }
        return parts.joined(separator: " · ")
    }

    private static func splitRoleVariant(_ id: String) -> (baseId: String, effort: String?) {
        let lower = id.lowercased()
        for level in effortOrder {
            let suffix = "-\(level)"
            if lower.hasSuffix(suffix) && id.count > suffix.count {
                return (String(id.dropLast(suffix.count)), level)
            }
        }
        return (id, nil)
    }

    private static func stripEffortSuffix(_ name: String) -> String {
        let range = NSRange(name.startIndex..<name.endIndex, in: name)
        let cleaned = effortSuffixNamePattern.stringByReplacingMatches(in: name, range: range, withTemplate: "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        return cleaned.isEmpty ? name.trimmingCharacters(in: .whitespacesAndNewlines) : cleaned
    }

    private static func effortSortIndex(_ effort: String?) -> Int {
        guard let effort = effort?.lowercased() else { return -1 }
        return effortOrder.firstIndex(of: effort) ?? effortOrder.count
    }

    private static func clean(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}

/// Reusable Planner & Executor pickers for Antigravity Orchestrator models.
struct OrchestratorPickerSection: View {
    @Binding var value: OrchestratorConfig?
    var models: [AgentModel]
    var defaults: OrchestratorConfig? = nil
    var disabled = false
    var showHint = true
    var accessibilityPrefix = "orchestrator"

    var body: some View {
        let families = OrchestratorModelLogic.roleFamilies(from: models)
        OrchestratorRoleRow(
            title: String(localized: "Planner Model [Orchestrator]"),
            effortTitle: String(localized: "Planner Thinking Depth [Orchestrator]"),
            models: models,
            families: families,
            value: Binding(
                get: { value?.planner ?? "" },
                set: { next in updateRole(\.planner, to: next) }
            ),
            defaultID: defaults?.planner,
            disabled: disabled,
            accessibilityID: "\(accessibilityPrefix)-planner"
        )
        OrchestratorRoleRow(
            title: String(localized: "Executor Model [Orchestrator]"),
            effortTitle: String(localized: "Executor Thinking Depth [Orchestrator]"),
            models: models,
            families: families,
            value: Binding(
                get: { value?.executor ?? "" },
                set: { next in updateRole(\.executor, to: next) }
            ),
            defaultID: defaults?.executor,
            disabled: disabled,
            accessibilityID: "\(accessibilityPrefix)-executor"
        )
        if showHint {
            Text("Choose which models handle planning and execution for this Orchestrator model. Selecting a model with multiple reasoning variants lets you pick its thinking depth.")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private func updateRole(_ keyPath: WritableKeyPath<OrchestratorConfig, String?>, to raw: String) {
        var next = value ?? OrchestratorConfig()
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        next[keyPath: keyPath] = trimmed.isEmpty ? nil : trimmed
        value = next.normalized()
    }
}

private struct OrchestratorRoleRow: View {
    var title: String
    var effortTitle: String
    var models: [AgentModel]
    var families: [OrchestratorRoleFamily]
    @Binding var value: String
    var defaultID: String?
    var disabled: Bool
    var accessibilityID: String

    var body: some View {
        let selected = OrchestratorModelLogic.selectedRole(families: families, id: value)
        let defaultSelection = OrchestratorModelLogic.selectedRole(families: families, id: defaultID)
        let defaultSummary = defaultID.map { OrchestratorModelLogic.roleDisplayName($0, models: models) } ?? ""
        let followLabel = defaultSummary.isEmpty
            ? String(localized: "Follow default [Model Profiles]")
            : String(localized: "Follow default (\(defaultSummary))")

        if families.isEmpty {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(title).font(Theme.Font.caption).foregroundStyle(.secondary)
                TextField(followLabel, text: $value)
                    .font(Theme.Font.body.monospaced())
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .disabled(disabled)
                    .accessibilityIdentifier("\(accessibilityID)-input")
                let check = OrchestratorModelLogic.validateRoleModelID(value, models: models)
                if let problem = check.problem {
                    Label(
                        problem == .recursive
                            ? String(localized: "Planner and Executor cannot use an Orchestrator model.")
                            : String(localized: "Orchestrator role model ID is invalid."),
                        systemImage: Theme.Icon.error
                    )
                    .font(Theme.Font.label)
                    .foregroundStyle(Theme.danger)
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
        } else {
            let familySelection = Binding<String>(
                get: {
                    if let family = selected.family { return family.baseId }
                    if let unlisted = selected.unlistedID { return "__custom__:\(unlisted)" }
                    return ""
                },
                set: { picked in
                    if picked.isEmpty {
                        value = ""
                    } else if picked.hasPrefix("__custom__:") {
                        value = String(picked.dropFirst("__custom__:".count))
                    } else if let nextFamily = families.first(where: { $0.baseId == picked }) {
                        value = OrchestratorModelLogic.selectVariant(
                            in: nextFamily,
                            preferredEffort: selected.variant?.effort ?? defaultSelection.variant?.effort
                        )
                    }
                }
            )
            Picker(title, selection: familySelection) {
                Text(followLabel).tag("")
                if let unlisted = selected.unlistedID {
                    Text("\(unlisted) (current) [Model Configuration View ebda83]").tag("__custom__:\(unlisted)")
                }
                ForEach(families) { family in
                    Text(family.name).tag(family.baseId)
                }
            }
            .lineLimit(1)
            .disabled(disabled)
            .accessibilityIdentifier("\(accessibilityID)-model")

            let activeFamily = selected.family ?? (selected.unlistedID == nil ? defaultSelection.family : nil)
            if let activeFamily, activeFamily.variants.count > 1 {
                let defaultVariantLabel = defaultSelection.variant?.label
                let followEffortLabel = defaultVariantLabel.map { String(localized: "Follow default (\($0))") }
                    ?? String(localized: "Follow default [Model Profiles]")
                let canFollowEffort = selected.family == nil || (defaultSelection.family?.baseId == activeFamily.baseId)
                let effortSelection = Binding<String>(
                    get: {
                        guard selected.family != nil else { return "" }
                        return selected.variant?.effort ?? selected.variant?.id ?? ""
                    },
                    set: { picked in
                        if picked.isEmpty {
                            if selected.family == nil || defaultSelection.family?.baseId == activeFamily.baseId {
                                value = ""
                            } else {
                                value = OrchestratorModelLogic.selectVariant(in: activeFamily)
                            }
                        } else if let match = activeFamily.variants.first(where: { ($0.effort ?? $0.id) == picked }) {
                            value = match.id
                        }
                    }
                )
                Picker(effortTitle, selection: effortSelection) {
                    if canFollowEffort {
                        Text(followEffortLabel).tag("")
                    }
                    ForEach(activeFamily.variants) { variant in
                        Text(variant.label).tag(variant.effort ?? variant.id)
                    }
                }
                .lineLimit(1)
                .disabled(disabled)
                .accessibilityIdentifier("\(accessibilityID)-effort")
            }
        }
    }
}
