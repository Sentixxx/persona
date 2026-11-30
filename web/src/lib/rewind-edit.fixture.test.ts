// Consumes all shared cross-platform contract fixtures in spec/fixtures/rewind-edit/ (#18238).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { evaluateRewindEdit, type RewindEditEligibility, type RewindEditEligibilityInput } from "./rewind-edit";
import { projectBranchView, type BranchBannerState, type BranchSwitcherState, type BranchViewInput, type TailDisclosureState } from "./branch-view";

interface EligibilityFixtureDoc {
  version: number;
  cases: {
    name: string;
    description: string;
    input: RewindEditEligibilityInput;
    expected: RewindEditEligibility;
  }[];
}

interface BranchViewFixtureDoc {
  version: number;
  cases: {
    name: string;
    description: string;
    input: BranchViewInput;
    expected: {
      viewing_history: boolean;
      composer_read_only: boolean;
      banner: BranchBannerState | null;
      visible_item_ids: string[];
      visible_feed_ids: string[];
      switchers: Record<string, BranchSwitcherState>;
      tail_disclosure: TailDisclosureState | null;
    };
  }[];
}

const FIXTURE_DIR = resolve(__dirname, "../../../spec/fixtures/rewind-edit");

describe("spec/fixtures/rewind-edit/eligibility.json", () => {
  const doc = JSON.parse(readFileSync(resolve(FIXTURE_DIR, "eligibility.json"), "utf8")) as EligibilityFixtureDoc;

  it("loads version 1 with all contract cases", () => {
    expect(doc.version).toBe(1);
    expect(doc.cases.length).toBeGreaterThanOrEqual(20);
  });

  for (const tc of doc.cases) {
    it(tc.name, () => {
      expect(evaluateRewindEdit(tc.input)).toEqual(tc.expected);
    });
  }
});

describe("spec/fixtures/rewind-edit/branch_view.json", () => {
  const doc = JSON.parse(readFileSync(resolve(FIXTURE_DIR, "branch_view.json"), "utf8")) as BranchViewFixtureDoc;

  it("loads version 1 with all contract cases", () => {
    expect(doc.version).toBe(1);
    expect(doc.cases.length).toBeGreaterThanOrEqual(8);
  });

  for (const tc of doc.cases) {
    it(tc.name, () => {
      const got = projectBranchView(tc.input);
      expect({
        viewing_history: got.viewing_history,
        composer_read_only: got.composer_read_only,
        banner: got.banner,
        visible_item_ids: got.visible_item_ids,
        visible_feed_ids: got.visible_feed_ids,
        switchers: got.switchers,
        tail_disclosure: got.tail_disclosure,
      }).toEqual(tc.expected);
    });
  }
});
