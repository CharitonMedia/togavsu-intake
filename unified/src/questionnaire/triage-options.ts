/**
 * Portal triage vocabulary, shared so the SERVER can tell which practice area a
 * client's pick belongs to.
 *
 * The picker deliberately offers every practice area, not just the one already
 * on the matter. Clients do not know what their legal problem is called; they
 * know its shape. Narrowing that menu to the matter's own area was tried and
 * reverted — it is not a safety feature, it is a way to lose people who are
 * describing a real problem in the only words they have.
 *
 * What this table is for: when a pick lands OUTSIDE the matter's practice area
 * and that matter's consult was free by law (a $0 `va_no_fee` veterans consult),
 * the client is not doing anything wrong — they have a second, paid-area problem.
 * They get routed to a new intake at the paid consult setting. The server needs
 * to know which area they picked to do that, which is what areaForTriagePick
 * answers.
 *
 * This is NOT the paid funnel's triage vocabulary (@/lib/validation MATTER_TYPES)
 * and NOT the veterans intake vocabulary (@/lib/veterans/matter-types). Adding
 * veterans values to either of those would surface them on the paid funnel, which
 * must never offer veterans.
 */

export interface TriageOption {
  value: string;
  label: string;
  desc?: string;
}

/**
 * Keyed by matters.practice_area_slug. Mirrors OPTIONS_BY_AREA in
 * TriagePicker.tsx; the two are merged when the routing branch lands.
 */
export const PORTAL_TRIAGE_OPTIONS: Record<string, TriageOption[]> = {
  estate_planning: [
    { value: "estate_plan", label: "Will or Revocable Trust", desc: "General estate plan" },
    { value: "gun_trust", label: "Gun Trust", desc: "NFA / firearms trust" },
    { value: "special_needs_trust", label: "Special Needs Trust" },
    { value: "guardianship", label: "Guardianship" },
    { value: "not_sure", label: "I'm not sure yet" },
  ],
  family_law: [
    { value: "divorce", label: "Divorce or Dissolution" },
    { value: "modification", label: "Modification" },
    { value: "paternity", label: "Paternity" },
    { value: "not_sure_family", label: "I'm not sure yet" },
  ],
  business: [
    { value: "llc", label: "LLC Formation" },
    { value: "corp", label: "Corporation" },
    { value: "nonprofit", label: "Nonprofit" },
    { value: "contract", label: "Contract" },
    { value: "not_sure_business", label: "I'm not sure yet" },
  ],
};

/**
 * The "I'm not sure yet" picks, one per area.
 *
 * These carry no commitment. A veteran choosing one has not told the firm he
 * needs paid work; he has told it he does not know yet, and a veterans law
 * consultation is required to be FREE BY FEDERAL LAW. Uncertainty must never be
 * routed to a paid booking, so these are excluded from that branch and the
 * question gets sorted out on the free call.
 *
 * Mirrors NOT_SURE_VALS in @/lib/validation, which serves the paid funnel.
 */
const NOT_SURE_PICKS = new Set(["not_sure", "not_sure_family", "not_sure_business"]);

/** True when the pick is an "I'm not sure yet" option rather than a real choice. */
export function isNotSurePick(value: string): boolean {
  return NOT_SURE_PICKS.has(value);
}

/** The practice area a triage pick belongs to, or null if it is not in the table. */
export function areaForTriagePick(value: string): string | null {
  for (const [area, options] of Object.entries(PORTAL_TRIAGE_OPTIONS)) {
    if (options.some((o) => o.value === value)) return area;
  }
  return null;
}
