import { NextRequest, NextResponse } from "next/server";
import { rateLimitAsync, getClientIP, RATE_LIMITS } from "@/lib/rate-limit";
import { verifyWorkflowToken, extractWorkflowToken, createWorkflowToken } from "@/lib/workflow-token";
import { assertSlotStillAvailable } from "@/lib/booking/slots";
import { validateBookingInput, recordBookingOnLead } from "@/lib/booking/hold";

/**
 * POST /api/intake/booking  (PRD Stage 3 — transient appointment hold)
 *
 * Verifies `step=booking` token, re-checks slot availability (409 if gone),
 * creates a **tentative** Google Calendar event, stores the hold on the lead,
 * and issues a `step=payment` token. NO appointments row, NO matter.
 *
 * Body: { workflowToken, startTime, durationMinutes, meetingFormat, priorityTier, zoomOnly? }
 * 200:  { leadId, scheduledAt, meetingFormat, holdExpiresAt, gcalEventId, workflowToken }
 */
export async function POST(request: NextRequest) {
  const ip = getClientIP(request);
  const rl = await rateLimitAsync(`booking:${ip}`, RATE_LIMITS.intake.limit, RATE_LIMITS.intake.windowMs);
  if (!rl.allowed) {
    return NextResponse.json(
      { error: "Too many requests. Please try again later." },
      { status: 429, headers: { "Retry-After": String(Math.ceil((rl.resetAt - Date.now()) / 1000)) } },
    );
  }

  let body: Record<string, unknown>;
  try {
    body = await request.json();
  } catch {
    return NextResponse.json({ error: "Invalid JSON" }, { status: 400 });
  }

  // ── Token verification ──
  const token = extractWorkflowToken(request, body);
  if (!token) {
    return NextResponse.json({ error: "Missing workflow token" }, { status: 403 });
  }
  const verification = verifyWorkflowToken(token, "booking");
  if (!verification.valid || !verification.leadId) {
    return NextResponse.json({ error: verification.error || "Invalid workflow token" }, { status: 403 });
  }

  // ── Input validation ──
  const validated = validateBookingInput(body);
  if (!validated.ok) {
    return NextResponse.json({ error: validated.error }, { status: validated.status });
  }

  // ── Re-check slot availability (PRD: 409 if gone) ──
  try {
    const available = await assertSlotStillAvailable(
      validated.priorityTier,
      validated.start,
      validated.durationMinutes,
    );

    if (!available) {
      return NextResponse.json(
        { error: "That time slot is no longer available. Please pick another." },
        { status: 409 },
      );
    }
  } catch (err: unknown) {
    console.error("[intake/booking] slot check failed:", err);
    return NextResponse.json({ error: "Failed to verify slot availability" }, { status: 500 });
  }

  // No calendar hold: the chosen time is recorded on the lead only; the
  // confirmed event is created at conversion (post-payment). Avoids orphans.

  // ── Store hold on the lead ──
  try {
    const lead = await recordBookingOnLead(verification.leadId, validated);
    if (!lead) {
      return NextResponse.json({ error: "Lead not found or no longer active" }, { status: 410 });
    }

    // 15-minute TTL (agentic-booking-discovery P0.4): this token doubles as the
    // /intake?resume= link an agent hands to a human, and there is no
    // calendar-side hold between booking and payment, so the pay window stays
    // short. The browser funnel pays within the same submit, unaffected.
    const workflowToken = createWorkflowToken({
      leadId: lead.id,
      step: "payment",
      sub: verification.sub ?? "",
      expiresInMs: 15 * 60 * 1000,
    });

    return NextResponse.json({
      leadId: lead.id,
      scheduledAt: validated.start.toISOString(),
      durationMinutes: validated.durationMinutes,
      meetingFormat: validated.meetingFormat,
      workflowToken,
    });
  } catch (err: unknown) {
    console.error("[intake/booking] lead update failed:", err);
    return NextResponse.json({ error: "Failed to save your booking. Please try again." }, { status: 500 });
  }
}
