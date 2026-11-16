import { redirect } from "next/navigation";
import { getPortalSession } from "@/lib/portal/session";
import { pool } from "@/lib/db";
import { listClientMatters, resolveActiveMatter } from "@/lib/portal/matter";
import { MatterSelectGate } from "@/components/portal/MatterSelectGate";
import { getTrackDefinition, getMergedTrackDefinition } from "@/questionnaire/definitions";
import { QuestionnaireEngine } from "@/questionnaire/engine/questionnaire-engine";
import { TriagePicker } from "./TriagePicker";

interface PageProps {
  searchParams: Promise<{ matterId?: string }>;
}

function Notice({ title, body }: { title: string; body: string }) {
  return (
    <div className="flex min-h-[60vh] items-center justify-center px-6">
      <div className="max-w-md text-center">
        <h2 className="text-lg font-semibold text-stone-950">{title}</h2>
        <p className="mt-2 text-sm text-stone-600">{body}</p>
        <a
          href="/dashboard"
          className="mt-4 inline-block rounded-md bg-copper-600 px-4 py-2 text-sm text-white hover:bg-copper-800"
        >
          Go to Dashboard
        </a>
      </div>
    </div>
  );
}

export default async function QuestionnairePage({ searchParams }: PageProps) {
  const session = await getPortalSession();
  if (!session) redirect("/sign-in");

  const { matterId } = await searchParams;
  const contactId = session.contact.id;

  // Strict resolution (the questionnaire is a write surface): never silently
  // guess among multiple matters. An explicit, owned, visible ?matterId is an
  // unambiguous selection; otherwise resolve by cookie/count. More than one
  // visible matter with no selection -> show the selector before any question.
  const visible = await listClientMatters(contactId);
  let targetId: string | null = null;

  if (matterId && visible.some((m) => m.id === matterId)) {
    targetId = matterId;
  } else {
    const resolved = await resolveActiveMatter(contactId);
    if (resolved.status === "one") {
      targetId = resolved.matter.id;
    } else if (resolved.status === "ambiguous") {
      return (
        <MatterSelectGate
          matters={resolved.matters}
          subtitle="You have more than one matter with us. Choose which one you're answering questions for."
        />
      );
    }
    // status "none" -> targetId stays null -> the empty-state Notice below.
  }

  let row: { id: string; practice_area_slug: string | null; intake_track_slug: string | null } | undefined;
  if (targetId) {
    const r = await pool.query(
      `SELECT m.id, m.practice_area_slug, m.intake_track_slug
         FROM matters m
         JOIN matter_parties mp ON mp.matter_id = m.id
        WHERE m.id = $1 AND mp.contact_id = $2 AND mp.role = 'client' LIMIT 1`,
      [targetId, contactId],
    );
    row = r.rows[0];
  }

  if (!row) {
    return (
      <Notice
        title="No consultation found"
        body="We couldn't find a consultation on your account. If you just paid, give it a moment and refresh, or call the office at 660.956.4502."
      />
    );
  }

  // Has the client already done triage (chosen matter types)? Stored as a meta row.
  const metaRes = await pool.query<{ answer: string }>(
    `SELECT answer FROM questionnaire_responses
      WHERE matter_id = $1 AND question_id = '__matter_types__' LIMIT 1`,
    [row.id],
  );

  let matterTypes: string[] = [];
  if (metaRes.rows[0]) {
    try {
      const parsed = JSON.parse(metaRes.rows[0].answer);
      if (Array.isArray(parsed)) matterTypes = parsed.filter((t): t is string => typeof t === "string");
    } catch {
      /* ignore */
    }
  }
  if (matterTypes.length === 0 && row.intake_track_slug) {
    matterTypes = [row.intake_track_slug];
  }

  // No track decided yet -> triage is step one.
  if (matterTypes.length === 0) {
    return <TriagePicker matterId={row.id} practiceArea={row.practice_area_slug} />;
  }

  const track = getMergedTrackDefinition(matterTypes) ?? getTrackDefinition(matterTypes[0]);
  if (!track) {
    // Stored selection doesn't resolve — let the client re-pick.
    return <TriagePicker matterId={row.id} practiceArea={row.practice_area_slug} />;
  }

  // Prefill the client's contact fields from what was captured at intake. Idempotent
  // and non-destructive: ON CONFLICT DO NOTHING, so a client's own edit is never
  // overwritten. Covers both the estate/business field ids (client.first_name,
  // client.phone, client.address, ...) and the family-law ids (client.cell_phone,
  // client.address.street, ...).
  await seedContactPrefill(row.id, contactId);

  return <QuestionnaireEngine matterId={row.id} matterType={matterTypes[0]} track={track} />;
}

async function seedContactPrefill(matterId: string, contactId: string): Promise<void> {
  const c = await pool.query<{
    first_name: string | null;
    last_name: string | null;
    full_name: string | null;
    email: string | null;
    address_line_1: string | null;
    city: string | null;
    state_code: string | null;
    zip: string | null;
    phone: string | null;
  }>(
    `SELECT c.first_name, c.last_name, c.full_name, c.email,
            c.address_line_1, c.city, c.state_code, c.zip,
            (SELECT e164 FROM person_phone_numbers p
              WHERE p.contact_id = c.id AND p.is_current
              ORDER BY p.is_primary DESC LIMIT 1) AS phone
       FROM contacts c WHERE c.id = $1`,
    [contactId],
  );
  const contact = c.rows[0];
  if (!contact) return;

  const map: Record<string, string | null> = {
    "client.first_name": contact.first_name,
    "client.last_name": contact.last_name,
    "client.full_name": contact.full_name,
    "client.email": contact.email,
    "client.phone": contact.phone,
    "client.cell_phone": contact.phone,
    "client.address": contact.address_line_1,
    "client.address.street": contact.address_line_1,
    "client.city": contact.city,
    "client.address.city": contact.city,
    "client.state": contact.state_code,
    "client.address.state": contact.state_code,
    "client.zip": contact.zip,
    "client.address.zip": contact.zip,
  };

  for (const [fieldId, value] of Object.entries(map)) {
    if (value === null || value === undefined || value === "") continue;
    await pool.query(
      `INSERT INTO questionnaire_responses (matter_id, question_id, answer, state)
       VALUES ($1, $2, $3, 'answered')
       ON CONFLICT (matter_id, question_id) DO NOTHING`,
      [matterId, fieldId, JSON.stringify(value)],
    );
  }
}
