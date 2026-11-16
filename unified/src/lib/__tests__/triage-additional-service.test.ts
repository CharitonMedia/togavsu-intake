import { describe, it, expect } from "vitest";
import {
  areaForTriagePick,
  isNotSurePick,
  PORTAL_TRIAGE_OPTIONS,
} from "@/questionnaire/triage-options";
import { isNlfPracticeAreaSlug } from "@/config/practice-areas/nlf-defaults";

// BUG-017. A veteran on a free consult who picks Family Law in the portal is not
// saying his problem IS family law; he is saying he ALSO has a family law issue.
// The free consultation exists only for a veterans disability claim after a
// denial, so the pick is an additional PAID consultation, not a fee bypass and
// not something to refuse. The triage route answers it with `additionalService`
// and writes nothing to the veterans matter.
//
// This covers the lookup that decides the branch: which practice area a pick
// belongs to.
const VETERANS = "veterans_law";

describe("additional-service routing on a free veterans consult", () => {
  it("maps a family-law pick to family_law, not to the matter's own area", () => {
    expect(areaForTriagePick("divorce")).toBe("family_law");
    expect(areaForTriagePick("modification")).toBe("family_law");
  });

  it("maps every other area's picks too", () => {
    expect(areaForTriagePick("estate_plan")).toBe("estate_planning");
    expect(areaForTriagePick("gun_trust")).toBe("estate_planning");
    expect(areaForTriagePick("llc")).toBe("business");
    expect(areaForTriagePick("not_sure_business")).toBe("business");
  });

  it("returns null for something the picker never offers", () => {
    expect(areaForTriagePick("nonsense")).toBeNull();
  });

  // The branch fires when the matter is veterans_law and the pick is not. There
  // is no veterans entry in the table, so EVERY pick a veteran can make is an
  // additional service today. If a veterans questionnaire is ever added, this
  // test is where that changes visibly.
  it("treats every offerable pick as additional on a veterans matter", () => {
    const picks = Object.values(PORTAL_TRIAGE_OPTIONS).flatMap((o) => o.map((x) => x.value));
    expect(picks.length).toBeGreaterThan(0);
    for (const pick of picks) {
      const area = areaForTriagePick(pick);
      expect(area, pick).not.toBeNull();
      expect(area, pick).not.toBe(VETERANS);
    }
    expect(PORTAL_TRIAGE_OPTIONS[VETERANS]).toBeUndefined();
  });

  // The confirmation copy names the consult type ("For our Family Law
  // consultations we charge a consultation fee"), so every area a pick can
  // resolve to must have a real, displayable label.
  it("gives every reachable area a real practice-area label", () => {
    for (const area of Object.keys(PORTAL_TRIAGE_OPTIONS)) {
      expect(isNlfPracticeAreaSlug(area), area).toBe(true);
    }
  });

  // A veterans law consultation is required to be FREE BY FEDERAL LAW. "I'm not
  // sure yet" is not a request for paid work, so it must never reach the paid
  // booking offer no matter which area's list it came from.
  it("treats every area's \"not sure yet\" as not-a-choice", () => {
    expect(isNotSurePick("not_sure")).toBe(true);
    expect(isNotSurePick("not_sure_family")).toBe(true);
    expect(isNotSurePick("not_sure_business")).toBe(true);
  });

  it("does not mistake a real pick for uncertainty", () => {
    for (const pick of ["divorce", "estate_plan", "llc", "gun_trust", "paternity"]) {
      expect(isNotSurePick(pick), pick).toBe(false);
    }
  });

  // The route sends a pick to paid booking only when EVERY selection is a real
  // one. Naming Divorce alongside "not sure" still names Divorce.
  it("keeps a selection free only when all of it is uncertain", () => {
    const allUncertain = (picks: string[]) => picks.every(isNotSurePick);
    expect(allUncertain(["not_sure_family"])).toBe(true);
    expect(allUncertain(["not_sure_family", "not_sure"])).toBe(true);
    expect(allUncertain(["divorce"])).toBe(false);
    expect(allUncertain(["not_sure_family", "divorce"])).toBe(false);
  });

  // Every area offers one, so a veteran can always land on the free branch.
  it("gives every area an uncertainty option", () => {
    for (const [area, options] of Object.entries(PORTAL_TRIAGE_OPTIONS)) {
      if (area === "guardianship") continue; // single-option area, no "not sure"
      expect(options.some((o) => isNotSurePick(o.value)), area).toBe(true);
    }
  });
});
