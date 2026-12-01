import { useId, useState } from "react";
import { t } from "../../i18n";
import { Collapse } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ViewSections } from "../extensions/ViewBody";
import type { ExtensionSectionsProps } from "../settings/ExtensionView";

const ADVANCED_SECTIONS = new Set(["map"]);
const SETUP_SECTIONS = new Set(["args", "kind"]);

/** Keeps subscription setup's engineering mappings available without putting them in the everyday path. */
export function SubscriptionSections(props: ExtensionSectionsProps) {
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const panelId = useId();
  const { view } = props;
  const advanced = view.sections.filter((section) => ADVANCED_SECTIONS.has(section.key ?? ""));
  const setup = view.sections.some((section) => SETUP_SECTIONS.has(section.key ?? ""));
  if (!setup) return <ViewSections {...props} />;
  const notice = (
    <p data-initial-sync-scope="subscription" className="mx-1 rounded-control bg-inset px-3 py-2.5 text-meta leading-relaxed text-ink-2 shadow-hairline">
      {t("external-sources.initial_sync_subscription")}
    </p>
  );
  if (!advanced.length) return <>{notice}<ViewSections {...props} /></>;
  const configured = advanced.some((section) => section.items.some((item) =>
    item.type === "field" && item.name && (props.values[item.name] ?? item.value),
  ));
  return (
    <>
      {notice}
      {view.sections.map((section, index) => {
        const key = section.key ?? index;
        const sectionView = { ...view, sections: [section] };
        if (!ADVANCED_SECTIONS.has(section.key ?? "")) return <ViewSections key={key} {...props} view={sectionView} />;
        return (
          <div key={key} data-advanced-settings="mapping">
            <div className="rounded-card bg-inset shadow-hairline">
              <button type="button" onClick={() => setAdvancedOpen((open) => !open)} aria-expanded={advancedOpen} aria-controls={panelId} className="touch-hit flex w-full items-center gap-2 px-3 py-2.5 text-left text-tree-row font-medium text-ink-2 hover:text-ink">
                <Icon name="chevron" size={10} stroke={2.4} className="transition-transform duration-150" style={{ transform: advancedOpen ? "none" : "rotate(-90deg)" }} />
                <span className="whitespace-nowrap">{t("external-sources.advanced")}</span>
                {configured && <span className="truncate text-submeta font-normal text-ink-3">{t("external-sources.advanced_configured")}</span>}
              </button>
              <div id={panelId}>
                <Collapse open={advancedOpen} lazy>
                  <div className="flex flex-col gap-3 px-3 pt-1 pb-3"><ViewSections {...props} view={sectionView} /></div>
                </Collapse>
              </div>
            </div>
          </div>
        );
      })}
    </>
  );
}
