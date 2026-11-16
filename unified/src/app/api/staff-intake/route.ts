import { NextRequest, NextResponse } from "next/server";
import { fmtWeekdayLongDate, fmtTime } from "@/lib/format-datetime";
import { pool } from "@/lib/db";
import { requireStaffApi } from "@/lib/auth-guard";
import { createOperatingCharge, LawPayError } from "@/lib/lawpay";
import { createCalendarEvent, deleteCalendarEvent } from "@/lib/google-calendar";
import { createPortalAccount } from "@/lib/portal-account";
import { sendTempPasswordConfirmation } from "@/lib/email";
import { ensureMatterFolder } from "@/lib/matter-folder";

const VALID_FORMATS = ["in_person", "zoom", "telephone"] as const;
type MeetingFormat = (typeof VALID_FORMATS)[number];
const FORMAT_LABELS: Record<MeetingFormat, string> = {
  in_person: "In-Person",
  zoom: "Zoom",
  telephone: "Telephone",
};
const FIRM_ADDRESS = "Nolan Law Firm, 210 N Elson St Ste A, Kirksville MO 63501";

// person_phone_numbers.e164 has a CHECK (^\+[1-9][0-9]{6,14}$); a raw typed
// phone like "(660) 555-0100" violates it and rolls back the whole intake.
function normalizeE164(raw: string): string | null {
  const digits = (raw || "").replace(/[^\d]/g, "");
  if (digits.length === 10) return `+1${digits}`;
  if (digits.length === 11 && digits.startsWith("1")) return `+${digits}`;
  if (digits.length >= 7 && digits.length <= 15) return `+${digits}`;
  return null;
}

