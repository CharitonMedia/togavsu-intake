import { verifyWorkflowToken } from "@/lib/workflow-token";
import { pool } from "@/lib/db";
import { getFirmSettings, type FirmSettings } from "@/lib/firm-settings";
import IntakeClient, { type ResumeData, type AdditionalPrefill } from "./intake-client";

/**
 * /intake — server wrapper (agentic-booking-discovery P0.3).
 *
 * The funnel itself is the client component (intake-client.tsx, moved verbatim
 * from this file). This wrapper exists for one thing: the optional ?resume=
 * query param, a step=payment workflow token from place_hold that an agent
 * hands to a human. Token verification needs the server secret, so it happens
 * here, never client-side. Outcomes:
 *   - no param            -> normal funnel, byte-identical behavior
 *   - valid token + live pre_consultation lead with booking data
 *                         -> payment-only view, pre-filled (no re-entry)
 *   - invalid/expired/converted
 *                         -> normal funnel with a plain expiry message, never
 *                            a raw error page
 *
 * Also carries the P1.1 JSON-LD (schema.org LegalService/Offer mirror of
 * /api/intake/manifest) for engines that read structured data in-page.
 */

const EXPIRED_MESSAGE = "That booking link has expired. Please start over.";

// SEO structured data — firm identity and the standard consult price now come
// from firm_settings (Settings Phase 1.5). Emergency price stays fixed (out of
// scope). Built per-request in IntakePage so edits in Firm Settings flow through.
function buildJsonLd(firm: FirmSettings) {
  const streetAddress = [firm.addressLine1, firm.addressLine2].filter(Boolean).join(", ");
  return {
    "@context": "https://schema.org",
    "@type": "LegalService",
    name: firm.firmName,
    telephone: firm.phone,
    url: "https://intake.nemolegal.com/intake",
    address: {
      "@type": "PostalAddress",
      streetAddress,
      addressLocality: firm.city,
      addressRegion: firm.stateCode,
      postalCode: firm.zip,
      addressCountry: "US",
    },
    areaServed: { "@type": "State", name: "Missouri" },
    knowsAbout: ["Estate planning", "Probate", "Guardianship", "Family law", "Business law"],
    sameAs: ["https://nemolegal.com", "https://nemolegal.com/okf/"],
    makesOffer: [
      {
        "@type": "Offer",
        name: "Standard Consultation",
        price: firm.defaultConsultFee,
        priceCurrency: "USD",
        itemOffered: {
          "@type": "Service",
          name: "Standard legal consultation",
          serviceType: "Legal consultation",
          provider: { "@type": "Attorney", name: firm.attorneyName },
        },
      },
      {
        "@type": "Offer",
        name: "Emergency Consultation",
        price: "500.00",
        priceCurrency: "USD",
        itemOffered: {
          "@type": "Service",
          name: "Emergency (same or next day) legal consultation",
          serviceType: "Legal consultation",
          provider: { "@type": "Attorney", name: firm.attorneyName },
        },
      },
    ],
  };
}

/**
 * ?add= — the portal-to-funnel handoff (2026-09-01).
 *
 * An authenticated portal client told us in their questionnaire that they also
 * have a problem in another practice area, and clicked through to book a paid
 * consult for it. The token carries their contact id and the area they picked,
 * both signed. Loading their details here does two things: they do not retype
 * what the firm already has, and the token rides through to payment so the new
 * matter attaches to the client they already are instead of a second contact.
 *
 * An invalid or expired token is NOT an error: the funnel simply renders blank,
 * which is a working booking page. Nothing about this path may block a booking.
 */
async function loadAdditionalPrefill(token: string): Promise<AdditionalPrefill | null> {
  const v = verifyWorkflowToken(token, "additional_intake");
  if (!v.valid || !v.contactId) return null;

  try {
    const res = await pool.query(
      `SELECT c.first_name, c.last_name, c.email,
              (SELECT p.e164 FROM person_phone_numbers p
                WHERE p.contact_id = c.id AND p.is_current
                ORDER BY p.is_primary DESC LIMIT 1) AS phone
         FROM contacts c
        WHERE c.id = $1`,
      [v.contactId],
    );
    const c = res.rows[0];
    if (!c) return null;
    return {
      handoffToken: token,
      firstName: c.first_name ?? "",
      lastName: c.last_name ?? "",
      email: c.email ?? "",
      phone: c.phone ?? "",
      practiceArea: v.practiceArea ?? "",
    };
  } catch (err) {
    console.error("[intake/add] contact lookup failed:", err);
    return null;
  }
}

async function loadResume(token: string): Promise<ResumeData | null> {
  const verification = verifyWorkflowToken(token, "payment");
  if (!verification.valid || !verification.leadId) return null;

  try {
    const res = await pool.query(
      `SELECT first_name, last_name, email, scheduled_at, duration_minutes,
              meeting_format, is_emergency, address_line_1, zip
       FROM leads
       WHERE id = $1 AND lead_state = 'pre_consultation'`,
      [verification.leadId],
    );
    const lead = res.rows[0];
    if (!lead || !lead.scheduled_at || !lead.duration_minutes || !lead.meeting_format) {
      return null;
    }
    return {
      workflowToken: token,
      firstName: lead.first_name,
      lastName: lead.last_name,
      email: lead.email,
      scheduledAt: new Date(lead.scheduled_at).toISOString(),
      durationMinutes: lead.duration_minutes,
      meetingFormat: lead.meeting_format,
      isEmergency: !!lead.is_emergency,
      billingAddress1: lead.address_line_1 ?? "",
      billingZip: lead.zip ?? "",
    };
  } catch (err) {
    // Fail to the normal funnel with the plain message, never an error page.
    console.error("[intake/resume] lead lookup failed:", err);
    return null;
  }
}

export default async function IntakePage({
  searchParams,
}: {
  searchParams: Promise<{ resume?: string; add?: string }>;
}) {
  const { resume: resumeToken, add: addToken } = await searchParams;

  const firm = await getFirmSettings();
  const jsonLd = buildJsonLd(firm);
  // DB-failure fallback to 175 mirrors the payment route's 17500-cent fallback so the
  // displayed fee and the server-authoritative charge never diverge if settings are
  // unreadable. Under normal operation this reads firm_settings.default_consult_fee.
  const standardConsultFee = Number(firm.defaultConsultFee) || 175;

  let resume: ResumeData | undefined;
  let resumeNotice: string | undefined;
  if (typeof resumeToken === "string" && resumeToken !== "") {
    const loaded = await loadResume(resumeToken);
    if (loaded) {
      resume = loaded;
    } else {
      resumeNotice = EXPIRED_MESSAGE;
    }
  }

  let additional: AdditionalPrefill | undefined;
  if (typeof addToken === "string" && addToken !== "") {
    additional = (await loadAdditionalPrefill(addToken)) ?? undefined;
  }

  return (
    <>
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: JSON.stringify(jsonLd) }}
      />
      <IntakeClient
        resume={resume}
        resumeNotice={resumeNotice}
        standardConsultFee={standardConsultFee}
        additional={additional}
      />
    </>
  );
}
