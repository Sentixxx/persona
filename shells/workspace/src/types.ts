export type Tone = "neutral" | "good" | "warn" | "bad" | "info";

export type Action =
  | { kind: "open_route"; route: string }
  | { kind: "open_session"; session_id: string }
  | { kind: "open_web"; url: string }
  | { kind: "open_sheet"; source: string }
  | { kind: "http"; method?: string; url: string; body?: unknown; confirm?: string; destructive?: boolean; refresh?: string[]; inputs?: ActionInput[] };

/** A value the user supplies before an action runs (capbridge `inputs`). */
export interface ActionInput { key: string; label: string; type: "text" | "picker"; source?: string }

export interface TrailingAction { label: string; action: Action; tone?: Tone }
export interface Option { value: string; label: string; source?: string }

export type Item =
  | { type: "statGrid"; stats: { label: string; value: string; tone?: Tone }[] }
  | { type: "progress"; label?: string; value: number; max?: number; tone?: Tone }
  | { type: "row"; title: string; subtitle?: string; badge?: string; tone?: Tone; action?: Action; trailing_actions?: TrailingAction[] }
  | { type: "metric"; label: string; value: string; delta?: string; tone?: Tone }
  | { type: "markdown"; text: string }
  | { type: "breadcrumb"; parts: { label: string; action?: Action }[] }
  | { type: "fileTree"; nodes: FileNode[] }
  | { type: "diff"; text: string }
  | { type: "button"; label: string; action: Action; tone?: Tone }
  | { type: "empty"; title: string; subtitle?: string }
  | { type: "disclosureList"; nodes: DisclosureNode[] }
  | { type: "sheet"; title?: string; sections: Section[] }
  | { type: "picker"; key: string; label: string; value?: string; options: Option[]; action?: Action; value_key?: string }
  | { type: "toggle"; key: string; label: string; value: boolean; action?: Action; value_key?: string; disabled?: boolean }
  | { type: "filterChips"; key: string; value?: string; options: Option[] }
  | { type: "form"; title?: string; fields: { key: string; label: string; placeholder?: string }[]; submit: { label: string; action: Action } };

export interface FileNode { path: string; status?: string }
export interface DisclosureNode {
  key: string; parent_id?: string; title: string; subtitle?: string; status?: string; badge?: string;
  expandable?: boolean; default_expanded?: boolean; action?: Action; trailing_actions?: TrailingAction[];
}
export interface Section { key: string; title?: string; items: Item[] }
export interface BlockView {
  version: number; title: string; subtitle?: string; sections: Section[];
  /** Choice lists published by a block for action pickers, keyed by the block's `options` primitive key. */
  options?: Record<string, Option[]>;
}

export interface BlockRef { id: string; title?: string; source: string; topics?: string[]; enabled?: boolean }
export interface TabRef { id: string; title: string; route: string; icon?: string; enabled?: boolean }
export interface RouteDef { title?: string; blocks: BlockRef[] }
export interface Manifest { version?: number; revision?: number; default_tab?: string; tabs: TabRef[]; routes: Record<string, RouteDef> }
export interface Layout {
  tabs: Record<string, boolean>;               // tab id -> visible
  blocks: Record<string, { id: string; enabled: boolean }[]>; // route -> ordered blocks
}
