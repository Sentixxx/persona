package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.material3.minimumInteractiveComponentSize
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import persona.core.designsystem.AppStyle
import persona.core.designsystem.InterfaceContent
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSpinner
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.stableAlpha
import persona.core.domain.rewind.BranchBanner
import persona.core.domain.rewind.BranchSwitcher
import persona.core.domain.rewind.TailDisclosure

/**
 * Quiet version switcher pill (`‹ 2/2 ›`) placed under an edited user bubble (#18238).
 * Keeps secondary ink + hairline border tokens across Glass, Brief, and Board, with accessible prev/next controls.
 */
@Composable
internal fun BranchVersionPill(
    switcher: BranchSwitcher,
    loading: Boolean,
    onPrev: () -> Unit,
    onNext: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val style = PersonaTheme.style
    val shape = when (style) {
        AppStyle.Board -> PersonaTheme.shapes.controlShape
        AppStyle.Glass, AppStyle.Brief -> CircleShape
    }
    val fill = when (style) {
        AppStyle.Glass -> palette.surface
        AppStyle.Brief -> palette.statusSurface
        AppStyle.Board -> palette.surface
    }
    val versionDescription = stringResource(
        R.string.chat_branch_version_a11y,
        switcher.currentIndex,
        switcher.total,
    )
    val prevLabel = stringResource(R.string.chat_branch_prev)
    val nextLabel = stringResource(R.string.chat_branch_next)
    InterfaceContent {
        Row(
            modifier = modifier
                .clip(shape)
                .background(fill)
                .border(Tokens.Size.hairline, palette.line, shape)
                .padding(horizontal = Tokens.Space.xs)
                .testTag("branch-switcher-${switcher.groupId}"),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            BranchStepButton(
                icon = PersonaIcons.back,
                label = prevLabel,
                enabled = switcher.canPrev && !loading,
                tag = "branch-prev-${switcher.groupId}",
                onClick = onPrev,
            )
            if (loading) {
                JSpinner(Modifier.size(Tokens.Size.markXS), color = palette.ink3)
            } else {
                Text(
                    text = "${switcher.currentIndex}/${switcher.total}",
                    style = PersonaTheme.type.micro,
                    color = palette.ink2,
                    maxLines = 1,
                    softWrap = false,
                    modifier = Modifier
                        .semantics { contentDescription = versionDescription }
                        .testTag("branch-count-${switcher.groupId}"),
                )
            }
            BranchStepButton(
                icon = PersonaIcons.forward,
                label = nextLabel,
                enabled = switcher.canNext && !loading,
                tag = "branch-next-${switcher.groupId}",
                onClick = onNext,
            )
        }
    }
}

@Composable
private fun BranchStepButton(
    icon: persona.core.designsystem.icons.PhIcon,
    label: String,
    enabled: Boolean,
    tag: String,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    Box(
        modifier = Modifier
            .size(width = Tokens.Space.Standard.xxl, height = Tokens.Space.Standard.xxl)
            .minimumInteractiveComponentSize()
            .clip(CircleShape)
            .clickable(
                enabled = enabled,
                role = Role.Button,
                onClickLabel = label,
                onClick = onClick,
            )
            .semantics { contentDescription = label }
            .testTag(tag),
        contentAlignment = Alignment.Center,
    ) {
        JIcon(
            icon = icon,
            contentDescription = null,
            modifier = Modifier.stableAlpha(if (enabled) 1f else 0.35f),
            size = Tokens.Size.markXS,
            tint = palette.ink2,
            decorative = true,
        )
    }
}

/**
 * Calm read-only status bar shown above the transcript while viewing a historical branch (or loading/error state).
 */
