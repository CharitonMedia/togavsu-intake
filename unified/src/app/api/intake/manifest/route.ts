import { NextResponse } from "next/server";

/**
 * GET /api/intake/manifest  (agentic-booking-discovery P0.2)
 *
 * Machine-readable booking-discovery manifest for AI agents acting for a
 * prospective client. NLF-specific shape inspired by (not conformant to)
 * agenticbooking.org's Bookable pattern: Identity, Units, Fit, Evidence,
 * Answers, Actions.
 *
 * Already public: /api/intake is in middleware PUBLIC_PATHS and the match is
 * prefix-based, so this route needs no middleware change. No rate limit:
 * static content, cheap to serve (PRD P0.2).
 *
 * The `actions` block is documentation of the real routes under
 * src/app/api/intake/**; on any drift, the code wins and this file gets
 * corrected to match it.
 */

const MANIFEST = {
  identity: {
    name: "Nolan Law Firm LLC",
    attorney: "Patrick Nolan",
    address: "210 N. Elson St., Ste A, Kirksville, MO 63501",
    phone: "660.956.4502",
    jurisdiction: "Missouri only",
  },
  units: [
    {
      id: "standard_consultation",
      label: "Standard Consultation",
      feeUsd: 175,
      formats: ["in_person", "zoom", "telephone"],
    },
    {
      id: "emergency_consultation",
      label: "Emergency Consultation",
      feeUsd: 500,
      formats: ["in_person", "zoom", "telephone"],
    },
  ],
  fit: {
    practiceAreasServed: ["estate_planning", "family_law", "business", "other"],
    jurisdictionLimit: "Missouri only; the firm does not take matters outside Missouri.",
  },
  evidence: {
    firm: "https://nemolegal.com/okf/firm.md",
    attorney: "https://nemolegal.com/okf/patrick-nolan/index.md",
    byPracticeArea: {
      estate_planning: "https://nemolegal.com/okf/estate-planning/index.md",
      probate: "https://nemolegal.com/okf/probate-administration/index.md",
      guardianship: "https://nemolegal.com/okf/guardianship/index.md",
    },
  },
  answers: [
    {
      q: "What does a consultation cost?",
      a: "$175 for a standard consultation, $500 for an emergency same/next-day consultation.",
    },
    {
      q: "What states does the firm serve?",
      a: "Missouri only.",
    },
    {
      q: "What happens after I book?",
      a: "You pick a time and format, then pay the consultation fee to confirm. Payment must be completed by a human; it cannot be completed by an agent.",
    },
    {
      q: "What meeting formats are available?",
      a: "In-person, Zoom, or telephone, depending on the date chosen.",
    },
  ],
  actions: [
    {
      name: "check_availability",
      method: "GET",
      path: "/api/intake/slots?tier={standard|emergency}",
      auth: "none",
      rateLimit: "10/min/IP",
      returns: ["slots[] { date, startTime, endTime, durationMinutes, zoomOnly }"],
    },
    {
      name: "start_intake",
      method: "POST",
      path: "/api/intake",
      auth: "none",
      rateLimit: "5/min/IP",
      body: [
        "firstName",
        "lastName",
        "email",
        "phone?",
        "dob?",
        "practiceArea?",
        "matterTypes?",
        "situationBrief?",
        "referralSource?",
        "isEmergency?",
        "addressLine1?",
        "addressLine2?",
        "city?",
        "state?",
        "zip?",
        "opposingParty{fullName,dob?,address?} (required when practiceArea=family_law)",
        "tosAccepted:true",
      ],
      returns: ["leadId", "workflowToken(step=triage)"],
      note: "Set isEmergency:true to book an emergency consultation; the fee tier is fixed by this flag, not by the slot tier alone.",
    },
    {
      name: "set_practice_area",
      method: "POST",
      path: "/api/intake/triage",
      auth: "workflowToken(step=triage)",
      rateLimit: "5/min/IP",
      body: ["workflowToken", "practiceArea", "matterTypes?"],
      returns: ["leadId", "practiceAreaSlug", "matterTypes", "workflowToken(step=booking)"],
    },
    {
      name: "place_hold",
      method: "POST",
      path: "/api/intake/booking",
      auth: "workflowToken(step=booking)",
      rateLimit: "5/min/IP",
      body: [
        "workflowToken",
        "startTime",
        "durationMinutes",
        "meetingFormat",
        "priorityTier",
        "zoomOnly?",
      ],
      returns: [
        "leadId",
        "scheduledAt",
        "durationMinutes",
        "meetingFormat",
        "workflowToken(step=payment)",
      ],
      note: "startTime and durationMinutes must match a slot from check_availability; 409 if the slot is gone.",
    },
    {
      name: "complete_payment",
      method: "POST",
      path: "/api/intake/payment",
      auth: "workflowToken(step=payment)",
      rateLimit: "3/10min/IP",
      agentCallable: false,
      reason:
        "Requires an AffiniPay hosted-field card token, obtainable only inside a real browser session for PCI compliance. A human must complete this step. See resume_payment.",
    },
    {
      name: "resume_payment",
      method: "GET",
      path: "/intake?resume={workflowToken}",
      auth: "workflowToken(step=payment)",
      note: "Hands a human a link that opens the intake page already on the payment step, pre-filled. The step=payment token expires 15 minutes after place_hold; after that the link falls back to the start of the funnel.",
    },
  ],
} as const;

// Static content; changes only when the firm's fee/practice-area config
// changes, so it is safe to cache hard (PRD P1.2).
export const dynamic = "force-static";

export function GET() {
  return NextResponse.json(MANIFEST, {
    headers: {
      "Cache-Control": "public, max-age=300, s-maxage=86400, stale-while-revalidate=604800",
    },
  });
}
