import type { AnswerMap } from "../definitions/types";

/**
 * Disqualifier rule: a condition that flags the matter for special handling.
 * These don't block submission, but get attached to the matter's flags array.
 */
interface DisqualifierRule {
  id: string;
  label: string;
  severity: "warning" | "flag" | "block";
  check: (answers: AnswerMap) => boolean;
}

const DISQUALIFIER_RULES: DisqualifierRule[] = [
  {
    id: "non_us_citizen",
    label: "Client is not a U.S. citizen — tax implications require attorney review",
    severity: "flag",
    check: (answers) => answers["client.is_us_citizen"]?.value === false,
  },
  {
    id: "spouse_non_us_citizen",
    label: "Spouse is not a U.S. citizen — QDOT may be required",
    severity: "flag",
    check: (answers) => answers["spouse.is_us_citizen"]?.value === false,
  },
  {
    id: "community_property",
    label: "Community property state indicated — special trust provisions needed",
    severity: "flag",
    check: (answers) => answers["options.community_property"]?.value === true,
  },
  {
    id: "exercise_poa",
    label: "Client wants to exercise a power of appointment — attorney drafting needed",
    severity: "flag",
    check: (answers) => answers["options.exercise_poa"]?.value === true,
  },
  {
    id: "divorce_decree_affects",
    label: "Divorce decree affects estate plan — review decree provisions",
    severity: "flag",
    check: (answers) => answers["options.divorce_decree_affects_estate"]?.value === true,
  },
  {
    id: "idk_distribution",
    label: "Client unsure about distribution method",
    severity: "warning",
    check: (answers) => answers["options.distribution_method"]?.state === "idk",
  },
  {
    id: "idk_guardian",
    label: "Client unsure about guardian designations",
    severity: "warning",
    check: (answers) => answers["fiduciaries.guardian_person.name"]?.state === "idk",
  },
];

export interface EvaluatedFlag {
  id: string;
  label: string;
  severity: "warning" | "flag" | "block";
}

/**
 * Evaluate all disqualifier rules against the current answers.
 * Returns a list of triggered flags.
 */
export function evaluateDisqualifiers(answers: AnswerMap): EvaluatedFlag[] {
  return DISQUALIFIER_RULES.filter((rule) => rule.check(answers)).map((rule) => ({
    id: rule.id,
    label: rule.label,
    severity: rule.severity,
  }));
}

/**
 * Count IDK answers across all fields.
 */
export function countIdkAnswers(answers: AnswerMap): number {
  return Object.values(answers).filter((e) => e.state === "idk").length;
}

/**
 * Count skipped required fields (fields that exist in answers with skipped state).
 */
export function countSkippedAnswers(answers: AnswerMap): number {
  return Object.values(answers).filter((e) => e.state === "skipped").length;
}
