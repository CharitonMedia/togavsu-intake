import { NextRequest, NextResponse } from "next/server";
import { rateLimitAsync, getClientIP, RATE_LIMITS } from "@/lib/rate-limit";
import { validateTriageBody } from "@/lib/validation";
import { updateTriageLead } from "@/lib/leads";
import { verifyWorkflowToken, extractWorkflowToken, createWorkflowToken } from "@/lib/workflow-token";

/**
 * POST /api/intake/triage  (PRD Stage 2 — triage -> leads update)
 *
 * Verifies the inbound workflow token has step='triage' (403 on off-step or
 * tampered), updates the SAME lead (by the token's leadId) with practice area +
 * matter types, and issues the next-step token with step='booking' (Stage 3 is
 * appointment self-booking). NO matter/contact write. Rate-limited per IP.
 *
 * Body: { workflowToken, practiceArea, matterTypes? }  (token may also ride in
 *        an Authorization: Bearer header)
 * 200:  { leadId, practiceAreaSlug, matterTypes, workflowToken }
 */
export async function POST(request: NextRequest) {
  const ip = getClientIP(request);
  const rl = await rateLimitAsync(`triage:${ip}`, RATE_LIMITS.intake.limit, RATE_LIMITS.intake.windowMs);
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

  // Token is the authority for which lead this is. Required (the funnel threads
  // it from orientation); off-step or tampered -> 403.
  const token = extractWorkflowToken(request, body);
  if (!token) {
    return NextResponse.json({ error: "Missing workflow token" }, { status: 403 });
  }
  const verification = verifyWorkflowToken(token, "triage");
  if (!verification.valid || !verification.leadId) {
    return NextResponse.json({ error: verification.error || "Invalid workflow token" }, { status: 403 });
  }

  const validated = validateTriageBody(body);
  if (typeof validated === "string") {
    return NextResponse.json({ error: validated }, { status: 400 });
  }

  try {
    const lead = await updateTriageLead(
      verification.leadId,
      validated.practiceAreaSlug,
      validated.matterTypes,
    );
    if (!lead) {
      // No active pre_consultation lead for this id (already converted/expired,
      // or never existed). The token is valid but the lead is gone.
      return NextResponse.json({ error: "Lead not found or no longer active" }, { status: 410 });
    }

    const workflowToken = createWorkflowToken({
      leadId: lead.id,
      step: "booking",
      sub: verification.sub ?? "",
    });

    return NextResponse.json({
      leadId: lead.id,
      practiceAreaSlug: lead.practice_area_slug,
      matterTypes: lead.matter_types ?? [],
      workflowToken,
    });
  } catch (err: unknown) {
    console.error("[intake/triage] update failed:", err);
    return NextResponse.json({ error: "Failed to save your selection. Please try again." }, { status: 500 });
  }
}
