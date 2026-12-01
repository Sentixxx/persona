import SwiftUI

/// Inline bubble editor replacing a user's bubble in place while editing (#18238).
/// Leaves the bottom composer draft untouched; Cancel sends zero requests.
struct InPlaceEditBubble: View {
    @Binding var text: String
    var quotes: [ContextRef]
    var confirmNotice: RewindEditConfirmNotice
    var turnsAfter: Int
    var backgroundTurnsAfter: Int
    var hasImages: Bool
    var branchChanged: Bool
    var submitting: Bool
    var error: String?
    var canSubmit: Bool
    var onCancel: () -> Void
    var onSubmit: () -> Void

    @FocusState private var focused: Bool

    private var noticeText: String {
        switch confirmNotice {
        case .assistantBaseline:
            if turnsAfter <= 0 {
                return String(localized: "Sending replaces this message (tasks, messages, or settings already issued won't be undone).")
            }
            if turnsAfter == 1 {
                return String(localized: "Sending replaces this message and folds 1 later turn into history (tasks, messages, or settings already issued won't be undone).")
            }
            return String(localized: "Sending replaces this message and folds \(turnsAfter) later turns into history (tasks, messages, or settings already issued won't be undone).")
        case .agentConversation:
            if turnsAfter <= 0 {
                return String(localized: "Sending replaces this message (code files on your computer won't be reverted).")
            }
            if turnsAfter == 1 {
                return String(localized: "Sending replaces this message and folds 1 later turn into history (code files on your computer won't be reverted).")
            }
            return String(localized: "Sending replaces this message and folds \(turnsAfter) later turns into history (code files on your computer won't be reverted).")
        }
    }

    private var backgroundNoticeText: String? {
        guard backgroundTurnsAfter > 0 else { return nil }
        if backgroundTurnsAfter == 1 {
            return String(localized: "Includes 1 collapsed background or relayed message.")
        }
        return String(localized: "Includes \(backgroundTurnsAfter) collapsed background or relayed messages.")
    }

    private var sendTitle: String {
        if submitting { return String(localized: "Updating…") }
        if branchChanged { return String(localized: "Confirm & send") }
        return String(localized: "Send")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.edit)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.accent)
                Text("Edit message")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
            }

            if !quotes.isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(Array(quotes.enumerated()), id: \.offset) { _, quote in
                        HStack(spacing: Theme.Space.xs) {
                            Capsule()
                                .fill(Theme.accent)
                                .frame(width: Theme.Size.bar)
                            Text(quote.text)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                        }
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.vertical, Theme.Space.xs)
                        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    }
                }
            }

            TextField(
                String(localized: "Edit message"),
                text: $text,
                axis: .vertical
            )
            .font(Theme.Font.body)
            .lineLimit(1...8)
            .focused($focused)
            .disabled(submitting)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                    .stroke(Theme.accent, lineWidth: Theme.Size.hairline)
            )
            .accessibilityIdentifier("chat.inlineEdit.field")

            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(noticeText)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)

                if let bg = backgroundNoticeText {
                    Text(bg)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }

                if hasImages {
                    Text("Images from this message will be kept.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }

                if branchChanged {
                    HStack(alignment: .top, spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.info)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.caution)
                        Text("This conversation updated while you were editing. Review your message and confirm again.")
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.cautionText)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .accessibilityIdentifier("chat.inlineEdit.branchChanged")
                }

                if let error, !error.isEmpty {
                    HStack(alignment: .top, spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                        Text(error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .accessibilityIdentifier("chat.inlineEdit.error")
                }
            }

            HStack(spacing: Theme.Space.s) {
                Spacer(minLength: Theme.Space.flush)
                Button(action: onCancel) {
                    Text("Cancel")
                        .font(Theme.Font.captionStrong)
                        .lineLimit(1)
                        .minimumScaleFactor(0.8)
                }
                .themedButton()
                .disabled(submitting)
                .accessibilityIdentifier("chat.inlineEdit.cancel")

                Button(action: onSubmit) {
                    HStack(spacing: Theme.Space.xs) {
                        if submitting {
                            ProgressView()
                                .controlSize(.small)
                        }
                        Text(sendTitle)
                            .font(Theme.Font.captionStrong)
                            .lineLimit(1)
                            .minimumScaleFactor(0.8)
                    }
                }
                .themedButton(prominent: true)
                .disabled(!canSubmit)
                .accessibilityIdentifier("chat.inlineEdit.send")
            }
        }
        .padding(Theme.Space.m)
        .background(Theme.card, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                .stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline)
        )
        .padding(.leading, Theme.Space.xl)
        .frame(maxWidth: .infinity, alignment: .trailing)
        .onAppear { focused = true }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.inlineEdit")
    }
}