export async function POST(req: NextRequest) {
  const gate = await requireStaffApi();
  if ("response" in gate) return gate.response;

  const staffRow = gate.staff;
  const body = await req.json();
  const {
    firstName, lastName, email, phone,
    practiceArea, referralSource, matterTypes, situationBrief, emergency,
    paymentMethod, paymentToken, paymentAmount,
    callNotes,
    scheduledAt, durationMinutes, meetingFormat,
    // Duplicate-matter guard resubmit fields (P0-1 / P0-2):
    contactId: pickedContactId, forceNewContact,
    attachToMatterId, forceNewMatter,
  } = body;

  if (!firstName || !lastName || !email || !phone || !practiceArea) {
    return NextResponse.json({ error: "Missing required fields" }, { status: 400 });
  }

  // Appointment is required: a staff intake books the consult live on the call.
  const apptStart = new Date(scheduledAt);
  if (!scheduledAt || isNaN(apptStart.getTime())) {
    return NextResponse.json({ error: "Pick an appointment time before submitting." }, { status: 400 });
  }
  const apptDuration = typeof durationMinutes === "number" ? durationMinutes : parseInt(durationMinutes, 10);
  if (!apptDuration || apptDuration <= 0) {
    return NextResponse.json({ error: "Appointment duration is missing or invalid." }, { status: 400 });
  }
  if (!VALID_FORMATS.includes(meetingFormat as MeetingFormat)) {
    return NextResponse.json({ error: "Choose a meeting format (in-person, Zoom, or telephone)." }, { status: 400 });
  }
  const format = meetingFormat as MeetingFormat;
  const priorityTier = emergency ? "emergency" : "standard";

  // ── Duplicate-matter guard (read-only; runs BEFORE any transaction so a 409
  //    creates nothing) ────────────────────────────────────────────────────
  //
  // P0-1: resolve the contact by identity instead of unconditionally inserting.
  // P0-2: if the resolved (existing) contact already holds a same-practice-area
  // matter, refuse to silently mint a second one. Staff resolve on resubmit.
  const normalizedEmail = (email as string).trim().toLowerCase();
  const guardE164 = normalizeE164(phone);

  let resolvedContactId: string | null = null;
  let createNewContact = false;

  if (forceNewContact === true) {
    // Staff deliberately want a new person despite an identity match.
    createNewContact = true;
  } else if (pickedContactId) {
    // Staff picked a specific contact from a prior ambiguous_contact 409.
    const chk = await pool.query(`SELECT id FROM contacts WHERE id = $1`, [pickedContactId]);
    if (chk.rows.length === 0) {
      return NextResponse.json({ error: "invalid_contact" }, { status: 400 });
    }
    resolvedContactId = pickedContactId as string;
  } else {
    // Candidate set: any contact matching this email OR this phone (E.164).
    const cand = await pool.query(
      `SELECT DISTINCT c.id, c.full_name, c.email
         FROM contacts c
         LEFT JOIN person_phone_numbers p ON p.contact_id = c.id
        WHERE lower(c.email) = $1
           OR ($2::text IS NOT NULL AND p.e164 = $2)`,
      [normalizedEmail, guardE164],
    );
    if (cand.rows.length === 0) {
      createNewContact = true;
    } else if (cand.rows.length === 1) {
      resolvedContactId = cand.rows[0].id as string;
    } else {
      return NextResponse.json(
        {
          error: "ambiguous_contact",
          candidates: cand.rows.map((r) => ({
            id: r.id,
            fullName: r.full_name,
            email: r.email,
          })),
        },
        { status: 409 },
      );
    }
  }

  // P0-2 existing-matter guard: only when P0-1 resolved to an existing contact.
  // A brand-new contact has no prior matters, so the guard is skipped.
  type MatterMode = "normal" | "attach" | "force";
  let matterMode: MatterMode = "normal";
  let attachMatter: { id: string; internal_number: string; name: string } | null = null;
  let forcedDespiteNumber: string | null = null;

  if (resolvedContactId && !createNewContact) {
    const conflict = await pool.query(
      `SELECT m.id, m.internal_number, m.name, m.lifecycle_status, m.opened_on
         FROM matters m
         JOIN matter_parties mp ON mp.matter_id = m.id
        WHERE mp.contact_id = $1
          AND mp.role = 'client'
          AND m.practice_area_slug = $2
          AND (m.lifecycle_status NOT LIKE 'closed%'
               OR m.closed_on IS NULL
               OR m.closed_on >= (CURRENT_DATE - INTERVAL '90 days'))
        ORDER BY m.opened_on DESC NULLS LAST`,
      [resolvedContactId, practiceArea],
    );

    if (conflict.rows.length > 0) {
      if (attachToMatterId) {
        const match = conflict.rows.find((r) => r.id === attachToMatterId);
        if (!match) {
          // attachToMatterId is not a guard-eligible matter for this contact.
          return NextResponse.json(
            {
              error: "existing_matter",
              matters: conflict.rows.map((r) => ({
                id: r.id,
                internalNumber: r.internal_number,
                name: r.name,
                lifecycleStatus: r.lifecycle_status,
                openedOn: r.opened_on,
              })),
            },
            { status: 409 },
          );
        }
        matterMode = "attach";
        attachMatter = { id: match.id, internal_number: match.internal_number, name: match.name };
      } else if (forceNewMatter === true) {
        matterMode = "force";
        forcedDespiteNumber = conflict.rows[0].internal_number as string;
      } else {
        return NextResponse.json(
          {
            error: "existing_matter",
            matters: conflict.rows.map((r) => ({
              id: r.id,
              internalNumber: r.internal_number,
              name: r.name,
              lifecycleStatus: r.lifecycle_status,
              openedOn: r.opened_on,
            })),
          },
          { status: 409 },
        );
      }
    }
  }

  // Tracks a confirmed GCal event created inside the transaction so the catch
  // path can delete it if a later step rolls the DB back (avoids orphan events).
  let gcalEventId: string | null = null;

  const client = await pool.connect();
  try {
    await client.query("BEGIN");

    // ── Contact (P0-1): reuse the resolved contact, or create a new one ──────
    let contactId: string;
    if (createNewContact) {
      const contactResult = await client.query(
        `INSERT INTO contacts (kind, first_name, last_name, full_name, email)
         VALUES ('person', $1, $2, $3, $4)
         RETURNING id`,
        [firstName, lastName, `${firstName} ${lastName}`, email],
      );
      contactId = contactResult.rows[0].id;
    } else {
      contactId = resolvedContactId!;
    }

    // Capture the caller's phone for the client (new or returning) without
    // disturbing any existing numbers.
    const e164 = normalizeE164(phone);
    if (e164) {
      await client.query(
        `INSERT INTO person_phone_numbers (contact_id, e164, label, is_primary, is_current)
         VALUES ($1, $2, 'cell', true, true)
         ON CONFLICT (contact_id, e164) DO NOTHING`,
        [contactId, e164],
      );
    }

    // ── Matter (P0-2): attach to the chosen existing matter, or create one ───
    let matterId: string;
    let internalNumber: string;
    if (matterMode === "attach") {
      // Skip both the matter insert and the matter_parties insert; the consult
      // attaches to the caller-chosen existing matter instead.
      matterId = attachMatter!.id;
      internalNumber = attachMatter!.internal_number;
    } else {
      const matterName = `${lastName}, ${firstName} - ${practiceArea.replace(/_/g, " ")}`;
      const matterResult = await client.query(
        `INSERT INTO matters (name, practice_area_slug, lifecycle_status, intake_source, situation_brief, intake_emergency_confirmed)
         VALUES ($1, $2, 'consult_scheduled', 'staff_phone', $3, $4)
         RETURNING id, internal_number`,
        [matterName, practiceArea, situationBrief || null, emergency || false],
      );
      matterId = matterResult.rows[0].id;
      internalNumber = matterResult.rows[0].internal_number as string;

      await client.query(
        `INSERT INTO matter_parties (matter_id, contact_id, role)
         VALUES ($1, $2, 'client')`,
        [matterId, contactId],
      );
    }

    // Payment. Card payments are charged through LawPay (operating account)
    // BEFORE the row is recorded; a decline or processor error rolls the whole
    // intake back so we never create a matter with a fake-paid row. Check/cash
    // are recorded as received with no gateway charge. Pro bono (amount 0) is
    // skipped entirely (no payments row).
    const amt = paymentAmount ? parseFloat(paymentAmount) : 0;
    const method = paymentMethod || "lawpay_card";

    if (method === "waived") {
      // Returning client; staff waived the consultation fee. Per Patrick's
      // 2026-06-09 decision, record an explicit $0 payments row for the audit
      // trail (who waived, when), distinct from pro bono (which records no row).
      // payment_method must satisfy the DB CHECK
      // (lawpay_card/lawpay_ach/check/cash/other), so the waiver is encoded as
      // payment_method 'other' + fee_type 'consult_fee_waived'.
      await client.query(
        `INSERT INTO payments
           (contact_id, matter_id, amount, destination, payment_method, fee_type, status, received_by, paid_at)
         VALUES ($1, $2, '0', 'operating', 'other', 'consult_fee_waived', 'completed', $3, NOW())`,
        [contactId, matterId, staffRow.name],
      );
    } else if (amt > 0) {

      if (method === "lawpay_card") {
        if (!paymentToken) {
          await client.query("ROLLBACK");
          return NextResponse.json(
            { error: "Card details incomplete. Re-enter the card and submit again." },
            { status: 400 },
          );
        }

        const amountCents = Math.round(amt * 100);
        let charge;
        try {
          charge = await createOperatingCharge(paymentToken, amountCents);
        } catch (e) {
          await client.query("ROLLBACK");
          const msg = e instanceof LawPayError ? e.message : "Card processor error; no charge was made.";
          return NextResponse.json({ error: `Card declined: ${msg}` }, { status: 402 });
        }

        if (charge.status !== "COMPLETED" && charge.status !== "AUTHORIZED") {
          await client.query("ROLLBACK");
          return NextResponse.json(
            { error: `Card was not approved (status ${charge.status}). Nothing was charged.` },
            { status: 402 },
          );
        }

        await client.query(
          `INSERT INTO payments
             (contact_id, matter_id, amount, destination, payment_method, fee_type, status, lawpay_transaction_id, processed_at, paid_at)
           VALUES ($1, $2, $3, 'operating', 'lawpay_card', 'standard_consultation', 'completed', $4, NOW(), NOW())`,
          [contactId, matterId, paymentAmount, charge.id],
        );
      } else {
        // check / cash / other — recorded as received, no gateway charge.
        await client.query(
          `INSERT INTO payments
             (contact_id, matter_id, amount, destination, payment_method, fee_type, status, received_by, paid_at)
           VALUES ($1, $2, $3, 'operating', $4, 'standard_consultation', 'completed', $5, NOW())`,
          [contactId, matterId, paymentAmount, method, staffRow.name],
        );
      }
    }

    // Appointment: create the CONFIRMED calendar event in one step (no tentative
    // hold), then persist the appointments row. Done after the charge so a card
    // decline (which returns above) never creates a calendar event; a GCal
    // failure here throws to the catch, which rolls back the whole intake.
    const apptEnd = new Date(apptStart.getTime() + apptDuration * 60 * 1000);
    const formatLabel = FORMAT_LABELS[format];
    const location =
      format === "in_person" ? FIRM_ADDRESS : format === "zoom" ? "Zoom (link to follow)" : "Telephone";

    const event = await createCalendarEvent({
      summary: `Consultation — ${firstName} ${lastName} (${formatLabel})`,
      startTime: apptStart.toISOString(),
      endTime: apptEnd.toISOString(),
      description: `Practice Area: ${practiceArea}\nTier: ${priorityTier}\nFormat: ${formatLabel}\nPhone: ${phone}\nEmail: ${email}\nBooked by: ${staffRow.name} (staff phone intake)`,
      location,
    });
    gcalEventId = event.eventId;

    await client.query(
      `INSERT INTO appointments
         (matter_id, google_calendar_event_id, scheduled_at, duration_minutes,
          priority_tier, meeting_format, status)
       VALUES ($1, $2, $3, $4, $5, $6, 'confirmed')`,
      [matterId, gcalEventId, apptStart.toISOString(), apptDuration, priorityTier, format],
    );

    if (matterMode === "attach") {
      // The consult was added to an existing matter, not a fresh intake.
      await client.query(
        `INSERT INTO events (matter_id, actor_staff_id, event_type_slug, occurred_at, notes)
         VALUES ($1, $2, 'consult_added_to_existing', NOW(), $3)`,
        [matterId, staffRow.id, `Consult added to existing matter by ${staffRow.name}`],
      );
    } else {
      await client.query(
        `INSERT INTO events (matter_id, actor_staff_id, event_type_slug, occurred_at, notes)
         VALUES ($1, $2, 'phone_intake_created', NOW(), $3)`,
        [matterId, staffRow.id, `Phone intake by ${staffRow.name}`],
      );
      if (matterMode === "force") {
        // The override is always logged, with the staff name and the
        // pre-existing internal number it was created despite.
        await client.query(
          `INSERT INTO events (matter_id, actor_staff_id, event_type_slug, occurred_at, notes)
           VALUES ($1, $2, 'duplicate_matter_forced', NOW(), $3)`,
          [matterId, staffRow.id, `Second same-area matter created deliberately by ${staffRow.name} despite existing ${forcedDespiteNumber}`],
        );
      }
    }

    if (callNotes) {
      await client.query(
        `INSERT INTO notes (matter_id, author_staff_id, body, status)
         VALUES ($1, $2, $3, 'active')`,
        [matterId, staffRow.id, callNotes],
      );
    }

    await client.query("COMMIT");

    // ── Post-commit portal access (R4–R9) ──────────────────────────────────
    // Best-effort and OUTSIDE the committed money transaction: create the
    // client's portal account, link it to the contact, and email a one-time
    // temp password + appointment details. Fires for ALL payment methods (card, check,
    // cash, pro bono). A failure here NEVER rolls back the paid matter; it is
    // surfaced via email_log + the response flags so staff can resend (R10).
    const fullName = `${firstName} ${lastName}`.trim();
    let portalAccountCreated = false;
    let linkEmailStatus: "sent" | "failed" | "rejected" | "skipped" = "skipped";

    // R11: create the matter's canonical document folder at matter birth so the
    // client can upload from the portal immediately. Best-effort; a filesystem
    // hiccup must never undo the committed, paid matter.
    try {
      await ensureMatterFolder(internalNumber);
    } catch (folderErr) {
      console.error("[intake] matter folder create failed (non-fatal):", internalNumber, folderErr);
    }

    try {
      // Create-or-find the portal account and (re)set a one-time temp password
      // (never a magic link — P0.9/P0.10).
      const { userId, tempPassword } = await createPortalAccount(fullName, email);
      if (userId) {
        portalAccountCreated = true;
        // R5: link the portal account to the staff-created contact so the
        // portal resolves the logged-in client to this matter via matter_parties.
        await pool.query(`UPDATE contacts SET auth_user_id = $1 WHERE id = $2`, [userId, contactId]);
      }
      if (userId && tempPassword) {
        const emailResult = await sendTempPasswordConfirmation({
          email,
          fullName,
          tempPassword,
          appointmentDate: fmtWeekdayLongDate(apptStart),
          appointmentTime: fmtTime(apptStart),
          meetingFormat: FORMAT_LABELS[format],
        });
        linkEmailStatus = emailResult.status;
      }
    } catch (err) {
      console.error("[intake] post-commit portal access failed (matter is committed):", err);
    }

    return NextResponse.json({
      matterId, contactId, mode: matterMode, gcalEventId, portalAccountCreated, linkEmailStatus,
    });
  } catch (err) {
    await client.query("ROLLBACK");
    // The DB rolled back; delete any calendar event we created so it doesn't
    // orphan on the firm calendar. Best-effort: never mask the original error.
    if (gcalEventId) {
      try {
        await deleteCalendarEvent(gcalEventId);
      } catch (delErr) {
        console.error("[intake] orphan GCal event cleanup failed:", gcalEventId, delErr);
      }
    }
    throw err;
  } finally {
    client.release();
  }
}
