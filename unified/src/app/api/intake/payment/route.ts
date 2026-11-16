/**
 * POST /api/intake/payment
 *
 * Stage 4 — Consultation payment. Verifies the step=payment workflow token,
 * charges via LawPay, then runs the consolidation transaction:
 *   contact → phone → matter → matter_parties → payment → appointment → lead flip
 *
 * Body: { workflowToken, tokenId, feeType }
 *   - tokenId: AffiniPay card token from hosted fields
 *   - feeType: "standard_consultation" | "emergency_consultation"
 *
 * Fee amounts are server-authoritative (not from client):
 *   standard  = firm_settings.default_consult_fee (default $175 / 17500 cents)
 *   emergency = $500  (50000 cents)  [out of scope for Settings Phase 1.5]
 */

import { NextRequest, NextResponse } from "next/server";
import { verifyWorkflowToken } from "@/lib/workflow-token";
import { createOperatingCharge, LawPayError } from "@/lib/lawpay";
import { getStripe } from "@/lib/stripe";
import { runPostPayment } from "@/lib/post-payment";
import { pool } from "@/lib/db";
import { rateLimitAsync, getClientIP } from "@/lib/rate-limit";
import { getFirmSettings } from "@/lib/firm-settings";

export async function POST(request: NextRequest) {
  // Rate limit: 3 payment attempts per IP per 10 minutes
  const ip = getClientIP(request);
  const rl = await rateLimitAsync(`intake_payment:${ip}`, 3, 600_000);
  if (!rl.allowed) {
    return NextResponse.json(
      { error: "Too many payment attempts. Please wait a few minutes." },
      { status: 429 },
    );
  }

  let body: {
    workflowToken?: string;
    additionalToken?: string;
    tokenId?: string;
    paymentIntentId?: string;
    feeType?: string;
  };
  try {
    body = await request.json();
  } catch {
    return NextResponse.json({ error: "Invalid JSON body" }, { status: 400 });
  }

  const { workflowToken, tokenId, paymentIntentId, feeType, additionalToken } = body;

  // Stripe (paymentIntentId) is the live path for consultation fees. tokenId is
  // the retired AffiniPay path, kept only so an in-flight session started before
  // the cutover can still complete.
  if (!workflowToken || !feeType || (!paymentIntentId && !tokenId)) {
    return NextResponse.json(
      { error: "Missing required fields: workflowToken, paymentIntentId, feeType" },
      { status: 400 },
    );
  }

  // Server-authoritative fee amounts. Standard tracks firm_settings.default_consult_fee;
  // the 17500-cent fallback only applies if settings are unreadable so a charge never
  // breaks over a cosmetic read. Emergency stays fixed (out of scope, Settings Phase 1.5).
  const firm = await getFirmSettings();
  const standardCents = Math.round(Number(firm.defaultConsultFee) * 100) || 17500;
  const FEE_AMOUNTS: Record<string, number> = {
    standard_consultation: standardCents,
    emergency_consultation: 50000,
  };

  // Validate feeType
  const amountCents = FEE_AMOUNTS[feeType];
  if (!amountCents) {
    return NextResponse.json({ error: "Invalid feeType" }, { status: 400 });
  }

  // Verify workflow token (must be step=payment)
  const tokenResult = verifyWorkflowToken(workflowToken, "payment");
  if (!tokenResult.valid || !tokenResult.leadId) {
    return NextResponse.json(
      { error: tokenResult.error ?? "Invalid or expired session" },
      { status: 403 },
    );
  }

  const leadId = tokenResult.leadId;

  // Fetch lead — must be active pre_consultation with booking data
  const leadRes = await pool.query(
    `SELECT id, first_name, last_name, email, phone,
            practice_area_slug, matter_types, situation_brief, referral_source,
            is_emergency, gcal_hold_event_id, gcal_hold_expires_at,
            scheduled_at, duration_minutes, meeting_format, priority_tier,
            address_line_1, address_line_2, city, state_code, zip,
            dob, opposing_party
     FROM leads
     WHERE id = $1 AND lead_state = 'pre_consultation'`,
    [leadId],
  );

  if (leadRes.rows.length === 0) {
    return NextResponse.json(
      { error: "Lead not found or already converted" },
      { status: 410 },
    );
  }

  const lead = leadRes.rows[0];

  // Validate lead has booking data
  if (!lead.scheduled_at || !lead.duration_minutes || !lead.meeting_format) {
    return NextResponse.json(
      { error: "Booking data incomplete. Please go back and select a time." },
      { status: 422 },
    );
  }

  // Validate hold hasn't expired
  if (lead.gcal_hold_expires_at) {
    const holdExpiry = new Date(lead.gcal_hold_expires_at).getTime();
    if (Date.now() > holdExpiry) {
      return NextResponse.json(
        { error: "Your appointment hold has expired. Please start over and pick a new time." },
        { status: 410 },
      );
    }
  }

  // Validate feeType matches emergency status
  if (lead.is_emergency && feeType !== "emergency_consultation") {
    return NextResponse.json(
      { error: "Emergency consultations require the emergency fee" },
      { status: 422 },
    );
  }
  if (!lead.is_emergency && feeType !== "standard_consultation") {
    return NextResponse.json(
      { error: "Standard consultations use the standard fee" },
      { status: 422 },
    );
  }

  try {
    // Phase 0: Charge via LawPay (external, NOT in DB transaction).
    // DEV bypass: with PAYMENTS_DISABLED there are no LawPay keys, so skip the real
    // charge and synthesize a COMPLETED result. This lets the rest of the funnel
    // (matter + portal account + appointment) be exercised end-to-end against the
    // dev DB with NO real money moved. Removed at cutover (Phase 8), where live keys
    // are wired and NODE_ENV gates the real charge.
    let charge: { id: string; status: "AUTHORIZED" | "COMPLETED" | string };

    if (process.env.PAYMENTS_DISABLED === "true") {
      charge = { id: `dev-noop-charge-${leadId}-${amountCents}`, status: "COMPLETED" };
    } else if (paymentIntentId) {
      // Stripe: the card was confirmed in the browser. Re-read the intent from
      // Stripe rather than trusting the client, and check the amount it actually
      // captured against the amount we computed here.
      const intent = await getStripe().paymentIntents.retrieve(paymentIntentId);

      if (intent.status !== "succeeded") {
        return NextResponse.json(
          { error: "Payment was not completed. Please try again." },
          { status: 422 },
        );
      }
      if (intent.amount_received !== amountCents) {
        console.error(
          `[STRIPE] Amount mismatch on ${paymentIntentId}: received ${intent.amount_received}, expected ${amountCents}`,
        );
        return NextResponse.json(
          { error: "Payment amount did not match. Please contact the firm." },
          { status: 422 },
        );
      }
      if (intent.metadata?.lead_id && intent.metadata.lead_id !== String(leadId)) {
        return NextResponse.json(
          { error: "Payment does not match this booking." },
          { status: 422 },
        );
      }
      charge = { id: intent.id, status: "COMPLETED" };
    } else {
      charge = await createOperatingCharge(tokenId as string, amountCents);
    }

    if (charge.status !== "AUTHORIZED" && charge.status !== "COMPLETED") {
      return NextResponse.json(
        { error: "Payment was declined. Please try a different card." },
        { status: 422 },
      );
    }

    // Phases 1-3: Portal account + atomic transaction + session mint + side effects
    // ?add= handoff (2026-09-01): an authenticated portal client booking a second,
    // paid consult for a problem outside their existing matter's practice area.
    // The contact id is signed into the token, and the lead's email must still
    // match that contact's — the token alone is not allowed to attach a matter to
    // someone else's profile. Anything short of both checks falls through to the
    // normal path, which creates a new contact. Never blocks a paid booking.
    let existingContactId: string | undefined;
    if (typeof additionalToken === "string" && additionalToken !== "") {
      const add = verifyWorkflowToken(additionalToken, "additional_intake");
      if (add.valid && add.contactId) {
        try {
          const c = await pool.query<{ id: string }>(
            "SELECT id FROM contacts WHERE id = $1 AND lower(email) = lower($2)",
            [add.contactId, lead.email],
          );
          if (c.rows.length > 0) {
            existingContactId = c.rows[0].id;
          } else {
            console.warn("[intake/payment] additional handoff email mismatch; new contact will be created");
          }
        } catch (err) {
          console.error("[intake/payment] additional handoff contact check failed:", err);
        }
      }
    }

    const result = await runPostPayment(lead, charge.id, amountCents, feeType, {
      ...(existingContactId ? { existingContactId } : {}),
    });

    // The temp password is NEVER placed in the body (P0.1/P0.2). redirectTo tells
    // the client where to go in-session; null means the session mint was
    // unavailable and the client shows the graceful completion page (P0.8).
    const res = NextResponse.json({
      success: true,
      // The amount actually charged, in cents. Returned so the browser can
      // report an accurate conversion value to the OpenAI Ads pixel instead
      // of hardcoding a fee that changes with firm settings and with the
      // emergency tier. Not sensitive: it is the amount the payer just paid.
      amountCents,
      matterId: result.matterId,
      internalNumber: result.internalNumber,
      paymentId: result.paymentId,
      appointmentId: result.appointmentId,
      accountCreated: result.accountCreated,
      redirectTo: result.redirectTo,
    });
    // Direct-mint (returning self-set) path returns its signed session cookie here;
    // the sign-in path is already flushed onto this response by nextCookies().
    for (const cookie of result.sessionSetCookies) {
      res.headers.append("Set-Cookie", cookie);
    }
    return res;
  } catch (err) {
    if (err instanceof LawPayError) {
      console.error(`[PAYMENT] LawPay error: ${err.message} (code=${err.code}, http=${err.httpStatus})`);
      return NextResponse.json(
        { error: err.message, code: err.code },
        { status: err.httpStatus >= 500 ? 502 : 422 },
      );
    }
    console.error("[PAYMENT] Unexpected error:", err);
    return NextResponse.json(
      { error: "Payment processing failed. Please try again." },
      { status: 500 },
    );
  }
}
