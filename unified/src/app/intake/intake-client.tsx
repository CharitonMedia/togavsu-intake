"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { PRIVACY_POLICY, TERMS_OF_SERVICE, type LegalDoc } from "../../lib/legal-content";
import { useFmt, useTimeZone } from "@/lib/time-zone-context";
import { zoneAbbrIn } from "@/lib/format-datetime-core";
import { firmTimezoneLabel } from "@/lib/timezones";
import StripeCardSection, { type ConfirmFn } from "./StripeCardSection";

/**
 * Report a booked, paid consultation to the OpenAI Ads pixel.
 *
 * WHY HERE AND NOT ON THE SUCCESS SCREEN: the happy path almost never reaches
 * the "You're all set" screen. /api/intake/payment returns redirectTo and the
 * client does a full-page nav straight into the questionnaire, so a pixel call
 * rendered on that screen would only ever fire on the P0.8 no-session fallback
 * and would undercount nearly every real booking. This fires the moment the
 * server has verified the payment, before any redirect.
 *
 * appointment_scheduled is the standard event for a booked appointment and
 * takes the customer_action data shape. amount is an INTEGER IN CENTS, which
 * is what /api/intake/payment already charged, so an emergency consult or a
 * changed firm fee reports itself correctly with no edit here.
 *
 * paymentId is the event_id. It is the same identifier the server holds, so
 * when the Conversions API leg is added later the two reports deduplicate
 * instead of double counting.
 *
 * Guarded on window.oaiq: the pixel only mounts on the public intake segments,
 * and an ad blocker can remove it entirely. A missing pixel must never break a
 * paid booking, so every failure here is swallowed.
 */
function reportBookingConversion(d: {
  amountCents?: number;
  paymentId?: string | number;
}) {
  try {
    const oaiq = (window as unknown as { oaiq?: (...args: unknown[]) => void }).oaiq;
    if (!oaiq) return;
    oaiq(
      "measure",
      "appointment_scheduled",
      {
        type: "customer_action",
        ...(typeof d.amountCents === "number"
          ? { amount: d.amountCents, currency: "USD" }
          : {}),
      },
      d.paymentId ? { event_id: String(d.paymentId) } : {},
    );
  } catch {
    /* measurement must never break the booking */
  }
}

// ── Types ────────────────────────────────────────────────────────────────────

type MeetingFormat = "in_person" | "zoom" | "telephone";

interface SlotData {
  date: string;
  startTime: string;
  endTime: string;
  durationMinutes: number;
  zoomOnly: boolean;
}

const FORMAT_OPTIONS: { value: MeetingFormat; label: string }[] = [
  { value: "in_person", label: "In-Person" },
  { value: "zoom", label: "Zoom" },
  { value: "telephone", label: "Telephone" },
];

// Public funnel leads with the three primary practice areas, plus a catch-all
// for the remaining v3 areas (probate, guardianship, criminal, etc.). The finer
// matter-type triage now lives as the first step of the post-payment questionnaire.
const PRACTICE_CARDS: { slug: string; title: string; desc: string }[] = [
  { slug: "estate_planning", title: "Estate Planning", desc: "Wills, trusts, POA, healthcare directives" },
  { slug: "family_law", title: "Family Law", desc: "Divorce and family matters" },
  { slug: "business", title: "Business Law", desc: "Entity formation, contracts" },
  { slug: "other", title: "Something else", desc: "" },
];

const REFERRAL_OPTIONS = [
  "Online search",
  "Referral from a friend or family member",
  "Referral from another attorney",
  "Social media",
  "Returning client",
  "Other",
];

// ── Resume handoff (agentic-booking-discovery P0.3) ─────────────────────────
// When the server wrapper (page.tsx) verifies a step=payment ?resume= token,
// it passes the held booking here and the component renders a payment-only
// view: no re-entry of contact info, no slot picking, one pay action.

export interface ResumeData {
  workflowToken: string;
  firstName: string;
  lastName: string;
  email: string;
  scheduledAt: string; // ISO
  durationMinutes: number;
  meetingFormat: MeetingFormat;
  isEmergency: boolean;
  billingAddress1: string;
  billingZip: string;
}

/**
 * ?add= handoff from the client portal (2026-09-01).
 *
 * A portal client whose questionnaire pick landed in another practice area came
 * here to book a paid consult for that second problem. Their details are already
 * on file, so the funnel opens filled in, and `handoffToken` rides through to
 * /api/intake/payment so the new matter attaches to the SAME contact rather than
 * minting a duplicate.
 */
export interface AdditionalPrefill {
  handoffToken: string;
  firstName: string;
  lastName: string;
  email: string;
  phone: string;
  practiceArea: string;
}

interface IntakeClientProps {
  resume?: ResumeData;
  /** Set when a ?resume= token was present but invalid/expired: the normal
   *  funnel renders with this plain message at the top. */
  resumeNotice?: string;
  /** Standard consult fee (dollars) from firm_settings.default_consult_fee,
   *  passed by the server wrapper. The 175 default is only a DB-failure guard. */
  standardConsultFee?: number;
  /** Set when an authenticated portal client clicked through to book an
   *  additional, paid consultation. See AdditionalPrefill. */
  additional?: AdditionalPrefill;
}

// ── Page ───────────────────────────────────────────────────────────────────

