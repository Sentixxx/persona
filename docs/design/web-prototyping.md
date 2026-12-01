# Screenshot-first Web prototyping

Audience: contributors changing an existing Web screen for everyday Assistant users or specialist Agents users.
The purpose is to make a small product change while preserving the real screen's components and density.
Use the root [DESIGN.md](../../DESIGN.md) as the maintained Web component reference, alongside
[PRINCIPLES.md](PRINCIPLES.md) and [DESIGN_SYSTEM.md](DESIGN_SYSTEM.md). A prototype is a proposal, not implementation
or evidence that a behavior works.

## 1. Capture the real baseline

Before asking a design tool to draw anything, open the actual screen in a browser. Capture the target route and
relevant open states: selected detail, decision expanded, dialog, loading, failure and disabled controls as applicable.
Include the surrounding navigation so the tool cannot invent a different shell. Capture light and dark at 1280px
and 390px widths with a recorded height. Read the screenshots, not just the browser script's exit code.

Record the source commit or deployed asset identity, environment, route, date, viewport, locale, text size, tone,
accent and surface style. State whether data is real, sanitized or synthetic. A real application rendered with mocked
API responses proves the appearance of those assets under those fixtures; it does not prove live server behavior.
Do not use a login screen, error boundary or missing-data placeholder as a successful reference of the intended screen.
Keep account data, private links and credentials out of screenshots sent to external tools. Never read hub credentials
to make a reference capture. Use a dedicated browser context with approved fixtures when needed.

## 2. Prepare the design-system copy

Read the component's current source before using it. Update DESIGN.md in the same PR when the Web grammar changes.
Keep one long-lived Persona Web Stitch project and design-system asset, with a dated screenshot reference collection.
Import DESIGN.md and the baseline screenshots into that project. Record the design-system asset ID, the project URL,
the source commit and screenshot-to-screen IDs in the review report. Do not silently keep a per-feature temporary palette.

Stitch stores screenshot references as project screens alongside its design-system asset. Do not claim that screenshots
are embedded in an asset when the tool only attached them to the project. Verify the imported designMd and light/dark
values by reading them back; a token parser may regenerate or flatten colors. If it does, correct the copy or mark it
unusable. Upload success alone does not prove fidelity or that a generator read the reference. Both the DESIGN.md import and a generative
design-system edit can rewrite palettes or drop grouped tokens and component recipes. If that happens, use the
supported design-system create operation with the complete file in theme.designMd, then read it back and compare
the full document before applying it. Keep the rewritten import as an unaccepted experiment, not the canonical copy.

Example CLI operations (use an approved, authenticated account; consult the installed CLI's help for its version):

```sh
stitch upload design /path/to/persona/DESIGN.md --project <project-id>
stitch upload screen /path/to/baseline.png --project <project-id> --title "Task detail / light / 390"
stitch edit screen <reference-screen-id> --project <project-id> --prompt "Make only the annotated change; preserve the reference components and layout, using the canonical DESIGN.md supplied as context."
```

Keep generated caches and upload metadata outside the worktree. Follow the account owner's explicit authorization when completing service onboarding.
If upload or reference editing is unavailable, report that boundary; a text-only generation is not a screenshot-based edit.

Check the installed CLI's dispatch semantics. In Stitch CLI 0.13.0, the `--design-system` flag selects theme
application and ignores an accompanying edit prompt. It is not a way to attach context to a content edit. Submit the
content edit separately with `--prompt`, carrying the canonical component rules in its context, and inspect the
returned source/result screen IDs. A theme-application result or blank HTML does not prove the requested edit ran.

## 3. Make a bounded change in Stitch

Start from the imported reference screen. State one change, what stays in place, and the exact component variants from
DESIGN.md. Example: add one small read-only Tag beside the task title using the existing neutral or attention mapping;
keep Button primary at 32px/500 and the existing list structure. Include the source paths and relevant component rules
in the request. Do not ask the tool to redesign the page or improve the overall style.

Use only catalogued components. If a new component is necessary, label it **Proposed new component**, explain why
existing ones cannot serve the audience, list its states and accessibility behavior, and seek design acceptance before
implementing it. Update DESIGN.md and the product design contract in the implementation PR. A new visual style uses
the product's style mechanism; it does not replace the existing default.

Keep the untouched generated image/HTML, prompt, tool response and any later revision. Never replace an inaccurate
Stitch output with a locally reconstructed page and call that a successful Stitch result. Check shell geometry, buttons,
labels, list separators, cards, inputs and overlays against the reference. Record discrepancies; retry a bounded edit
or mark the prototype unaccepted. An attachment or a design-system ID does not guarantee model compliance.

If a raster-only reference makes the tool redraw existing components, add a paired self-contained HTML/CSS capture
of the real rendered page. Preserve current field values, inline its actual images and font assets, and verify the
standalone capture against the real screenshot at the same viewport before upload. Ask for a minimal edit to that
existing markup; do not rebuild a lookalike locally or retouch generated styling to manufacture a fidelity pass.

## 4. Implement the accepted prototype

Annotate each prototype region with its existing source component and variant before coding. Use those components
and current tokens; do not recreate the appearance with unrelated CSS. Preserve behavior and localization, keyboard
access, focus, recoverable drafts, immediate local feedback and server authority. Screenshots alone cannot verify them.
Record prototype revisions if implementation reveals a necessary change; do not quietly implement a different design.

## 5. Compare implementation before acceptance

Capture the implementation under the same fixture, route, open state, locale, preferences and viewport as the accepted
prototype. Place the reference, accepted prototype and implementation side by side with captions. Also inspect full-size
images: a thumbnail contact sheet can hide type weight, duplicated metadata and thin borders. Do not stretch a phone
capture to a desktop width or compare different task states without explaining the difference.

Use a discrepancy ledger in the PR or its review artifact:

| Region | Prototype component / variant | Implementation source | Observed difference | Resolution / accepted reason | Evidence |
| --- | --- | --- | --- | --- | --- |
| Task action | Button secondary, size sm | Source path and symbol | Measured height or weight difference | Fix and recapture, or name the accepted reason | Before/after images |
| Criterion provenance | One checker/time line | Source path and symbol | Checker shown twice | Remove duplication and recapture | Full-size comparison |

Check at least button size/weight, label mapping, separator list versus card boundaries, nesting, repeated provenance,
spacing, radius, icon vocabulary, long text, phone overflow and both color schemes. Each difference is fixed and
recaptured or explicitly explained and accepted; unresolved differences block visual acceptance. The reviewer can
reject a generated prototype that cannot match the existing grammar.

Run affected-area verification and the UI change self-check in DESIGN_SYSTEM.md. Put screenshots in PR evidence,
never in repository commits or screenshot-only branches. For a large UI change, obtain the human screenshot review
required by the design contract. Only then submit implementation for acceptance. Keep visual, behavior, deployment
and live-data evidence separate; list missing or inapplicable evidence honestly.

## Maintenance handoff

The PR links its issue, source baseline, Stitch project/design-system asset, screenshot manifest, accepted screen revision,
component annotations, comparison and discrepancy ledger. Maintain DESIGN.md with source changes, refresh affected
references, and re-read the imported design-system copy. Do not make the external asset the only durable record of a rule.
