/**
 * Shared support for the two engine call sites, engine-intake/route.ts and
 * generate-documents/route.ts, so neither drifts from the other.
 *
 * Holds the engine-supported track allowlist and the questionnaire_responses
 * answer adapter. Track resolution itself moved to lib/matters/track-resolution.ts
 * when it was extracted from the two routes.
 */

import type { AnswerMap, FieldValue } from "@/questionnaire/definitions/types";

// The eight questionnaire tracks whose engine families load_intake_dict can
// assemble (engine/models.py). Tracks llc/corp/nonprofit emit trust_family
// "business-*" inside their serializers, but the *track ids* are these plain
// slugs. guardianship and family-law have NO engine model and are deliberately
// excluded → 409 unsupported_family.
export const ENGINE_SUPPORTED_TRACKS = new Set<string>([
  "revocable-trust",
  "irrevocable-trust",
  "gun-trust",
  "special-needs-trust",
  "veterans-trust",
  "llc",
  "corp",
  "nonprofit",
]);

/**
 * Build the AnswerMap serializeAnswers consumes from questionnaire_responses
 * rows. This is the faithful conversion: every row becomes an entry, and only
 * the idk/skipped states are preserved as-is (everything else, including the
 * "submitted" and "meta" states, reads as "answered"). Lifted from
 * meeting-prep/assemble.ts, which has always built the map this way.
 *
 * answer is a jsonb column, so node-postgres has already decoded it. Do NOT
 * JSON.parse the value; re-parsing an already-decoded value is what corrupted
 * answer types in the retired snapshot writers.
 *
 * No filtering happens here on purpose. Meeting prep has never filtered, and
 * its output has to stay byte-identical across this migration. Callers that
 * need the engine's narrower view apply isMetaAnswerKey themselves.
 */
export function responsesToAnswerMap(
  rows: { question_id: string; answer: unknown; state: string }[],
): AnswerMap {
  const out: AnswerMap = {};
  for (const r of rows) {
    const state = r.state === "idk" || r.state === "skipped" ? r.state : ("answered" as const);
    out[r.question_id] = { value: r.answer as FieldValue, state };
  }
  return out;
}

/**
 * Keys that are bookkeeping rather than questionnaire answers: the multi-track
 * marker and the "_"-prefixed meta rows (__current_screen__, __submitted_at__,
 * _review_confirmed and friends). The engine routes drop these before
 * serializing, which is exactly what the retired snapshot adapter did inline.
 */
export function isMetaAnswerKey(key: string): boolean {
  return key === "matter_types" || key.startsWith("_");
}