export default function IntakeClient({ resume, resumeNotice, standardConsultFee = 175, additional }: IntakeClientProps = {}) {
  const { fmtWeekdayDate, fmtTime } = useFmt();
  const tz = useTimeZone();
  // Contact + orientation
  const [firstName, setFirstName] = useState(additional?.firstName ?? "");
  const [lastName, setLastName] = useState(additional?.lastName ?? "");
  const [email, setEmail] = useState(additional?.email ?? "");
  const [phone, setPhone] = useState(additional?.phone ?? "");
  const [dob, setDob] = useState("");
  const [address1, setAddress1] = useState("");
  const [city, setCity] = useState("");
  const [stateRegion, setStateRegion] = useState("MO");
  const [zip, setZip] = useState("");
  // Resume mode has no "entered above" address section, so billing state is
  // used directly, pre-filled from the lead the server wrapper loaded.
  const [useEnteredAddress, setUseEnteredAddress] = useState(!resume);
  const [billingName, setBillingName] = useState(
    resume ? `${resume.firstName} ${resume.lastName}`.trim() : "",
  );
  const [billingAddress1, setBillingAddress1] = useState(resume?.billingAddress1 ?? "");
  const [billingZip, setBillingZip] = useState(resume?.billingZip ?? "");
  const [practiceArea, setPracticeArea] = useState(additional?.practiceArea ?? "");
  const [situationBrief, setSituationBrief] = useState("");
  const [referralSource, setReferralSource] = useState(REFERRAL_OPTIONS[0]);
  // In resume mode the fee tier is fixed by the lead's stored flag (the payment
  // route validates feeType against it); the toggle is not rendered.
  const [isEmergency, setIsEmergency] = useState(resume?.isEmergency ?? false);
  const [consent, setConsent] = useState(false);

  // Opposing party (family law only)
  const [opName, setOpName] = useState("");
  const [opDob, setOpDob] = useState("");
  const [opAddress, setOpAddress] = useState("");
  const [opNameError, setOpNameError] = useState<string | null>(null);
  const [legalOpen, setLegalOpen] = useState(false);
  const [legalFocus, setLegalFocus] = useState<"privacy" | "terms" | null>(null);

  // Scheduling
  const [format, setFormat] = useState<MeetingFormat>("in_person");
  const [slots, setSlots] = useState<SlotData[]>([]);
  const [slotsLoading, setSlotsLoading] = useState(true);
  const [slotsError, setSlotsError] = useState<string | null>(null);
  const [selectedDate, setSelectedDate] = useState("");
  const [selectedSlot, setSelectedSlot] = useState<SlotData | null>(null);

  // Orchestration / payment
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [internalNumber, setInternalNumber] = useState<string | null>(null);



  const tier = isEmergency ? "emergency" : "standard";
  const feeAmount = isEmergency ? "$500.00" : `$${standardConsultFee.toFixed(2)}`;
  const feeLabel = isEmergency ? "Emergency consultation" : "Standard consultation";
  const feeType = isEmergency ? "emergency_consultation" : "standard_consultation";
  // Mirrors the server: emergency is fixed at $500, standard tracks firm settings.
  // Display only; /api/intake/payment-intent recomputes it authoritatively.
  const amountCents = isEmergency ? 50000 : Math.round(standardConsultFee * 100);
  const confirmRef = useRef<ConfirmFn | null>(null);
  const billingName_ = useEnteredAddress ? `${firstName} ${lastName}`.trim() : billingName.trim();
  const billingAddr_ = useEnteredAddress ? address1.trim() : billingAddress1.trim();
  const billingZip_ = useEnteredAddress ? zip.trim() : billingZip.trim();
  // The separate-billing block collects only street and ZIP, so city and state
  // come from the address entered above; Stripe rejects a partial address.
  const billingCity_ = city.trim();
  const billingState_ = stateRegion.trim();

  // Fetch availability on mount and whenever the priority tier changes.
  useEffect(() => {
    if (resume) return; // resume mode: the time is already held, no slot picking
    let active = true;
    // The loading/error/slot reset for a tier change happens in selectTier(); on
    // mount those are already the initial state.
    fetch(`/api/intake/slots?tier=${tier}`)
      .then((r) => r.json())
      .then((d) => {
        if (!active) return;
        setSlots(d.slots ?? []);
        setSlotsLoading(false);
      })
      .catch(() => {
        if (!active) return;
        setSlots([]);
        setSlotsError("Could not load available times. Please try again shortly.");
        setSlotsLoading(false);
      });
    return () => {
      active = false;
    };
  }, [tier, resume]);

  // Telephone and in-person exclude zoom-only slots.
  const filteredSlots = useMemo(
    () => (format === "zoom" ? slots : slots.filter((s) => !s.zoomOnly)),
    [slots, format],
  );

  const dateGroups = useMemo(() => {
    const groups: Record<string, SlotData[]> = {};
    for (const s of filteredSlots) (groups[s.date] ??= []).push(s);
    return groups;
  }, [filteredSlots]);

  const availableDates = useMemo(() => Object.keys(dateGroups).sort(), [dateGroups]);

  // Adjust state during render (React's "adjusting state when a prop changes"):
  // fall back to the first available date when the selection is empty or gone.
  if (availableDates.length > 0 && (!selectedDate || !availableDates.includes(selectedDate))) {
    setSelectedDate(availableDates[0]);
    setSelectedSlot(null);
  }

  // Priority tier change (the buttons below): reload availability and drop the
  // picked time. Re-clicking the current tier changes nothing, as before.
  function selectTier(emergency: boolean) {
    if (emergency === isEmergency) return;
    setIsEmergency(emergency);
    setSlotsLoading(true);
    setSlotsError(null);
    setSelectedSlot(null);
  }

  const slotsForDay = selectedDate ? (dateGroups[selectedDate] ?? []) : [];

  // Initialize AffiniPay hosted fields once the SDK loads.
  // AffiniPay hosted fields removed 2026-07-26. Card entry is now Stripe's
  // Payment Element, mounted in StripeCardSection; it accepts browser autofill.

  // One action: validate, create the lead, place the hold, charge. In order.
  async function onSubmit() {
    setError(null);
    setOpNameError(null);

    if (!firstName.trim() || !lastName.trim() || !email.trim() || !phone.trim()) {
      setError("Please add your name, email, and phone number.");
      return;
    }
    if (!address1.trim() || !zip.trim()) {
      setError("Please add your street address and ZIP code.");
      return;
    }
    if (!billingAddr_ || !billingZip_) {
      setError("Please add a billing street address and ZIP code.");
      return;
    }
    if (!consent) {
      setError("Please agree to the consent statement to continue.");
      return;
    }
    if (!selectedSlot) {
      setError("Please pick a day and time for your consultation.");
      return;
    }
    if (practiceArea === "family_law" && !opName.trim()) {
      setOpNameError("Please enter the other party's full name before continuing.");
      return;
    }
    if (!confirmRef.current) {
      setError("The payment form is still loading. Please wait a moment.");
      return;
    }

    setSubmitting(true);
    try {
      // 1. Create / upsert the lead.
      const r1 = await fetch("/api/intake", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          firstName,
          lastName,
          email,
          phone: phone || undefined,
          dob: dob || undefined,
          practiceArea: practiceArea || undefined,
          situationBrief: situationBrief || undefined,
          referralSource: referralSource || undefined,
          isEmergency,
          addressLine1: address1 || undefined,
          city: city || undefined,
          state: stateRegion || undefined,
          zip: zip || undefined,
          tosAccepted: consent,
          ...(practiceArea === "family_law"
            ? {
                opposingParty: {
                  fullName: opName.trim(),
                  dob: opDob || null,
                  address: opAddress.trim() || null,
                },
              }
            : {}),
        }),
      });
      const d1 = await r1.json();
      if (!r1.ok) {
        setError(d1?.error ?? "Something went wrong. Please try again.");
        return;
      }
      const leadId = d1.leadId;
      let token: string = d1.workflowToken;

      // 2. Triage step (issues the booking-step token). Matter type now lives in
      //    the post-payment questionnaire, so we pass the area only.
      const r2 = await fetch("/api/intake/triage", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          workflowToken: token,
          practiceArea: practiceArea || "other",
          matterTypes: [],
        }),
      });
      const d2 = await r2.json();
      if (!r2.ok) {
        setError(d2?.error ?? "Something went wrong. Please try again.");
        return;
      }
      token = d2.workflowToken;

      // 3. Place the calendar hold (issues the payment-step token).
      const r3 = await fetch("/api/intake/booking", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          workflowToken: token,
          startTime: selectedSlot.startTime,
          durationMinutes: selectedSlot.durationMinutes,
          meetingFormat: format,
          priorityTier: tier,
          zoomOnly: selectedSlot.zoomOnly,
        }),
      });
      const d3 = await r3.json();
      if (!r3.ok) {
        if (r3.status === 409) {
          setError("That time was just taken. Please pick another.");
          const refresh = await fetch(`/api/intake/slots?tier=${tier}`);
          const refreshData = await refresh.json();
          if (refreshData.slots) setSlots(refreshData.slots);
          setSelectedSlot(null);
        } else if (r3.status === 403 || r3.status === 410) {
          setError("Your session expired. Please refresh and try again.");
        } else {
          setError(d3?.error ?? "Could not reserve that time. Please try again.");
        }
        return;
      }
      token = d3.workflowToken;

      // 4. Confirm the card with Stripe. The intent is created only now, once
      //    the lead exists and the hold is placed, so it can be reconciled.
      const confirmToken = token;
      const confirmed = await confirmRef.current({
        billing: {
          name: billingName_,
          email: email.trim(),
          address1: billingAddr_,
          city: billingCity_,
          state: billingState_,
          postalCode: billingZip_,
        },
        async getClientSecret() {
          const ri = await fetch("/api/intake/payment-intent", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ workflowToken: confirmToken, feeType }),
          });
          const di = await ri.json();
          if (!ri.ok || !di.clientSecret) {
            throw new Error(di?.error ?? "Could not start the payment. Please try again.");
          }
          return di.clientSecret as string;
        },
      });
      if (confirmed.error || !confirmed.paymentIntentId) {
        setError(confirmed.error ?? "Payment failed. Please try again.");
        return;
      }

      // 5. Finalize: verify the payment server-side, then consolidate.
      const r4 = await fetch("/api/intake/payment", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          workflowToken: token,
          paymentIntentId: confirmed.paymentIntentId,
          feeType,
          // Attaches this matter to the portal client who came from their own
          // questionnaire, instead of creating a second contact for them.
          ...(additional ? { additionalToken: additional.handoffToken } : {}),
        }),
      });
      const d4 = await r4.json();
      if (!r4.ok) {
        setError(
          r4.status === 410
            ? "Your reserved time has expired. Please pick a time again."
            : (d4?.error ?? "Payment failed. Please try again."),
        );
        return;
      }

      reportBookingConversion(d4);

      void leadId;
      // In-flow session: the server minted a browser session and told us where to
      // go (set-password → questionnaire, or straight to the questionnaire for a
      // returning client). Full-page nav so the fresh session cookie is sent (P0.3).
      if (d4.redirectTo) {
        window.location.href = d4.redirectTo;
        return;
      }
      // No session (P0.8): show the completion page; a temp password was emailed.
      setInternalNumber(d4.internalNumber ?? "");
      window.scrollTo({ top: 0, behavior: "smooth" });
    } catch (err) {
      setError(
        err instanceof Error ? err.message : "Card validation failed. Please check your details.",
      );
    } finally {
      setSubmitting(false);
    }
  }

  // Resume mode: the hold already exists, so the only call is the payment leg,
  // authorized by the step=payment token from the resume link.
  async function onResumeSubmit() {
    if (!resume) return;
    setError(null);

    if (!billingName_ || !billingAddr_ || !billingZip_) {
      setError("Please add the name on the card, billing street address, and ZIP code.");
      return;
    }
    if (!confirmRef.current) {
      setError("The payment form is still loading. Please wait a moment.");
      return;
    }

    setSubmitting(true);
    try {
      const confirmed = await confirmRef.current({
        billing: {
          name: billingName_,
          email: resume.email,
          address1: billingAddr_,
          city: billingCity_,
          state: billingState_,
          postalCode: billingZip_,
        },
        async getClientSecret() {
          const ri = await fetch("/api/intake/payment-intent", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ workflowToken: resume.workflowToken, feeType }),
          });
          const di = await ri.json();
          if (!ri.ok || !di.clientSecret) {
            throw new Error(di?.error ?? "Could not start the payment. Please try again.");
          }
          return di.clientSecret as string;
        },
      });
      if (confirmed.error || !confirmed.paymentIntentId) {
        setError(confirmed.error ?? "Payment failed. Please try again.");
        return;
      }

      const r = await fetch("/api/intake/payment", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          workflowToken: resume.workflowToken,
          paymentIntentId: confirmed.paymentIntentId,
          feeType,
        }),
      });
      const d = await r.json();
      if (!r.ok) {
        if (r.status === 403 || r.status === 410) {
          setError("That booking link has expired. Please start over.");
        } else {
          setError(d?.error ?? "Payment failed. Please try again.");
        }
        return;
      }

      reportBookingConversion(d);

      if (d.redirectTo) {
        window.location.href = d.redirectTo;
        return;
      }
      setInternalNumber(d.internalNumber ?? "");
      window.scrollTo({ top: 0, behavior: "smooth" });
    } catch (err) {
      setError(
        err instanceof Error ? err.message : "Card validation failed. Please check your details.",
      );
    } finally {
      setSubmitting(false);
    }
  }

  // ── Success ────────────────────────────────────────────────────────────────
  if (internalNumber !== null) {
    return (
      <main className="min-h-screen bg-stone-50 px-4 py-20">
        <div className="mx-auto max-w-md text-center">
          <div className="mx-auto mb-5 flex h-14 w-14 items-center justify-center rounded-full bg-sage-50">
            <svg className="h-7 w-7 text-sage-800" fill="none" viewBox="0 0 24 24" strokeWidth={2.2} stroke="currentColor">
              <path strokeLinecap="round" strokeLinejoin="round" d="M4.5 12.75l6 6 9-13.5" />
            </svg>
          </div>
          <h1 className="font-display text-3xl text-stone-950">You&apos;re all set</h1>
          <p className="mt-3 text-stone-600">
            Your consultation is confirmed and your payment has been processed. We just emailed you a
            temporary password and a sign-in link so you can open your questionnaire before we meet.
          </p>
          <p className="mt-4">
            <a href="/sign-in" className="font-medium text-stone-900 underline">
              Sign in to your portal
            </a>
          </p>
          {internalNumber && (
            <p className="mt-3 text-sm text-stone-500">
              Matter reference:{" "}
              <span className="font-mono font-medium text-stone-700">{internalNumber}</span>
            </p>
          )}
        </div>
      </main>
    );
  }

  // ── Resume payment (agent handoff landed here with a valid hold) ───────────
  if (resume) {
    const whenLabel = `${fmtWeekdayDate(resume.scheduledAt)}, ${fmtTime(resume.scheduledAt)}`;
    const formatLabel =
      FORMAT_OPTIONS.find((o) => o.value === resume.meetingFormat)?.label ?? resume.meetingFormat;

    return (
      <main className="min-h-screen bg-stone-50">

        <header className="border-b border-stone-200 bg-stone-100 px-6 py-11">
          <div className="mx-auto max-w-2xl">
            <h1 className="font-display text-4xl leading-tight text-stone-950">
              Finish booking your consultation
            </h1>
            <p className="mt-3 max-w-xl text-stone-600">
              Hi {resume.firstName}, your time is being held. Pay the consultation fee below to
              confirm your appointment.
            </p>
          </div>
        </header>

        <div className="mx-auto max-w-2xl px-6">
          {/* Held booking summary */}
          <section className="border-b border-stone-200 py-9" data-testid="resume-summary">
            <h2 className="font-display text-2xl text-stone-950">Your held time</h2>
            <div className="mt-5 space-y-3 rounded-lg border border-stone-200 bg-white p-5">
              <div className="flex justify-between gap-4 text-sm">
                <span className="text-stone-500">Name</span>
                <span className="font-medium text-stone-800" data-testid="resume-name">
                  {resume.firstName} {resume.lastName}
                </span>
              </div>
              <div className="flex justify-between gap-4 text-sm">
                <span className="text-stone-500">When</span>
                <span className="font-medium text-stone-800" data-testid="resume-when">
                  {whenLabel} {zoneAbbrIn(tz, resume.scheduledAt)}
                </span>
              </div>
              <div className="flex justify-between gap-4 text-sm">
                <span className="text-stone-500">Format</span>
                <span className="font-medium text-stone-800" data-testid="resume-format">
                  {formatLabel}
                </span>
              </div>
            </div>
            <p className="mt-3 text-[12.5px] text-stone-500">
              This hold is short-lived. If the link stops working, you can start over and pick a
              time again.
            </p>
          </section>

          {/* Confirm & pay */}
          <section className="py-9">
            <h2 className="font-display text-2xl text-stone-950">Confirm &amp; pay</h2>
            <p className="mt-1.5 text-[12.5px] text-stone-400">
              Your consultation fee is collected before your appointment is set.
            </p>

            <div className="mt-6 space-y-6">
              <div className="flex items-center justify-between rounded-lg border border-stone-200 bg-white p-5">
                <div>
                  <p className="font-medium text-stone-800" data-testid="resume-fee-label">{feeLabel}</p>
                  <p className="mt-0.5 text-sm text-stone-500">Non-refundable consultation fee</p>
                </div>
                <p className="font-display text-xl font-semibold text-stone-950" data-testid="resume-fee-amount">{feeAmount}</p>
              </div>

              <div className="space-y-4">
                <Field label="Name on card" required>
                  <input className={inputClass} value={billingName} onChange={(e) => setBillingName(e.target.value)} placeholder="Jane Doe" />
                </Field>
                <Field label="Billing address" required>
                  <input className={inputClass} value={billingAddress1} onChange={(e) => setBillingAddress1(e.target.value)} placeholder="123 Main St" />
                </Field>
                <Field label="Billing ZIP code" required>
                  <input className={inputClass} value={billingZip} onChange={(e) => setBillingZip(e.target.value)} placeholder="63501" inputMode="numeric" />
                </Field>
              </div>

              <div className="space-y-4">
                <p className="label-caps">Payment details</p>
                <StripeCardSection amountCents={amountCents} confirmRef={confirmRef} />
              </div>

              {error && (
                <p className="rounded-md border border-coral-700/30 bg-copper-50 px-3 py-2.5 text-sm text-coral-700" data-testid="resume-error">
                  {error}
                </p>
              )}

              <button
                type="button"
                onClick={onResumeSubmit}
                disabled={submitting}
                data-testid="resume-pay-button"
                className="w-full rounded-lg bg-copper-600 px-4 py-3.5 text-[15px] font-semibold text-white transition hover:bg-copper-800 disabled:opacity-60"
              >
                {submitting ? "Processing..." : `Pay ${feeAmount} and confirm`}
              </button>
              <p className="text-center text-xs text-stone-400">
                Payments processed securely by Stripe.
              </p>
              <p className="text-center text-xs">
                <a href="/intake" className="text-copper-600 underline hover:text-copper-800">
                  Need a different time? Start over
                </a>
              </p>
            </div>
          </section>
        </div>
      </main>
    );
  }

  // ── Funnel (one continuous page) ─────────────────────────────────────────────
  return (
    <main className="min-h-screen bg-stone-50">

      {/* Hero */}
      <header className="border-b border-stone-200 bg-stone-100 px-6 py-11">
        <div className="mx-auto max-w-2xl">
          <span className="inline-flex items-center gap-2 rounded-full border border-sage-50 bg-sage-50 px-3 py-1.5 text-[12.5px] font-medium text-sage-800">
            <svg className="h-3.5 w-3.5" fill="none" viewBox="0 0 24 24" strokeWidth={2.4} stroke="currentColor">
              <path strokeLinecap="round" strokeLinejoin="round" d="M5 13l4 4L19 7" />
            </svg>
            Serving families across Missouri
          </span>
          <h1 className="font-display mt-4 text-4xl leading-tight text-stone-950">
            Schedule a consultation with Patrick Nolan
          </h1>
          <p className="mt-3 max-w-xl text-stone-600">
            Estate planning, family law, and legal services for Missouri families. Fill out the form
            below to get started.
          </p>
        </div>
      </header>

      <div className="mx-auto max-w-2xl px-6">
        {resumeNotice && (
          <p
            className="mt-6 rounded-md border border-copper-600/30 bg-copper-50 px-3 py-2.5 text-sm text-copper-800"
            data-testid="resume-notice"
          >
            {resumeNotice}
          </p>
        )}

        {/* What to expect */}
        <section className="border-b border-stone-200 py-9">
          <h2 className="font-display text-2xl text-stone-950">What to expect</h2>
          <ol className="mt-5 space-y-1">
            {[
              ["Fill out this form.", "Your name, contact info, and what you need help with."],
              ["Pick a time.", "Choose a consultation slot that works for you."],
              ["Pay the consultation fee.", `$${standardConsultFee}, collected before setting your appointment.`],
              ["Complete your questionnaire.", "Answer questions about your situation through our secure portal before we meet."],
              ["We meet.", "I review everything and we build a plan together."],
            ].map(([bold, rest], i) => (
              <li key={i} className="flex gap-3.5 py-2.5">
                <span className="flex h-6 w-6 flex-none items-center justify-center rounded-full border border-copper-100 text-xs font-semibold text-copper-600">
                  {i + 1}
                </span>
                <span className="pt-0.5 text-[14.5px]">
                  <b className="font-semibold text-stone-800">{bold}</b>{" "}
                  <span className="text-stone-500">{rest}</span>
                </span>
              </li>
            ))}
          </ol>
        </section>

        {/* Tell us about yourself */}
        <section className="border-b border-stone-200 py-9">
          <h2 className="font-display text-2xl text-stone-950">Tell us about yourself</h2>
          <p className="mt-1.5 text-[12.5px] text-stone-400">Fields marked with * are required.</p>

          <div className="mt-6 space-y-5">
            <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
              <Field label="First name" required>
                <input className={inputClass} value={firstName} onChange={(e) => setFirstName(e.target.value)} placeholder="Jane" />
              </Field>
              <Field label="Last name" required>
                <input className={inputClass} value={lastName} onChange={(e) => setLastName(e.target.value)} placeholder="Doe" />
              </Field>
            </div>

            <div className="grid grid-cols-1 gap-5 sm:grid-cols-3">
              <Field label="Email address" required>
                <input type="email" className={inputClass} value={email} onChange={(e) => setEmail(e.target.value)} placeholder="jane@example.com" />
              </Field>
              <Field label="Phone number" required>
                <input type="tel" className={inputClass} value={phone} onChange={(e) => setPhone(e.target.value)} placeholder="(555) 123-4567" />
              </Field>
              <Field label="Date of birth">
                <input type="date" className={inputClass} value={dob} onChange={(e) => setDob(e.target.value)} />
              </Field>
            </div>

            <Field label="Street address" required>
              <input className={inputClass} value={address1} onChange={(e) => setAddress1(e.target.value)} placeholder="123 Main St" />
            </Field>

            <div className="grid grid-cols-1 gap-5 sm:grid-cols-3">
              <Field label="City">
                <input className={inputClass} value={city} onChange={(e) => setCity(e.target.value)} placeholder="Kirksville" />
              </Field>
              <Field label="State">
                <input className={inputClass} value={stateRegion} onChange={(e) => setStateRegion(e.target.value)} placeholder="MO" />
              </Field>
              <Field label="ZIP code" required>
                <input className={inputClass} value={zip} onChange={(e) => setZip(e.target.value)} placeholder="63501" inputMode="numeric" />
              </Field>
            </div>

            <div>
              <span className="mb-2 block text-[12.5px] font-medium text-stone-600">
                What are you looking for help with?
              </span>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                {PRACTICE_CARDS.map((c) => {
                  const sel = practiceArea === c.slug;
                  return (
                    <button
                      key={c.slug}
                      type="button"
                      onClick={() => setPracticeArea(sel ? "" : c.slug)}
                      className={`rounded-lg border p-3.5 text-left transition ${
                        sel
                          ? "border-copper-600 bg-copper-50 ring-1 ring-copper-600"
                          : "border-stone-200 bg-white hover:border-stone-300"
                      }`}
                    >
                      <div className={`text-sm font-semibold ${sel ? "text-copper-800" : "text-stone-950"}`}>
                        {c.title}
                      </div>
                      {c.desc && (
                        <div className="mt-1 text-[11.5px] leading-snug text-stone-500">{c.desc}</div>
                      )}
                    </button>
                  );
                })}
              </div>
            </div>

            {practiceArea === "family_law" && (
              <div className="rounded-lg border border-stone-200 bg-white p-5 space-y-4">
                <div>
                  <p className="text-sm font-semibold text-stone-800 mb-1">Other party</p>
                  <p className="text-[12.5px] text-stone-500 leading-relaxed">
                    We ask for the other party so we can run a conflicts check. An attorney reviews this before your meeting; it does not create any relationship with that person.
                  </p>
                </div>
                <Field label="Full name" required>
                  <input
                    className={inputClass}
                    value={opName}
                    onChange={(e) => { setOpName(e.target.value); if (opNameError) setOpNameError(null); }}
                    placeholder="Jane Smith"
                  />
                  {opNameError && (
                    <p className="mt-1.5 text-xs text-red-600">{opNameError}</p>
                  )}
                </Field>
                <div className="grid grid-cols-1 gap-5 sm:grid-cols-2">
                  <Field label="Date of birth">
                    <input type="date" className={inputClass} value={opDob} onChange={(e) => setOpDob(e.target.value)} />
                  </Field>
                  <Field label="Address">
                    <input className={inputClass} value={opAddress} onChange={(e) => setOpAddress(e.target.value)} placeholder="123 Main St, City, MO" />
                  </Field>
                </div>
              </div>
            )}

            <Field label="In a sentence or two, what brings you in?">
              <textarea rows={4} className={inputClass} value={situationBrief} onChange={(e) => setSituationBrief(e.target.value)} placeholder="Brief description of your situation (optional)" />
            </Field>

            <Field label="How did you hear about us?">
              <select className={inputClass} value={referralSource} onChange={(e) => setReferralSource(e.target.value)}>
                {REFERRAL_OPTIONS.map((o) => (
                  <option key={o} value={o}>{o}</option>
                ))}
              </select>
            </Field>

            <div className="rounded-lg border border-stone-200 bg-white p-4">
              <p className="text-[13.5px] text-stone-700">
                Do you need to meet within the next few days? Emergency appointments carry additional
                charges.
              </p>
              <div className="mt-3 inline-flex overflow-hidden rounded-md border border-stone-200">
                <button
                  type="button"
                  onClick={() => selectTier(false)}
                  className={`px-6 py-1.5 text-[13.5px] transition ${!isEmergency ? "bg-stone-800 text-white" : "bg-white text-stone-600"}`}
                >
                  No
                </button>
                <button
                  type="button"
                  onClick={() => selectTier(true)}
                  className={`border-l border-stone-200 px-6 py-1.5 text-[13.5px] transition ${isEmergency ? "bg-stone-800 text-white" : "bg-white text-stone-600"}`}
                >
                  Yes
                </button>
              </div>
            </div>

            <label className="flex cursor-pointer items-start gap-3 rounded-lg border border-stone-200 bg-white p-4 text-[12.5px] leading-relaxed text-stone-600">
              <input type="checkbox" checked={consent} onChange={(e) => setConsent(e.target.checked)} className="mt-0.5 h-[15px] w-[15px] flex-none accent-copper-600" />
              <span>
                I understand that submitting this form does not create an attorney-client
                relationship. I consent to electronic communication and agree to the firm&apos;s{" "}
                <button type="button" onClick={(e) => { e.preventDefault(); e.stopPropagation(); setLegalFocus("privacy"); setLegalOpen(true); }} className="text-copper-600 underline hover:text-copper-800">Privacy Policy</button> and{" "}
                <button type="button" onClick={(e) => { e.preventDefault(); e.stopPropagation(); setLegalFocus("terms"); setLegalOpen(true); }} className="text-copper-600 underline hover:text-copper-800">Terms of Service</button>.
              </span>
            </label>
          </div>
        </section>

        {/* Pick a time */}
        <section className="border-b border-stone-200 py-9">
          <h2 className="font-display text-2xl text-stone-950">Pick a time</h2>
          <p className="mt-1.5 text-[12.5px] text-stone-400">
            All times are {firmTimezoneLabel(tz)} time ({tz}).
          </p>

          <div className="mt-6 space-y-6">
            <fieldset>
              <legend className="label-caps mb-2">Meeting format</legend>
              <div className="flex gap-3">
                {FORMAT_OPTIONS.map((opt) => (
                  <label
                    key={opt.value}
                    className={`flex-1 cursor-pointer rounded-md border px-3 py-2.5 text-center text-sm transition ${
                      format === opt.value
                        ? "border-copper-600 bg-copper-50 font-medium text-copper-800"
                        : "border-stone-200 bg-white text-stone-600 hover:border-stone-300"
                    }`}
                  >
                    <input type="radio" name="format" value={opt.value} checked={format === opt.value} onChange={() => { setFormat(opt.value); setSelectedSlot(null); }} className="sr-only" />
                    {opt.label}
                  </label>
                ))}
              </div>
            </fieldset>

            {slotsLoading && <p className="text-sm text-stone-500">Loading available times...</p>}
            {slotsError && (
              <p className="rounded-md border border-coral-700/30 bg-copper-50 px-3 py-2 text-sm text-coral-700">
                {slotsError}
              </p>
            )}

            {!slotsLoading && !slotsError && availableDates.length === 0 && (
              <p className="text-sm text-stone-500">
                No times are available for this format right now. Try a different format or check
                back later.
              </p>
            )}

            {!slotsLoading && availableDates.length > 0 && (
              <>
                <div>
                  <p className="label-caps mb-2">Day</p>
                  <div className="flex gap-2 overflow-x-auto pb-1">
                    {availableDates.map((d) => {
                      const dt = new Date(d + "T12:00:00");
                      const dayName = dt.toLocaleDateString("en-US", { weekday: "short", timeZone: "UTC" });
                      const monthDay = dt.toLocaleDateString("en-US", { month: "short", day: "numeric", timeZone: "UTC" });
                      return (
                        <button
                          key={d}
                          type="button"
                          onClick={() => { setSelectedDate(d); setSelectedSlot(null); }}
                          className={`shrink-0 rounded-md border px-3 py-2 text-center text-sm transition ${
                            selectedDate === d
                              ? "border-copper-600 bg-copper-50 font-medium text-copper-800"
                              : "border-stone-200 bg-white text-stone-600 hover:border-stone-300"
                          }`}
                        >
                          <div className="text-xs">{dayName}</div>
                          <div>{monthDay}</div>
                        </button>
                      );
                    })}
                  </div>
                </div>

                <div>
                  <p className="label-caps mb-2">Time</p>
                  <div className="grid grid-cols-3 gap-2 sm:grid-cols-4">
                    {slotsForDay.map((s) => {
                      const t = new Date(s.startTime);
                      const label = fmtTime(t);
                      const isSelected = selectedSlot?.startTime === s.startTime;
                      return (
                        <button
                          key={s.startTime}
                          type="button"
                          onClick={() => setSelectedSlot(s)}
                          className={`rounded-md border px-2 py-2.5 text-sm transition ${
                            isSelected
                              ? "border-copper-600 bg-copper-50 font-medium text-copper-800"
                              : "border-stone-200 bg-white text-stone-600 hover:border-stone-300"
                          }`}
                        >
                          {label}
                        </button>
                      );
                    })}
                  </div>
                </div>
              </>
            )}
          </div>
        </section>

        {/* Confirm & pay */}
        <section className="py-9">
          <h2 className="font-display text-2xl text-stone-950">Confirm &amp; pay</h2>
          <p className="mt-1.5 text-[12.5px] text-stone-400">
            Your consultation fee is collected before your appointment is set.
          </p>

          <div className="mt-6 space-y-6">
            <div className="flex items-center justify-between rounded-lg border border-stone-200 bg-white p-5">
              <div>
                <p className="font-medium text-stone-800">{feeLabel}</p>
                <p className="mt-0.5 text-sm text-stone-500">Non-refundable consultation fee</p>
              </div>
              <p className="font-display text-xl font-semibold text-stone-950">{feeAmount}</p>
            </div>

            {selectedSlot && (
              <div className="flex items-center gap-2 rounded-md border border-sage-50 bg-sage-50 px-3 py-2.5 text-[13px] text-sage-800">
                <svg className="h-4 w-4 flex-none" fill="none" viewBox="0 0 24 24" strokeWidth={2} stroke="currentColor">
                  <path strokeLinecap="round" strokeLinejoin="round" d="M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z" />
                </svg>
                <span>
                  Selected:{" "}
                  {`${fmtWeekdayDate(selectedSlot.startTime)}, ${fmtTime(selectedSlot.startTime)}`}{" "}
                  {zoneAbbrIn(tz, selectedSlot.startTime)}. We reserve it when you confirm below.
                </span>
              </div>
            )}

            <div className="space-y-4">
              <label className="flex items-start gap-2.5 text-[13.5px] text-stone-700">
                <input type="checkbox" className="mt-0.5" checked={useEnteredAddress} onChange={(e) => setUseEnteredAddress(e.target.checked)} />
                <span>Use the name and address I entered above for billing</span>
              </label>
              {!useEnteredAddress && (
                <div className="space-y-4 rounded-md border border-stone-200 bg-stone-50 p-4">
                  <Field label="Name on card" required>
                    <input className={inputClass} value={billingName} onChange={(e) => setBillingName(e.target.value)} placeholder="Jane Doe" />
                  </Field>
                  <Field label="Billing address" required>
                    <input className={inputClass} value={billingAddress1} onChange={(e) => setBillingAddress1(e.target.value)} placeholder="123 Main St" />
                  </Field>
                  <Field label="Billing ZIP code" required>
                    <input className={inputClass} value={billingZip} onChange={(e) => setBillingZip(e.target.value)} placeholder="63501" inputMode="numeric" />
                  </Field>
                </div>
              )}
            </div>

            <div className="space-y-4">
              <p className="label-caps">Payment details</p>
              <StripeCardSection amountCents={amountCents} confirmRef={confirmRef} />
            </div>

            {error && (
              <p className="rounded-md border border-coral-700/30 bg-copper-50 px-3 py-2.5 text-sm text-coral-700">
                {error}
              </p>
            )}

            <button
              type="button"
              onClick={onSubmit}
              disabled={submitting}
              className="w-full rounded-lg bg-copper-600 px-4 py-3.5 text-[15px] font-semibold text-white transition hover:bg-copper-800 disabled:opacity-60"
            >
              {submitting ? "Processing..." : `Pay ${feeAmount} and confirm`}
            </button>
            <p className="text-center text-xs text-stone-400">
              Payments processed securely by Stripe.
            </p>
          </div>
        </section>
      </div>
      {legalOpen && (
        <LegalModal
          docs={[PRIVACY_POLICY, TERMS_OF_SERVICE]}
          focus={legalFocus}
          onClose={() => setLegalOpen(false)}
          onApprove={() => { setConsent(true); setLegalOpen(false); }}
        />
      )}
    </main>
  );
}

