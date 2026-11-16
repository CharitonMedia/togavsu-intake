// Shared section/answer counting for the design-sheet questionnaire.
//
// These helpers used to live privately inside DesignSheetAccordion. They were
// lifted here so the Intake tab's gap summary (PRD-matter-intake-tab P1.3) and
// the accordion's own per-section badges derive from ONE implementation.
// Reimplementing the count on the server would mean duplicating the conditional
// engine (isFieldVisible depends on the current answer set), and the two numbers
// would disagree the moment either drifted.
//
// Nothing here renders. The accordion's markup is unchanged, so the design sheet
// that shares it is unchanged too (PRD Non-Goal 2).

import type { TrackDef, ScreenDef, FieldDef, AnswerMap, FieldValue } from "@/questionnaire/definitions/types";
import { evaluateCondition, isFieldVisible } from "@/questionnaire/engine/conditions";

/** The raw questionnaire_responses shape as getDesignSheetAnswers returns it. */
export type RawAnswers = Record<
  string,
  { question_id: string; answer: unknown; state: string; updated_at: string | null }
>;

export function toAnswerMap(answers: RawAnswers): AnswerMap {
  const out: AnswerMap = {};
  for (const k of Object.keys(answers)) {
    const r = answers[k];
    const s = r.state;
    out[k] = {
      value: r.answer as FieldValue,
      state: s === "answered" || s === "idk" || s === "skipped" ? s : "answered",
    };
  }
  return out;
}

export function isScreenVisible(screen: ScreenDef, answers: AnswerMap, matterType: string): boolean {
  if (!screen.conditionalOn) return true;
  return evaluateCondition(screen.conditionalOn, answers, matterType);
}

export function countAnswered(
  fields: FieldDef[],
  answers: AnswerMap,
  matterType: string,
): { answered: number; total: number } {
  let answered = 0;
  let total = 0;
  for (const f of fields) {
    if (f.id.startsWith("_")) continue;
    if (!isFieldVisible(f, answers, matterType)) continue;
    total++;
    const a = answers[f.id];
    if (a && (a.state === "answered" || a.state === "idk")) answered++;
  }
  return { answered, total };
}

export type SectionGap = { id: string; title: string; unanswered: number; total: number };

export type IntakeGapSummary = {
  visibleSections: number;
  answered: number;
  total: number;
  unanswered: number;
  /** Sections with at least one unanswered field, largest gap first. */
  gaps: SectionGap[];
};

/**
 * Roll the per-section counts up for the whole resolved track. Section-header
 * screens (no fields) are skipped the same way the accordion skips them, so the
 * section count here matches the accordion's "N visible sections" line.
 */
export function summarizeIntakeGaps(
  track: TrackDef,
  rawAnswers: RawAnswers,
  matterType: string,
): IntakeGapSummary {
  const answers = toAnswerMap(rawAnswers);
  const visible = track.screens.filter((s) => isScreenVisible(s, answers, matterType));

  let answeredTotal = 0;
  let fieldTotal = 0;
  const gaps: SectionGap[] = [];

  for (const screen of visible) {
    const isSectionHeader = screen.id.startsWith("_section-header-") || screen.fields.length === 0;
    if (isSectionHeader) continue;
    const { answered, total } = countAnswered(screen.fields, answers, matterType);
    answeredTotal += answered;
    fieldTotal += total;
    if (total > answered) {
      gaps.push({ id: screen.id, title: screen.title || screen.id, unanswered: total - answered, total });
    }
  }

  gaps.sort((a, b) => b.unanswered - a.unanswered || a.title.localeCompare(b.title));

  return {
    visibleSections: visible.length,
    answered: answeredTotal,
    total: fieldTotal,
    unanswered: fieldTotal - answeredTotal,
    gaps,
  };
}
