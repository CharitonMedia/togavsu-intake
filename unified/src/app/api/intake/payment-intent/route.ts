import { NextRequest, NextResponse } from "next/server";
import { getStripe } from "@/lib/stripe";
import { verifyWorkflowToken } from "@/lib/workflow-token";
import { getFirmSettings } from "@/lib/firm-settings";
import { pool } from "@/lib/db";

/**
 * Create the PaymentIntent for an intake consultation fee.
 *
 * Called at submit time, after the lead exists and the calendar hold is placed,
 * so the client secret is minted against a lead we can reconcile. The amount is
 * computed here from firm settings and the lead's emergency flag; a client-sent
 * amount is never trusted.
 */
export async function POST(req: NextRequest) {
  let body: { workflowToken?: string; feeType?: string };
  try {
    body = await req.json();
  } catch {
    return NextResponse.json({ error: "Invalid request" }, { status: 400 });
  }

  const { workflowToken, feeType } = body;
  if (!workflowToken || !feeType) {
    return NextResponse.json({ error: "Missing required fields" }, { status: 400 });
  }

  const tokenResult = verifyWorkflowToken(workflowToken, "payment");
  if (!tokenResult.valid || !tokenResult.leadId) {
    return NextResponse.json(
      { error: tokenResult.error ?? "Invalid or expired session" },
      { status: 403 },
    );
  }
  const leadId = tokenResult.leadId;

  const leadRes = await pool.query(
    `SELECT id, first_name, last_name, email, is_emergency, gcal_hold_expires_at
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

  if (lead.gcal_hold_expires_at && Date.now() > new Date(lead.gcal_hold_expires_at).getTime()) {
    return NextResponse.json(
      { error: "Your appointment hold has expired. Please start over and pick a new time." },
      { status: 410 },
    );
  }

  // Fee is authoritative here, matching /api/intake/payment exactly.
  const firm = await getFirmSettings();
  const standardCents = Math.round(Number(firm.defaultConsultFee) * 100) || 17500;
  const FEE_AMOUNTS: Record<string, number> = {
    standard_consultation: standardCents,
    emergency_consultation: 50000,
  };
  const amountCents = FEE_AMOUNTS[feeType];
  if (!amountCents) {
    return NextResponse.json({ error: "Invalid feeType" }, { status: 400 });
  }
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
    const stripe = getStripe();
    const intent = await stripe.paymentIntents.create({
      amount: amountCents,
      currency: "usd",
      // Must match the Elements config exactly. The browser collects card only;
      // an intent created with automatic payment methods cannot confirm those.
      // This also keeps Stripe Link off the intake form.
      payment_method_types: ["card"],
      description:
        feeType === "emergency_consultation"
          ? "Emergency consultation fee"
          : "Consultation fee",
      receipt_email: lead.email ?? undefined,
      metadata: {
        lead_id: String(lead.id),
        fee_type: feeType,
        client_name: `${lead.first_name ?? ""} ${lead.last_name ?? ""}`.trim(),
      },
    });

    return NextResponse.json({
      clientSecret: intent.client_secret,
      paymentIntentId: intent.id,
      amountCents,
    });
  } catch (err) {
    console.error("[STRIPE] PaymentIntent create failed:", err);
    return NextResponse.json(
      { error: "Could not start the payment. Please try again." },
      { status: 502 },
    );
  }
}