// ── Shared ───────────────────────────────────────────────────────────────────

const inputClass =
  "w-full rounded-md border border-stone-200 bg-white px-3 py-2.5 text-sm text-stone-800 outline-none transition focus:border-copper-400 focus:ring-2 focus:ring-copper-50";

function Field({
  label,
  required,
  children,
}: {
  label: string;
  required?: boolean;
  children: React.ReactNode;
}) {
  return (
    <label className="block">
      <span className="mb-1.5 block text-[12.5px] font-medium text-stone-600">
        {label}
        {required && <span className="text-copper-600"> *</span>}
      </span>
      {children}
    </label>
  );
}


// ── Legal document modal (combined: both documents, one approval) ────────

function LegalModal({
  docs,
  focus,
  onClose,
  onApprove,
}: {
  docs: LegalDoc[];
  focus: "privacy" | "terms" | null;
  onClose: () => void;
  onApprove: () => void;
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onClose]);

  useEffect(() => {
    if (!focus) return;
    const el = document.getElementById(`legal-${focus}`);
    if (el) el.scrollIntoView({ behavior: "auto", block: "start" });
  }, [focus]);

  function renderBody(body: string) {
    return body.split("\n").map((line, i) => {
      const t = line.trim();
      if (!t) return null;
      if (t.startsWith("## "))
        return (
          <h4 key={i} className="mt-4 mb-1 font-semibold text-stone-900">
            {t.slice(3)}
          </h4>
        );
      if (t.startsWith("- "))
        return (
          <p key={i} className="ml-4 -indent-3">
            &bull; {t.slice(2)}
          </p>
        );
      return (
        <p key={i} className="mt-2">
          {t}
        </p>
      );
    });
  }

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-stone-950/40 p-4"
      onClick={onClose}
      role="dialog"
      aria-modal="true"
      aria-label="Privacy Policy and Terms of Service"
    >
      <div
        className="flex max-h-[85vh] w-full max-w-lg flex-col overflow-hidden rounded-xl bg-stone-50 shadow-xl"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between border-b border-stone-200 px-5 py-4">
          <h3 className="font-display text-lg text-stone-950">Privacy Policy &amp; Terms of Service</h3>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close"
            className="text-2xl leading-none text-stone-400 transition hover:text-stone-600"
          >
            &times;
          </button>
        </div>

        <div className="flex-1 overflow-y-auto px-5 py-5 text-[13.5px] leading-relaxed text-stone-700">
          {docs.map((doc, di) => {
            const anchor = doc.title.toLowerCase().includes("privacy") ? "legal-privacy" : "legal-terms";
            return (
              <section
                key={di}
                id={anchor}
                className={di > 0 ? "mt-8 border-t border-stone-200 pt-6" : ""}
              >
                <div className="mb-2">
                  <h3 className="font-display text-base text-stone-950">{doc.title}</h3>
                  {doc.updated && <p className="text-[11px] text-stone-400">Last updated {doc.updated}</p>}
                </div>
                {doc.pending && (
                  <p className="mb-3 rounded-md border border-coral-700/30 bg-copper-50 px-3 py-2 text-[12.5px] text-coral-700">
                    This document is a draft under firm review and is not yet final.
                  </p>
                )}
                {renderBody(doc.body)}
              </section>
            );
          })}
        </div>

        <div className="border-t border-stone-200 px-5 py-3">
          <button
            type="button"
            onClick={onApprove}
            className="w-full rounded-md bg-copper-600 px-4 py-2.5 text-sm font-medium text-white transition hover:bg-copper-800"
          >
            I have read and agree to both
          </button>
        </div>
      </div>
    </div>
  );
}
