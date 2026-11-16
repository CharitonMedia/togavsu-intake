import { getCurrentFirmZone, todayIn } from "@/lib/format-datetime-core";
import type { AnswerMap, ConditionalRule, FieldDef, RepeatingEntry, ScreenDef } from "../definitions/types";

/**
 * Evaluate a single conditional rule against the current answer map.
 * Returns true if the condition is met (field/screen should be visible).
 */
export function evaluateCondition(
  rule: ConditionalRule,
  answers: AnswerMap,
  matterType?: string,
): boolean {
  // Special: _matterType is not in answers, it's a context value
  if (rule.fieldId === "_matterType") {
    const actual = matterType ?? "";
    return evaluateOp(rule.op, actual, rule.value);
  }

  const entry = answers[rule.fieldId];
  const value = entry?.value ?? null;

  // minorChildExists: check if any child in the repeating group is under 18
  if (rule.op === "minorChildExists") {
    return hasMinorChild(answers);
  }

  return evaluateOp(rule.op, value, rule.value);
}

function evaluateOp(
  op: ConditionalRule["op"],
  actual: unknown,
  expected: unknown,
): boolean {
  switch (op) {
    case "eq":
      return actual === expected;
    case "neq":
      return actual !== expected;
    case "in":
      if (Array.isArray(expected)) {
        return expected.includes(actual as string);
      }
      return false;
    case "exists":
      return actual !== null && actual !== undefined && actual !== "";
    case "notExists":
      return actual === null || actual === undefined || actual === "";
    case "gt":
      return typeof actual === "number" && typeof expected === "number" && actual > expected;
    case "lt":
      return typeof actual === "number" && typeof expected === "number" && actual < expected;
    case "gte":
      return typeof actual === "number" && typeof expected === "number" && actual >= expected;
    case "lte":
      return typeof actual === "number" && typeof expected === "number" && actual <= expected;
    default:
      return true;
  }
}

/**
 * Check if any child in the children repeating group is under 18.
 */
function hasMinorChild(answers: AnswerMap): boolean {
  const childrenEntry = answers["children"];
  if (!childrenEntry || !Array.isArray(childrenEntry.value)) return false;

  const children = childrenEntry.value as RepeatingEntry[];
  // Calendar-date compare on "YYYY-MM-DD" (no UTC-midnight parse of the DOB).
  // "Today" is the firm-zone date, not the browser's or server's clock.
  const today = todayIn(getCurrentFirmZone());
  const cutoff = `${Number(today.slice(0, 4)) - 18}${today.slice(4)}`;

  return children.some((child) => {
    if (child.is_deceased === true) return false;
    const dob = child.dob;
    if (typeof dob !== "string" || !dob) return false;
    return dob.slice(0, 10) > cutoff;
  });
}

/**
 * Compute the list of visible screen IDs given the track screens and current answers.
 * Screens with unmet conditionalOn rules are excluded.
 */
export function computeVisibleScreens(
  screens: ScreenDef[],
  answers: AnswerMap,
  matterType?: string,
): string[] {
  return screens
    .filter((screen) => {
      if (!screen.conditionalOn) return true;
      return evaluateCondition(screen.conditionalOn, answers, matterType);
    })
    .map((s) => s.id);
}

/**
 * Check if a field should be visible given its conditional rule.
 */
export function isFieldVisible(
  field: FieldDef,
  answers: AnswerMap,
  matterType?: string,
): boolean {
  if (!field.conditionalOn) return true;
  return evaluateCondition(field.conditionalOn, answers, matterType);
}

/**
 * For repeating group sub-fields, evaluate conditionals relative to the entry.
 * The fieldId in the rule is a sub-field name (e.g., "is_deceased"), not a full path.
 */
export function isRepeatingFieldVisible(
  field: { conditionalOn?: ConditionalRule },
  entry: RepeatingEntry,
): boolean {
  if (!field.conditionalOn) return true;
  const { fieldId, op, value } = field.conditionalOn;
  const actual = entry[fieldId] ?? null;
  return evaluateOp(op, actual, value);
}
