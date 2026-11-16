/**
 * Client answer-change audit — the one place a client edit becomes an
 * `intake_edits` row.
 *
 * BUG-016: `intake_edits` was not a complete record of client changes. The
 * questionnaire engine's own save route logged modifications, but
 * POST /api/intake/questionnaire — the other client-authenticated writer of
 * `questionnaire_responses` — wrote answers with no audit row at all. On matter
 * 2026-4626 a `client.dob` value landed at 08:40:58 and `client.gender` at
 * 08:41:02 with nothing in `intake_edits` for either, so the staff design-sheet
 * Change History showed an edit trail that was missing edits.
 *
 * Both routes now snapshot through `snapshotAnswers` and log through
 * `logClientModifications`, so an unaudited client write needs a NEW route
 * rather than merely a different one.
 *
 * Only genuine modifications are logged: a first-time answer (no prior row) and
 * an unchanged re-save are not edits.
 */

import type { PoolClient } from "pg";

export interface AnswerModification {
  fieldPath: string;
  oldValue: unknown;
  newValue: unknown;
}

/** Structurally the portal session's `contact`, so call sites pass it straight in. */
export interface ClientEditor {
  id: string;
  fullName?: string | null;
  firstName?: string | null;
}

/** Prior stored values for `questionIds`, for change detection. Call inside the txn. */
export async function snapshotAnswers(
  client: PoolClient,
  matterId: string,
  questionIds: string[],
): Promise<Map<string, unknown>> {
  const prior = new Map<string, unknown>();
  if (questionIds.length === 0) return prior;
  const res = await client.query<{ question_id: string; answer: unknown }>(
    `SELECT question_id, answer FROM questionnaire_responses
      WHERE matter_id = $1 AND question_id = ANY($2)`,
    [matterId, questionIds],
  );
  for (const row of res.rows) prior.set(row.question_id, row.answer);
  return prior;
}

/** True when `questionId` already had a value and the new one differs. */
export function isModification(
  prior: Map<string, unknown>,
  questionId: string,
  newValue: unknown,
): boolean {
  if (!prior.has(questionId)) return false; // first-time answer
  return JSON.stringify(prior.get(questionId)) !== JSON.stringify(newValue);
}

/** Write one `intake_edits` row per modification, editor_role 'client'. */
export async function logClientModifications(
  client: PoolClient,
  matterId: string,
  editor: ClientEditor,
  modifications: AnswerModification[],
): Promise<void> {
  if (modifications.length === 0) return;
  const editorName =
    editor.fullName?.trim() || editor.firstName?.trim() || "Client";
  for (const m of modifications) {
    await client.query(
      `INSERT INTO intake_edits
         (matter_id, edited_by, editor_role, editor_name, field_path, old_value, new_value, edit_type, note)
       VALUES ($1, $2, 'client', $3, $4, $5, $6, 'correction', NULL)`,
      [
        matterId,
        editor.id,
        editorName.slice(0, 255),
        m.fieldPath.slice(0, 500),
        m.oldValue === undefined ? null : JSON.stringify(m.oldValue),
        m.newValue === undefined ? null : JSON.stringify(m.newValue),
      ],
    );
  }
}
