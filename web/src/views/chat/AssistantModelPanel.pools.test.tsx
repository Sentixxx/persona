// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { AssistantChat, AssistantSetup } from "../../lib/assistant-models";
import type { ConversationSwitchRequest } from "../../lib/conversation-switch";
import type { ExecutionCatalog } from "../../lib/execution";
import type { ExecutionPoolView } from "../../lib/execution-pools";
import type { AssistantLaunchers, ModelList } from "../../lib/session-models";
import type { ModelPick, Session } from "../../lib/types";
import type { ModelPanelProps } from "../../ui/model-panel/ModelPanel";
import type { AssistantModelPanelProps } from "./AssistantModelPanel";

const mocks = vi.hoisted(() => ({
  panelProps: null as ModelPanelProps | null,
  toast: vi.fn(),
  useStore: vi.fn(),
  getSession: vi.fn(),
  upsertSession: vi.fn(),
  refreshAssistant: vi.fn(),
  useChosenManager: vi.fn(),
  useModelLists: vi.fn(),
  assistantLaunchers: vi.fn(),
  modelList: vi.fn(),
  readModels: vi.fn(),
  forgetModel: vi.fn(),
  usePanelQuotas: vi.fn(),
  assistantSetup: vi.fn(),
  pickLauncher: vi.fn(),
  pickModel: vi.fn(),
  pickEffort: vi.fn(),
  pickServiceTier: vi.fn(),
  dropConversationPick: vi.fn(),
  conversationSwitchState: vi.fn(),
  prepareConversationSwitch: vi.fn(),
  submitConversationSwitch: vi.fn(),
  setServiceTier: vi.fn(),
}));

vi.mock("../../ui/model-panel/ModelPanel", () => ({
  ModelPanel: (props: ModelPanelProps) => {
    mocks.panelProps = props;
    return <div data-testid="mock-legacy-model-panel">{props.header}{props.banner}</div>;
  },
}));
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/atoms")>()),
  toast: (...args: unknown[]) => mocks.toast(...args),
}));
vi.mock("../../lib/store", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/store")>()),
  useStore: (selector: (s: unknown) => unknown) => mocks.useStore(selector),
  getSession: (...args: unknown[]) => mocks.getSession(...args),
  upsertSession: (...args: unknown[]) => mocks.upsertSession(...args),
  refreshAssistant: (...args: unknown[]) => mocks.refreshAssistant(...args),
}));
vi.mock("../../lib/manager-choice", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/manager-choice")>()),
  useChosenManager: () => mocks.useChosenManager(),
}));
vi.mock("../../lib/session-models", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/session-models")>()),
  useModelLists: () => mocks.useModelLists(),
  assistantLaunchers: (...args: unknown[]) => mocks.assistantLaunchers(...args),
  modelList: (...args: unknown[]) => mocks.modelList(...args),
  readModels: (...args: unknown[]) => mocks.readModels(...args),
  forgetModel: (...args: unknown[]) => mocks.forgetModel(...args),
}));
vi.mock("../../lib/panel-quotas", () => ({
  usePanelQuotas: (...args: unknown[]) => mocks.usePanelQuotas(...args),
}));
vi.mock("../../lib/assistant-models", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/assistant-models")>()),
  assistantSetup: (...args: unknown[]) => mocks.assistantSetup(...args),
}));
vi.mock("../../lib/assistant-chat", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/assistant-chat")>()),
  pickLauncher: (...args: unknown[]) => mocks.pickLauncher(...args),
  pickModel: (...args: unknown[]) => mocks.pickModel(...args),
  pickEffort: (...args: unknown[]) => mocks.pickEffort(...args),
  pickServiceTier: (...args: unknown[]) => mocks.pickServiceTier(...args),
}));
vi.mock("../../lib/assistant-pick", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/assistant-pick")>()),
  dropConversationPick: (...args: unknown[]) => mocks.dropConversationPick(...args),
}));
vi.mock("../../lib/conversation-switch", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/conversation-switch")>()),
  conversationSwitchState: (...args: unknown[]) => mocks.conversationSwitchState(...args),
  prepareConversationSwitch: (...args: unknown[]) => mocks.prepareConversationSwitch(...args),
  submitConversationSwitch: (...args: unknown[]) => mocks.submitConversationSwitch(...args),
}));
vi.mock("./SessionDialogs", () => ({
  setServiceTier: (...args: unknown[]) => mocks.setServiceTier(...args),
}));

