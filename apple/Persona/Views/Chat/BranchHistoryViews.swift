import SwiftUI

/// Quiet `‹ 2/2 ›` version switcher pill anchored under an edited user bubble (#18238).
struct BranchSwitcherPill: View, Equatable {
    var state: BranchSwitcherState
    var onPrevious: () -> Void
    var onNext: () -> Void

    nonisolated static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.state == rhs.state
    }

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            Button(action: onPrevious) {
                ThemedIcon(Theme.Icon.back)
                    .font(Theme.Font.label)
                    .foregroundStyle(state.canPrev ? HierarchicalShapeStyle.secondary : .quaternary)
                    .padding(.horizontal, Theme.Space.xs)
                    .padding(.vertical, Theme.Space.xxs)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .disabled(!state.canPrev)
            .accessibilityLabel(String(localized: "Previous version"))
            .accessibilityIdentifier("chat.branchSwitcher.prev")

            Text("\(state.currentIndex)/\(state.total)")
                .font(Theme.Font.label)
                .monospacedDigit()
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .accessibilityLabel(String(localized: "Edited, version \(state.currentIndex) of \(state.total)"))

            Button(action: onNext) {
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.label)
                    .foregroundStyle(state.canNext ? HierarchicalShapeStyle.secondary : .quaternary)
                    .padding(.horizontal, Theme.Space.xs)
                    .padding(.vertical, Theme.Space.xxs)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .disabled(!state.canNext)
            .accessibilityLabel(String(localized: "Next version"))
            .accessibilityIdentifier("chat.branchSwitcher.next")
        }
        .padding(.horizontal, Theme.Space.xs)
        .padding(.vertical, Theme.Space.xxs)
        .background(Theme.Fill.well, in: Capsule())
        .overlay(Capsule().stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.branchSwitcher")
    }
}

/// Calm read-only banner shown above the chat while viewing a historical version (#18238).
struct HistoryBranchBanner: View {
    var banner: BranchBannerState?
    var loading: Bool
    var error: String?
    var partial: Bool
    var archivedNotice: String?
    var onRetry: () -> Void
    var onReturn: () -> Void

    private var titleText: String {
        if loading { return String(localized: "Loading previous version…") }
        if let banner {
            return String(localized: "Viewing version \(banner.versionIndex)/\(banner.total) · Read-only")
        }
        return String(localized: "Viewing historical version · Read-only")
    }

    private var returnTitle: String {
        if let banner {
            return String(localized: "Return to current (\(banner.returnVersionIndex)/\(banner.total))")
        }
        return String(localized: "Return to current")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.s) {
                if loading {
                    ProgressView()
                        .controlSize(.small)
                } else {
                    ThemedIcon(Theme.Icon.recent)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                }

                Text(titleText)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.85)

                Spacer(minLength: Theme.Space.xs)

                Button(action: onReturn) {
                    Text(returnTitle)
                        .font(Theme.Font.captionStrong)
                        .lineLimit(1)
                        .minimumScaleFactor(0.8)
                }
                .themedButton()
                .accessibilityIdentifier("chat.historyBanner.return")
            }

            if let archivedNotice, !archivedNotice.isEmpty {
                Text(archivedNotice)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if partial {
                Text("Some older entries were omitted.")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }

            if let error, !error.isEmpty {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.error)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                    Text(String(localized: "Couldn't load previous version: \(error)"))
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.danger)
                        .lineLimit(2)
                    Spacer(minLength: Theme.Space.xs)
                    Button(action: onRetry) {
                        Text("Retry")
                            .font(Theme.Font.labelStrong)
                            .lineLimit(1)
                            .minimumScaleFactor(0.8)
                    }
                    .themedButton()
                    .accessibilityIdentifier("chat.historyBanner.retry")
                }
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .padding(.horizontal, Theme.Space.m)
        .padding(.top, Theme.Space.xs)
        .accessibilityIdentifier("chat.historyBanner")
    }
}

/// Replaces the bottom composer while viewing a read-only historical branch (#18238),
/// matching `SubagentFooter` styling and leaving the user's real composer draft untouched.
struct HistoryReadOnlyComposer: View {
    var onReturn: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.recent)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(Theme.accent)
            Text("Return to the current version to keep chatting")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .lineLimit(2)
            Spacer(minLength: Theme.Space.sm)
            Button(action: onReturn) {
                Label("Return to current", systemImage: Theme.Icon.undo)
                    .font(Theme.Font.captionStrong)
                    .lineLimit(1)
                    .minimumScaleFactor(0.8)
            }
            .themedButton()
            .accessibilityIdentifier("chat.historyFooter.return")
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .accessibilityIdentifier("chat.historyFooter")
    }
}

/// Quiet clickable disclosure row shown at the bottom of the active conversation after a pure rewind (#18238).
struct RewoundTailRow: View {
    var count: Int
    var onOpen: () -> Void

    private var label: String {
        if count == 1 {
            return String(localized: "1 rewound history · View")
        }
        return String(localized: "\(count) rewound histories · View")
    }

    var body: some View {
        Button(action: onOpen) {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.recent)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                Text(label)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.85)
                ThemedIcon(Theme.Icon.disclosure)
                    .font(Theme.Font.label)
                    .foregroundStyle(.tertiary)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: Capsule())
            .overlay(Capsule().stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline))
            .frame(minHeight: Theme.Size.tapTarget)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .frame(maxWidth: .infinity, alignment: .center)
        .accessibilityIdentifier("chat.rewoundTailRow")
    }
}