@Composable
internal fun HistoryBranchBanner(
    banner: BranchBanner?,
    loading: Boolean,
    error: String?,
    onReturnToCurrent: () -> Unit,
    onRetry: () -> Unit,
    modifier: Modifier = Modifier,
) {
    if (banner == null && !loading && error == null) return
    val palette = PersonaTheme.palette
    val style = PersonaTheme.style
    val shape = when (style) {
        AppStyle.Glass -> RoundedCornerShape(Tokens.Radius.Standard.card)
        AppStyle.Brief -> PersonaTheme.shapes.cardShape
        AppStyle.Board -> PersonaTheme.shapes.controlShape
    }
    val fill = when (style) {
        AppStyle.Glass -> palette.surface
        AppStyle.Brief -> palette.statusSurface
        AppStyle.Board -> palette.surface
    }
    InterfaceContent {
        Column(
            modifier = modifier
                .fillMaxWidth()
                .clip(shape)
                .background(fill)
                .border(Tokens.Size.line, if (error != null) palette.danger.dot else palette.line, shape)
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
                .testTag("branch-history-banner"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                if (loading) {
                    JSpinner(Modifier.size(Tokens.Size.markS), color = palette.ink2)
                } else {
                    JIcon(
                        icon = PersonaIcons.recent,
                        contentDescription = null,
                        size = Tokens.Size.markS,
                        tint = if (error != null) palette.danger.text else palette.ink2,
                        decorative = true,
                    )
                }
                Text(
                    text = when {
                        error != null -> error
                        loading -> stringResource(R.string.chat_branch_loading)
                        banner != null -> stringResource(
                            R.string.chat_branch_banner_viewing,
                            banner.versionIndex,
                            banner.total,
                        )
                        else -> ""
                    },
                    style = PersonaTheme.type.callout,
                    color = if (error != null) palette.danger.text else palette.ink,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                if (error != null) {
                    JButton(
                        text = stringResource(R.string.chat_branch_retry),
                        onClick = onRetry,
                        modifier = Modifier.testTag("branch-load-retry"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                    )
                } else if (banner != null) {
                    JButton(
                        text = stringResource(
                            R.string.chat_branch_return_current,
                            banner.returnVersionIndex,
                            banner.total,
                        ),
                        onClick = onReturnToCurrent,
                        modifier = Modifier.testTag("branch-return-current"),
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                    )
                }
            }
        }
    }
}

/**
 * Replaces the bottom composer while viewing a read-only historical branch (#18238).
 */
@Composable
internal fun HistoryReadOnlyComposerBar(
    banner: BranchBanner,
    onReturnToCurrent: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val style = PersonaTheme.style
    val shape = when (style) {
        AppStyle.Glass -> RoundedCornerShape(Tokens.Radius.Standard.card)
        AppStyle.Brief -> PersonaTheme.shapes.cardShape
        AppStyle.Board -> PersonaTheme.shapes.controlShape
    }
    val fill = when (style) {
        AppStyle.Glass -> palette.surface
        AppStyle.Brief -> palette.statusSurface
        AppStyle.Board -> palette.surface
    }
    InterfaceContent {
        Row(
            modifier = modifier
                .fillMaxWidth()
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
                .clip(shape)
                .background(fill)
                .border(Tokens.Size.line, palette.line, shape)
                .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
                .testTag("branch-readonly-composer"),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                text = stringResource(R.string.chat_branch_composer_locked),
                style = PersonaTheme.type.callout,
                color = palette.ink2,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            JButton(
                text = stringResource(
                    R.string.chat_branch_return_current,
                    banner.returnVersionIndex,
                    banner.total,
                ),
                onClick = onReturnToCurrent,
                modifier = Modifier.testTag("branch-composer-return"),
                kind = JButtonKind.Primary,
                size = JButtonSize.Small,
            )
        }
    }
}

/**
 * Quiet bottom disclosure row shown after a pure "Rewind to here" with no replacement message yet (#18238).
 */
@Composable
internal fun RewoundTailDisclosureRow(
    disclosure: TailDisclosure,
    loading: Boolean,
    onOpen: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val style = PersonaTheme.style
    val shape = when (style) {
        AppStyle.Board -> PersonaTheme.shapes.controlShape
        AppStyle.Glass, AppStyle.Brief -> CircleShape
    }
    val fill = when (style) {
        AppStyle.Glass -> palette.surface
        AppStyle.Brief -> palette.statusSurface
        AppStyle.Board -> palette.surface
    }
    val label = pluralStringResource(R.plurals.chat_branch_tail_disclosure, disclosure.count, disclosure.count)
    val viewLabel = stringResource(R.string.chat_branch_tail_view)
    InterfaceContent {
        Box(
            modifier = modifier.fillMaxWidth().padding(vertical = Tokens.Space.xs),
            contentAlignment = Alignment.Center,
        ) {
            Row(
                modifier = Modifier
                    .heightIn(min = Tokens.MinTouch.android)
                    .clip(shape)
                    .background(fill)
                    .border(Tokens.Size.hairline, palette.line, shape)
                    .clickable(enabled = !loading, role = Role.Button, onClickLabel = viewLabel, onClick = onOpen)
                    .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)
                    .testTag("branch-tail-disclosure"),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (loading) {
                    JSpinner(Modifier.size(Tokens.Size.markXS), color = palette.ink2)
                } else {
                    JIcon(
                        icon = PersonaIcons.recent,
                        contentDescription = null,
                        size = Tokens.Size.markXS,
                        tint = palette.ink2,
                        decorative = true,
                    )
                }
                Text(
                    text = label,
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                    maxLines = 1,
                    softWrap = false,
                )
                Spacer(Modifier.width(Tokens.Space.xs))
                Text(
                    text = viewLabel,
                    style = PersonaTheme.type.labelSmall,
                    color = palette.accent,
                    maxLines = 1,
                    softWrap = false,
                )
                JIcon(
                    icon = PersonaIcons.disclosure,
                    contentDescription = null,
                    size = Tokens.Size.markXS,
                    tint = palette.accent,
                    decorative = true,
                )
            }
        }
    }
}