const { AssistantModelPanel } = await import("./AssistantModelPanel");
const { clearStagedConversationSwitch, stagedConversationSwitch } = await import("../../lib/conversation-switch");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const catalog: ExecutionCatalog = {
  machines: [],
  runtimes: [
    { runtime: "claude", efforts: ["low", "high"] },
    { runtime: "agy", efforts: ["medium", "high", "xhigh"] },
  ],
  channels: [
    {
      name: "magpie",
      kind: "managed",
      models: [
        { canonical: "auto/claude-opus-5-5", name: "Claude Opus 5.5", efforts: ["low", "high"] },
        { canonical: "auto/claude-sonnet-5-5", name: "Claude Sonnet 5.5", efforts: ["low", "high"] },
      ],
    },
    {
      name: "native:agy",
      kind: "native",
      models: [
        { canonical: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)" },
        { canonical: "gemini-4-neon-high", name: "Gemini 4 Neon (High)" },
        { canonical: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)" },
      ],
    },
  ],
  aliases: [
    { launcher: "magpie", spec: { runtime: "claude", channel: "magpie" } },
    { launcher: "agy", spec: { runtime: "agy", channel: "native:agy" } },
  ],
};

const pools: ExecutionPoolView[] = [
  {
    id: "claude-api",
    name: "Claude API",
    kind: "node",
    ready_machines: ["local"],
    active_tasks: 0,
    available_slots: 4,
    candidates: [
      { launcher: "magpie", spec: { runtime: "claude", channel: "magpie", model: "auto/claude-opus-5-5", effort: "high" } },
      { launcher: "magpie", spec: { runtime: "claude", channel: "magpie", model: "auto/claude-sonnet-5-5", effort: "high" } },
    ],
  },
  {
    id: "neon",
    name: "neon",
    kind: "node",
    ready_machines: ["local"],
    active_tasks: 0,
    available_slots: 4,
    candidates: [
      { launcher: "agy", spec: { runtime: "agy", channel: "native:agy", model: "gemini-4-neon-medium", effort: "medium" } },
    ],
  },
];

const launchersInfo: AssistantLaunchers = {
  launchers: [
    { name: "magpie", source: "zshrc", agent: "claude", display_name: "Magpie" },
    { name: "agy", source: "builtin", agent: "agy", agent_type: "agy" },
  ],
  def: { provider: "magpie", model: "auto/claude-opus-5-5", effort: "high" },
  unavailable: [],
};

const lists: Record<string, ModelList> = {
  magpie: { list: { agent: "claude", models: [{ id: "auto/claude-opus-5-5", name: "Opus 5.5", efforts: ["low", "high"] }] } },
  agy: { list: { agent: "agy", models: [{ id: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)" }] } },
};
const getModelList = (provider: string): ModelList => lists[provider] ?? {};

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    machine_id: "local",
    session_id: "conv-main",
    title: "Assistant",
    cwd: "/workspace",
    status: "idle",
    state: "idle",
    assistant: true,
    agent: "claude",
    launcher: "magpie",
    model: "auto/claude-opus-5-5",
    effort: "high",
    ...overrides,
  };
}

function makeChat(session: Session): AssistantChat {
  return {
    session,
    isMain: true,
    followsDefault: true,
    kept: true,
    config: session.launcher,
  };
}

function makeSetup(session: Session): AssistantSetup {
  return {
    provider: session.launcher ?? "magpie",
    model: session.model ?? "",
    effort: session.effort ?? "",
    source: "default",
  };
}

let anchor: HTMLButtonElement;
let container: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  vi.clearAllMocks();
  mocks.panelProps = null;
  mocks.useStore.mockImplementation((sel: (s: unknown) => unknown) =>
    sel({ features: ["assistant_segments", "typed_models"] }),
  );
  mocks.useChosenManager.mockReturnValue("local");
  mocks.useModelLists.mockReturnValue(0);
  mocks.usePanelQuotas.mockReturnValue({});

  anchor = document.createElement("button");
  document.body.appendChild(anchor);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => { root.unmount(); });
  container.remove();
  anchor.remove();
});

async function flush() {
  for (let i = 0; i < 4; i++) {
    await act(async () => { await Promise.resolve(); });
  }
}

