/**
 * POST /api/intake/questionnaire
 *
 * Stage 5.2 — Save questionnaire responses for a matter.
 * Authed via better-auth session. Client must be a party on the matter.
 *
 * Body: { matterId, responses: Array<{ questionId, answer }> }
 *   - responses are upserted into questionnaire_responses
 *
 * BUG-016: this route wrote answers with NO intake_edits row, so a client change
 * made through it was invisible in the staff design-sheet Change History while
 * the same change through /api/matters/[id]/answers was recorded. Both now share
 * @/lib/intake-edit-audit, so every client answer change is logged whichever
 * route wrote it.
 */

import { NextRequest, NextResponse } from "next/server";
import { getPortalSession } from "@/lib/portal/session";
import { pool } from "@/lib/db";
import {
  snapshotAnswers,
  isModification,
  logClientModifications,
  type AnswerModification,
} from "@/lib/intake-edit-audit";

export async function POST(request: NextRequest) {
  const session = await getPortalSession();
  if (!session) {
    return NextResponse.json({ error: "Unauthorized" }, { status: 401 });
  }

  let body: {
    matterId?: string;
    responses?: Array<{ questionId: string; answer: unknown }>;
  };
  try {
    body = await request.json();
  } catch {
    return NextResponse.json({ error: "Invalid JSON body" }, { status: 400 });
  }

  const { matterId, responses } = body;

  if (!matterId || !Array.isArray(responses) || responses.length === 0) {
    return NextResponse.json(
      { error: "Missing required fields: matterId, responses[]" },
      { status: 400 },
    );
  }

  // Validate each response has questionId and answer
  for (const r of responses) {
    if (!r.questionId || r.answer === undefined) {
      return NextResponse.json(
        { error: "Each response must have questionId and answer" },
        { status: 400 },
      );
    }
  }

  // Verify client is a party on this matter
  const partyCheck = await pool.query(
    `SELECT mp.id FROM matter_parties mp
     WHERE mp.matter_id = $1 AND mp.contact_id = $2 AND mp.role = 'client'
     LIMIT 1`,
    [matterId, session.contact.id],
  );
  if (partyCheck.rows.length === 0) {
    return NextResponse.json({ error: "Not authorized for this matter" }, { status: 403 });
  }

  const client = await pool.connect();
  try {
    await client.query("BEGIN");

    // Prior values first: an audit row needs the value it replaced.
    const priorByKey = await snapshotAnswers(
      client,
      matterId,
      responses.filter((r) => !r.questionId.startsWith("__")).map((r) => r.questionId),
    );
    const modifications: AnswerModification[] = [];

    // Upsert each response
    for (const r of responses) {
      await client.query(
        `INSERT INTO questionnaire_responses
           (matter_id, question_id, answer, state)
         VALUES ($1, $2, $3, 'submitted')
         ON CONFLICT (matter_id, question_id)
         DO UPDATE SET answer = $3, state = 'submitted', updated_at = now()`,
        [matterId, r.questionId, JSON.stringify(r.answer)],
      );

      if (r.questionId.startsWith("__")) continue; // meta rows are not answers
      if (isModification(priorByKey, r.questionId, r.answer)) {
        modifications.push({
          fieldPath: r.questionId,
          oldValue: priorByKey.get(r.questionId),
          newValue: r.answer,
        });
      }
    }

    await logClientModifications(client, matterId, session.contact, modifications);

    // Touch the matter so questionnaire activity still moves it up the
    // /phone-intake worklist, which orders by matters.updated_at and shows a
    // time-ago column. The retired snapshot write used to carry this bump;
    // dropping it silently would have stalled the intake triage ordering.
    await client.query(`UPDATE matters SET updated_at = now() WHERE id = $1`, [matterId]);

    await client.query("COMMIT");

    return NextResponse.json({
      success: true,
      savedCount: responses.length,
    });
  } catch (err) {
    await client.query("ROLLBACK");
    console.error("[QUESTIONNAIRE] Save error:", err);
    return NextResponse.json(
      { error: "Failed to save responses" },
      { status: 500 },
    );
  } finally {
    client.release();
  }
}

/**
 * GET /api/intake/questionnaire?matterId=...
 *
 * Fetch saved questionnaire responses for a matter.
 */
export async function GET(request: NextRequest) {
  const session = await getPortalSession();
  if (!session) {
    return NextResponse.json({ error: "Unauthorized" }, { status: 401 });
  }

  const matterId = request.nextUrl.searchParams.get("matterId");
  if (!matterId) {
    return NextResponse.json({ error: "matterId required" }, { status: 400 });
  }

  // Verify client is a party on this matter
  const partyCheck = await pool.query(
    `SELECT mp.id FROM matter_parties mp
     WHERE mp.matter_id = $1 AND mp.contact_id = $2 AND mp.role = 'client'
     LIMIT 1`,
    [matterId, session.contact.id],
  );
  if (partyCheck.rows.length === 0) {
    return NextResponse.json({ error: "Not authorized for this matter" }, { status: 403 });
  }

  const result = await pool.query(
    `SELECT question_id, answer, state, updated_at
     FROM questionnaire_responses
     WHERE matter_id = $1
     ORDER BY question_id`,
    [matterId],
  );

  return NextResponse.json({
    responses: result.rows,
  });
}
