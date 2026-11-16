import { NextRequest, NextResponse } from "next/server";
import { getFirmSettings } from "@/lib/firm-settings";
import { rateLimitAsync, getClientIP, RATE_LIMITS } from "@/lib/rate-limit";
import { validateOrientationBody } from "@/lib/validation";
import { upsertOrientationLead } from "@/lib/leads";
import { createWorkflowToken } from "@/lib/workflow-token";
import { TOS_VERSION } from "@/lib/legal-content";

/**
 * POST /api/intake  (PRD Stage 1 — orientation -> leads)
 *
 * Public, no-login. Writes exactly ONE `leads` row (lead_state='pre_consultation'),
 * upserting by email for return visitors. NO contacts/matters/matter_parties write
 * (no matter exists until consultation payment). Issues a signed workflow token
 * carrying leadId + step='triage'. Rate-limited per IP, mirroring the legacy
 * intake route (5/min).
 *
 * Body: { firstName, lastName, email, phone?, practiceArea?, matterTypes?,
 *         situationBrief?, referralSource?, isEmergency? }
 * 200:  { leadId, workflowToken }
 */
export async function POST(request: NextRequest) {
  const ip = getClientIP(request);
  const rl = await rateLimitAsync(`intake:${ip}`, RATE_LIMITS.intake.limit, RATE_LIMITS.intake.windowMs);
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

  await getFirmSettings(); // warm the firm-zone memo (DOB "not in the future" check)
  const validated = validateOrientationBody(body);
  if (typeof validated === "string") {
    return NextResponse.json({ error: validated }, { status: 400 });
  }

  if (body.tosAccepted !== true) {
    return NextResponse.json(
      { error: "You must agree to the Privacy Policy and Terms of Service." },
      { status: 400 },
    );
  }

  try {
    const lead = await upsertOrientationLead(validated, {
      version: TOS_VERSION,
      ip,
      userAgent: request.headers.get("user-agent"),
    });

    const workflowToken = createWorkflowToken({
      leadId: lead.id,
      step: "triage",
      sub: validated.email,
    });

    return NextResponse.json({ leadId: lead.id, workflowToken });
  } catch (err: unknown) {
    console.error("[intake] orientation write failed:", err);
    return NextResponse.json({ error: "Failed to save your information. Please try again." }, { status: 500 });
  }
}
