import { t } from "../../i18n";
import { ago } from "../../lib/format";
import type { Item } from "../../lib/types";
import { cx, Dialog } from "../../ui/atoms";
import { Markdown } from "../../ui/Markdown";

export function RecapDrawer({ items, open, onClose }: { items: Item[]; open: boolean; onClose: () => void }) {
  return (
    <Dialog open={open} onClose={onClose} title={items.length > 1 ? t("chat-lines.recap_title_many", { count: items.length }) : t("chat-lines.recap")} width={600}>
      <div className="flex max-h-[65vh] flex-col gap-4 overflow-y-auto pr-1" data-scroll-box>
        {[...items].reverse().map((item, index) => (
          <section key={item.id} className={cx("flex flex-col gap-2", index > 0 && "border-t border-line pt-4")}>
            {item.ts && (
              <span className="text-[11.5px] text-ink-3">
                {t(index === 0 && items.length > 1 ? "chat-lines.recap_newest_written" : "chat-lines.recap_written", { ago: ago(item.ts) })}
              </span>
            )}
            <Markdown text={item.text ?? ""} lineBreaks />
          </section>
        ))}
      </div>
    </Dialog>
  );
}