describe("AssistantModelPanel pool-first flow", () => {
  it("renders pool-first model picker, handles same-engine pick, cross-engine switch confirmation, and advanced toggle", async () => {
    const session = makeSession();
    const onKeepPick = vi.fn(async (_s: Session, _pick: ModelPick) => true);
    const onPrepareSwitch = vi.fn(async (s: Session, pick: ModelPick): Promise<ConversationSwitchRequest> => ({
      operation_id: "op-1",
      expected_epoch: 1,
      source_machine_id: s.machine_id,
      machine_id: s.machine_id,
      launcher: pick.launcher,
      model: pick.model,
      effort: pick.effort,
      channel: pick.channel,
      runtime: pick.runtime,
    }));
    const onSubmitSwitch = vi.fn(async (_s: Session, _req: ConversationSwitchRequest) => undefined);
    const onRefreshAssistant = vi.fn();
    const onClose = vi.fn();

    const props: AssistantModelPanelProps = {
      chat: makeChat(session),
      mid: "local",
      anchor,
      onClose,
      canSwitch: true,
      typed: true,
      startServiceTier: false,
      supervisionRequired: false,
      execution: catalog,
      pools,
      launchersInfo,
      getModelList,
      setup: makeSetup(session),
      quotas: {},
      getLatestSession: () => session,
      onKeepPick,
      onPrepareSwitch,
      onSubmitSwitch,
      onRefreshAssistant,
    };

    await act(async () => { root.render(<AssistantModelPanel {...props} />); });
    await flush();

    // Pool-first panel renders in two-column layout because claude-api has >1 model.
    const panelEl = document.body.querySelector('[data-testid="pool-model-panel"]');
    expect(panelEl).toBeTruthy();
    expect(panelEl?.getAttribute("data-layout")).toBe("two-column");
    expect(document.body.querySelector('[data-testid="mock-legacy-model-panel"]')).toBeNull();
    expect(document.body.querySelector('[data-testid="pool-option-claude-api"]')).toBeTruthy();
    expect(document.body.querySelector('[data-testid="pool-option-neon"]')).toBeTruthy();

    // Isolated thinking effort bar belongs strictly to the active conversation's model (claude-api).
    const effortSection = document.body.querySelector('[data-testid="pool-effort-section"]');
    expect(effortSection).toBeTruthy();
    expect(effortSection?.querySelector('[data-testid="pool-effort-claude-api-high"]')).toBeTruthy();

    // Picking a same-engine model inside claude-api calls onKeepPick directly.
    const sonnetBtn = document.body.querySelector('[data-testid="pool-model-claude-api-auto/claude-sonnet-5-5"]') as HTMLButtonElement;
    expect(sonnetBtn).toBeTruthy();
    await act(async () => { sonnetBtn.click(); });
    await flush();
    expect(onKeepPick).toHaveBeenCalledWith(
      session,
      expect.objectContaining({ launcher: "magpie", model: "auto/claude-sonnet-5-5", effort: "high" }),
    );
    expect(onClose).toHaveBeenCalledTimes(1);

    // Selecting cross-engine pool (neon) in the left column only previews it (no premature switch),
    // and keeps the bottom thinking effort bar strictly bound to the active claude-api model.
    const selectNeonBtn = document.body.querySelector('[data-testid="pool-option-neon"]') as HTMLButtonElement;
    expect(selectNeonBtn).toBeTruthy();
    await act(async () => { selectNeonBtn.click(); });
    await flush();
    expect(onPrepareSwitch).not.toHaveBeenCalled();
    expect(document.body.querySelector('[data-testid="pool-effort-claude-api-high"]')).toBeTruthy();

    // Picking the model inside neon opens confirmation dialog and triggers prepare + submit switch.
    const neonBtn = document.body.querySelector('[data-testid="pool-model-neon-gemini-4-neon"]') as HTMLButtonElement;
    expect(neonBtn).toBeTruthy();
    await act(async () => { neonBtn.click(); });
    await flush();

    const confirmBtn = Array.from(
      document.body.querySelectorAll('[role="dialog"]:not([data-testid="pool-model-panel"]) button'),
    ).find(
      (b) => b.textContent?.includes("切换") || b.textContent?.includes("Switch"),
    ) as HTMLButtonElement | undefined;
    expect(confirmBtn).toBeTruthy();
    await act(async () => { confirmBtn!.click(); });
    await flush();
    expect(onPrepareSwitch).toHaveBeenCalledWith(
      session,
      expect.objectContaining({
        launcher: "agy",
        model: "gemini-4-neon-medium",
        effort: "medium",
      }),
    );
    expect(onSubmitSwitch).toHaveBeenCalledWith(
      session,
      expect.objectContaining({
        operation_id: "op-1",
        launcher: "agy",
        model: "gemini-4-neon-medium",
      }),
    );

    // Toggling "高级：底层连接" renders legacy ModelPanel; clicking back returns to pool-first picker.
    const advBtn = document.body.querySelector('[data-testid="pool-panel-advanced-toggle"]') as HTMLButtonElement;
    await act(async () => { advBtn.click(); });
    await flush();
    expect(document.body.querySelector('[data-testid="mock-legacy-model-panel"]')).toBeTruthy();
    const backBtn = document.body.querySelector('[data-testid="pool-panel-back-to-pools"]') as HTMLButtonElement;
    expect(backBtn).toBeTruthy();
    await act(async () => { backBtn.click(); });
    await flush();
    expect(document.body.querySelector('[data-testid="pool-model-panel"]')).toBeTruthy();
  });

  it("switches concrete Antigravity variant when changing thinking effort inside the active pool", async () => {
    const onKeepPick = vi.fn(async (_s: Session, _pick: ModelPick) => true);
    const agySession = makeSession({
      agent: "agy",
      launcher: "agy",
      model: "gemini-4-neon-medium",
      effort: "medium",
    });

    await act(async () => {
      root.render(
        <AssistantModelPanel
          chat={makeChat(agySession)}
          mid="local"
          anchor={anchor}
          onClose={vi.fn()}
          canSwitch={true}
          typed={true}
          startServiceTier={false}
          supervisionRequired={false}
          execution={catalog}
          pools={pools}
          launchersInfo={launchersInfo}
          getModelList={getModelList}
          setup={makeSetup(agySession)}
          quotas={{}}
          getLatestSession={() => agySession}
          onKeepPick={onKeepPick}
        />,
      );
    });
    await flush();

    const xhighBtn = document.body.querySelector('[data-testid="pool-effort-neon-xhigh"]') as HTMLButtonElement;
    expect(xhighBtn).toBeTruthy();
    // Concrete Antigravity effort variants do not show a redundant "auto" button.
    expect(document.body.querySelector('[data-testid="pool-effort-neon-auto"]')).toBeNull();
    await act(async () => { xhighBtn.click(); });
    await flush();
    expect(onKeepPick).toHaveBeenCalledWith(
      agySession,
      expect.objectContaining({ launcher: "agy", model: "gemini-4-neon-xhigh", effort: "xhigh" }),
    );
  });

  it("collapses to single-column layout when every pool has only one model", async () => {
    const singleModelPools: ExecutionPoolView[] = [
      {
        id: "claude-api",
        name: "Claude API",
        kind: "node",
        ready_machines: ["local"],
        active_tasks: 0,
        available_slots: 4,
        candidates: [
          { launcher: "magpie", spec: { runtime: "claude", channel: "magpie", model: "auto/claude-opus-5-5", effort: "high" } },
        ],
      },
      {
        id: "neon",
        name: "neon",
        kind: "node",
        ready_machines: ["local"],
        active_tasks: 0,
        available_slots: 4,
        candidates: [
          { launcher: "agy", spec: { runtime: "agy", channel: "native:agy", model: "gemini-4-neon-medium", effort: "medium" } },
        ],
      },
    ];
    const session = makeSession();

    await act(async () => {
      root.render(
        <AssistantModelPanel
          chat={makeChat(session)}
          mid="local"
          anchor={anchor}
          onClose={vi.fn()}
          canSwitch={true}
          typed={true}
          startServiceTier={false}
          supervisionRequired={false}
          execution={catalog}
          pools={singleModelPools}
          launchersInfo={launchersInfo}
          getModelList={getModelList}
          setup={makeSetup(session)}
          quotas={{}}
          getLatestSession={() => session}
          onKeepPick={vi.fn(async () => true)}
        />,
      );
    });
    await flush();

    const panelEl = document.body.querySelector('[data-testid="pool-model-panel"]');
    expect(panelEl).toBeTruthy();
    expect(panelEl?.getAttribute("data-layout")).toBe("single-column");
    expect(document.body.querySelector('[data-testid="pool-model-neon-gemini-4-neon"]')).toBeTruthy();
    expect(document.body.querySelector('[data-testid="pool-effort-section"]')).toBeTruthy();
  });

  it("stages cross-engine pool selection without migrating until a prompt is sent", async () => {
    const session = makeSession();
    clearStagedConversationSwitch(session);
    const onClose = vi.fn();

    await act(async () => {
      root.render(
        <AssistantModelPanel
          chat={makeChat(session)}
          mid="local"
          anchor={anchor}
          onClose={onClose}
          canSwitch={true}
          typed={true}
          startServiceTier={false}
          supervisionRequired={false}
          execution={catalog}
          pools={pools}
          launchersInfo={launchersInfo}
          getModelList={getModelList}
          setup={makeSetup(session)}
          quotas={{}}
          getLatestSession={() => session}
          onKeepPick={vi.fn(async () => true)}
        />,
      );
    });
    await flush();

    // Select neon in left column and click its model -> stages switch without calling prepare/submit.
    const selectNeonBtn = document.body.querySelector('[data-testid="pool-option-neon"]') as HTMLButtonElement;
    await act(async () => { selectNeonBtn.click(); });
    await flush();
    const neonBtn = document.body.querySelector('[data-testid="pool-model-neon-gemini-4-neon"]') as HTMLButtonElement;
    await act(async () => { neonBtn.click(); });
    await flush();

    expect(mocks.prepareConversationSwitch).not.toHaveBeenCalled();
    expect(mocks.submitConversationSwitch).not.toHaveBeenCalled();
    expect(stagedConversationSwitch("local", "conv-main")).toMatchObject({
      engine: "agy",
      providerLabel: "neon",
      pick: expect.objectContaining({
        launcher: "agy",
        model: "gemini-4-neon-medium",
        effort: "medium",
      }),
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    clearStagedConversationSwitch(session);
  });
});
