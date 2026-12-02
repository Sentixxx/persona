// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ProjectFoldersPanel } from "./ProjectFoldersPanel";
import * as projectsApi from "./projects-api";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("./projects-api", async () => {
  const actual = await vi.importActual<typeof projectsApi>("./projects-api");
  return {
    ...actual,
    listProjectFolders: vi.fn(),
    getProjectFolderWorkspace: vi.fn(),
    assignProjectIssue: vi.fn(),
    promoteProjectSession: vi.fn(),
    saveAgentRole: vi.fn(),
  };
});

const alphaFolder: projectsApi.ProjectFolderSummary = {
  id: "proj-alpha",
  name: "persona-core",
  description: "Server Core + Web",
  folders: ["/work/persona-core"],
  default_pool_id: "pool-codex",
  master_id: "lead-alpha",
  master_name: "Core Master",
  master_status: "ready",
  enabled: true,
  issue_counts: { backlog: 1, in_progress: 0, needs_you: 0, in_review: 0, done: 0, open: 1 },
  session_count: 1,
  routine_count: 0,
};

const sampleRole: projectsApi.AgentRoleRecord = {
  id: "role_alpha_reviewer",
  name: "Reviewer",
  scope: "project",
  project_id: "proj-alpha",
  agents_md: "Check Go race and privacy",
  skills: ["persona-dev"],
  mcp_servers: ["github"],
  workspace_mode: "shared_ro",
};

const sampleIssue: projectsApi.ProjectIssue = {
  id: "todo_1",
  project_id: "proj-alpha",
  project_name: "persona-core",
  title: "Add Role extension",
  notes: "Extra AGENTS.md + Skills + MCP",
  status: "backlog",
  assignee_kind: "none",
  done_when: ["Go -race passes"],
  origin: "manual",
  needs_you: false,
  runs: [],
  comments: [],
  created_at: "2026-12-02T00:00:00Z",
  updated_at: "2026-12-02T00:00:00Z",
};

const sampleSession: projectsApi.ProjectSessionRow = {
  machine_id: "m1",
  session_id: "wild-1",
  title: "Perf trace check",
  cwd: "/work/persona-core",
  state: "idle",
  project_id: "proj-alpha",
  source: "project",
};

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await new Promise((r) => setTimeout(r, 0));
  });
};

describe("ProjectFoldersPanel", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);

    vi.mocked(projectsApi.listProjectFolders).mockResolvedValue({
      projects: [alphaFolder],
      needs_you: [],
      node_pools: [{ id: "pool-codex", name: "Codex Fast", kind: "node" }],
      can_write: true,
      generated_at: "2026-12-02T00:00:00Z",
    });
    vi.mocked(projectsApi.getProjectFolderWorkspace).mockResolvedValue({
      project: alphaFolder,
      projects: [alphaFolder],
      issues: [sampleIssue],
      sessions: [sampleSession],
      routines: [],
      node_pools: [{ id: "pool-codex", name: "Codex Fast", kind: "node" }],
      roles: [sampleRole],
      can_write: true,
      generated_at: "2026-12-02T00:00:00Z",
    });
    vi.mocked(projectsApi.assignProjectIssue).mockResolvedValue({
      issue: { ...sampleIssue, assignee_kind: "role", assignee_role_id: "role_alpha_reviewer", assignee_role_name: "Reviewer", status: "in_progress" },
      dispatch: "started_role_run",
    });
    vi.mocked(projectsApi.promoteProjectSession).mockResolvedValue({
      issue: { ...sampleIssue, id: "todo_2", title: "Perf trace check", origin: "promoted" },
    });
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.clearAllMocks();
  });

  const buttonByText = (pattern: RegExp | string) => {
    const buttons = [...host.querySelectorAll("button")];
    const match = buttons.find((b) =>
      typeof pattern === "string" ? b.textContent?.trim() === pattern : pattern.test(b.textContent ?? ""),
    );
    if (!match) {
      throw new Error(`Button matching ${String(pattern)} not found. Available: ${buttons.map((b) => b.textContent?.trim()).join(" | ")}`);
    }
    return match;
  };

  it("drills into Project folder, assigns Issue to Project Role, and promotes routed session", async () => {
    await act(async () => {
      root.render(<ProjectFoldersPanel onSwitchToSessionTree={() => {}} />);
    });
    await flush();
    expect(host.textContent).toContain("persona-core");

    // Drill into persona-core folder
    await act(async () => {
      buttonByText(/persona-core/).click();
    });
    await flush();
    expect(host.textContent).toContain("Add Role extension");

    // Open Issue Split Detail & assign to project-scoped @Reviewer role
    await act(async () => {
      buttonByText(/Add Role extension/).click();
    });
    await flush();
    await act(async () => {
      buttonByText("@Reviewer").click();
    });
    await flush();
    expect(projectsApi.assignProjectIssue).toHaveBeenCalledWith("proj-alpha", "todo_1", {
      assignee_kind: "role",
      role_id: "role_alpha_reviewer",
      pool_id: undefined,
    });

    // Switch to Sessions tab and promote standalone session
    await act(async () => {
      buttonByText(/分拣会话 \(1\)|Sessions \(1\)/).click();
    });
    await flush();
    await act(async () => {
      buttonByText(/转为 Issue|Promote to Issue/).click();
    });
    await flush();
    expect(projectsApi.promoteProjectSession).toHaveBeenCalledWith("proj-alpha", "m1", "wild-1", {
      title: "Perf trace check",
    });
  });
});
