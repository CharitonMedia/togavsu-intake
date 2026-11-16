"use client";

import { useRef, useState, useEffect } from "react";
import { useRouter } from "next/navigation";
import { useFmt } from "@/lib/time-zone-context";
import Link from "next/link";
import { StaffCardFields, type StaffCardFieldsHandle } from "@/components/intake/StaffCardFields";

const PRACTICE_AREAS = [
  { slug: "estate_planning", label: "Estate Planning" },
  { slug: "family_law", label: "Family Law" },
  { slug: "criminal_defense", label: "Criminal Defense" },
  { slug: "civil_litigation", label: "Civil Litigation" },
  { slug: "business", label: "Business Law" },
  { slug: "administrative", label: "Administrative Law" },
  { slug: "veterans_law", label: "Veterans Law" },
  { slug: "guardianship", label: "Guardianship" },
  { slug: "other", label: "Other" },
];

const REFERRAL_SOURCES = [
  "Website", "Returning Client", "Referral", "Google", "Advertisement", "Other",
];

interface AvailableSlot {
  date: string;           // YYYY-MM-DD
  startTime: string;      // ISO
  endTime: string;        // ISO
  durationMinutes: number;
  zoomOnly: boolean;
}

// Duplicate-matter guard 409 payloads (from /api/staff-intake).
interface ContactCandidate { id: string; fullName: string | null; email: string | null }
interface ExistingMatter {
  id: string;
  internalNumber: string | null;
  name: string | null;
  lifecycleStatus: string | null;
  openedOn: string | null;
}
type GuardDialog =
  | { type: "ambiguous_contact"; candidates: ContactCandidate[] }
  | { type: "existing_matter"; matters: ExistingMatter[] }
  | null;

function formatSlotDate(dateStr: string): string {
  // dateStr is a firm-zone calendar day (YYYY-MM-DD); format it zone-invariantly
  const [year, month, day] = dateStr.split("-").map(Number);
  const d = new Date(Date.UTC(year, month - 1, day, 12, 0, 0));
  return d.toLocaleDateString("en-US", {
    timeZone: "UTC",
    weekday: "short",
    month: "short",
    day: "numeric",
  });
}


export default function NewPhoneIntakePage() {
  const router = useRouter();
  // Slot times in the firm zone (firm_settings.timezone)
  const { fmtTime: formatSlotTime } = useFmt();
  const [firstName, setFirstName] = useState("");
  const [lastName, setLastName] = useState("");
  const [email, setEmail] = useState("");
  const [phone, setPhone] = useState("");
  const [practiceArea, setPracticeArea] = useState("estate_planning");
  const [referralSource, setReferralSource] = useState("Website");
  const [situationBrief, setSituationBrief] = useState("");
  const [emergency, setEmergency] = useState(false);
  const [paymentMethod, setPaymentMethod] = useState("lawpay_card");
  const [callNotes, setCallNotes] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  // Duplicate-matter guard: the active 409 dialog, and the contact the staffer
  // has already resolved (carried forward so an existing_matter 409 that follows
  // a contact pick resubmits with the chosen contactId).
  const [guardDialog, setGuardDialog] = useState<GuardDialog>(null);
  const [chosenContactId, setChosenContactId] = useState<string | null>(null);

  // Appointment state
  const [slots, setSlots] = useState<AvailableSlot[]>([]);
  const [selectedSlotStart, setSelectedSlotStart] = useState<string>("");
  const [selectedDuration, setSelectedDuration] = useState<number | null>(null);
  const [meetingFormat, setMeetingFormat] = useState<"in_person" | "zoom" | "telephone" | "">("");
  // True from the first render: the mount fetch below is already in flight.
  const [loadingSlots, setLoadingSlots] = useState(true);
  const [slotsError, setSlotsError] = useState("");
  const [selectedDate, setSelectedDate] = useState<string>("");

  const cardRef = useRef<StaffCardFieldsHandle>(null);
  // BUG-032: synchronous in-flight lock. `saving` state alone can't stop clicks
  // that land before React re-renders, and card tokenization is async, so the
  // lock is taken before getToken() and every exit path releases it.
  const submittingRef = useRef(false);
  const [cardReady, setCardReady] = useState(false);

  const consultFee = emergency ? 500 : 175;
  // A returning-client fee waiver and pro bono both produce a $0 intake.
  const isZeroFee = paymentMethod === "pro_bono" || paymentMethod === "waived";

  // Fetch availability when component mounts or emergency changes. The picker
  // reset for an emergency change happens in handleEmergencyChange(); on mount
  // those fields are already in their initial state.
  useEffect(() => {
    const tier = emergency ? "emergency" : "standard";
    fetch(`/api/staff-intake/availability?tier=${tier}`)
      .then((res) => {
        if (!res.ok) throw new Error(`Server returned ${res.status}`);
        return res.json();
      })
      .then((data: { slots: AvailableSlot[] }) => {
        setSlots(data.slots ?? []);
        setLoadingSlots(false);
      })
      .catch((err) => {
        setSlotsError(err instanceof Error ? err.message : "Could not load available times.");
        setSlots([]);
        setLoadingSlots(false);
      });
  }, [emergency]);

  // Group slots by date
  const slotsByDate = slots.reduce<Record<string, AvailableSlot[]>>((acc, slot) => {
    if (!acc[slot.date]) acc[slot.date] = [];
    acc[slot.date].push(slot);
    return acc;
  }, {});
  const availableDates = Object.keys(slotsByDate).sort();

  // The slot object for the currently selected start time
  const selectedSlotObj = slots.find((s) => s.startTime === selectedSlotStart) ?? null;
  const selectedIsZoomOnly = selectedSlotObj?.zoomOnly === true;

  function handleEmergencyChange(next: boolean) {
    setEmergency(next);
    setLoadingSlots(true);
    setSlotsError("");
    setSelectedSlotStart("");
    setSelectedDuration(null);
    setMeetingFormat("");
    setSelectedDate("");
  }

  function handleDateSelect(date: string) {
    setSelectedDate(date);
    setSelectedSlotStart("");
    setSelectedDuration(null);
    setMeetingFormat("");
  }

  function handleTimeSelect(slot: AvailableSlot) {
    setSelectedSlotStart(slot.startTime);
    setSelectedDuration(slot.durationMinutes);
    // If zoomOnly, clear in_person; otherwise default to in_person
    if (slot.zoomOnly) {
      if (meetingFormat === "in_person") setMeetingFormat("");
    } else {
      setMeetingFormat("in_person");
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setError("");
    if (!firstName || !lastName || !email || !phone) {
      setError("Caller information is required.");
      return;
    }

    if (!selectedSlotStart || !meetingFormat) {
      setError("Pick an appointment time and meeting format before submitting.");
      return;
    }

    if (paymentMethod === "lawpay_card" && !cardReady) {
      setError("Card fields are still loading. Wait a moment, then try again.");
      return;
    }

    // Fresh submit: clear any prior guard resolution.
    setChosenContactId(null);
    setGuardDialog(null);
    await doSubmit({});
  }

  // Posts the intake, optionally with duplicate-matter-guard overrides
  // (contactId / forceNewContact / attachToMatterId / forceNewMatter). A fresh
  // card token is read each attempt: the guard 409s fire BEFORE any charge, so
  // there is no double-charge risk, and the AffiniPay hosted field re-tokenizes.
  async function doSubmit(overrides: {
    contactId?: string;
    forceNewContact?: boolean;
    attachToMatterId?: string;
    forceNewMatter?: boolean;
  }) {
    if (submittingRef.current) return;
    submittingRef.current = true;
    setSaving(true);
    setError("");

    let paymentToken: string | undefined;
    if (paymentMethod === "lawpay_card") {
      try {
        paymentToken = await cardRef.current!.getToken();
      } catch (err) {
        submittingRef.current = false;
        setSaving(false);
        setError(err instanceof Error ? err.message : "Could not read the card. Check the number, expiration, and CVV.");
        return;
      }
    }

    let res: Response;
    try {
      res = await fetch("/api/staff-intake", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        firstName, lastName, email, phone,
        practiceArea, referralSource, situationBrief, emergency,
        paymentMethod,
        paymentToken,
        paymentAmount: isZeroFee ? "0" : String(consultFee),
        callNotes,
        scheduledAt: selectedSlotStart,
        durationMinutes: selectedDuration,
        meetingFormat,
        ...overrides,
      }),
    });
    } catch {
      submittingRef.current = false;
      setSaving(false);
      setError("Could not reach the server. Check the connection before trying again; the card may or may not have been charged.");
      return;
    }

    if (res.ok) {
      const data = await res.json();
      router.push(`/matters/${data.matterId}/design-sheet`);
      return;
    }

    const data = await res.json().catch(() => ({}));
    submittingRef.current = false;
    setSaving(false);
    if (res.status === 409 && data.error === "ambiguous_contact") {
      setGuardDialog({ type: "ambiguous_contact", candidates: data.candidates ?? [] });
    } else if (res.status === 409 && data.error === "existing_matter") {
      setGuardDialog({ type: "existing_matter", matters: data.matters ?? [] });
    } else {
      setError(data.error || "Failed to create intake.");
    }
  }

  // ── Duplicate-matter guard resolutions ──────────────────────────────────
  function resolveWithContact(contactId: string) {
    setChosenContactId(contactId);
    setGuardDialog(null);
    void doSubmit({ contactId });
  }
  function resolveNewPerson() {
    setChosenContactId(null);
    setGuardDialog(null);
    void doSubmit({ forceNewContact: true });
  }
  function resolveAttachMatter(matterId: string) {
    setGuardDialog(null);
    void doSubmit({ ...(chosenContactId ? { contactId: chosenContactId } : {}), attachToMatterId: matterId });
  }
  function resolveForceNewMatter() {
    setGuardDialog(null);
    void doSubmit({ ...(chosenContactId ? { contactId: chosenContactId } : {}), forceNewMatter: true });
  }

  return (
    <div style={{ minHeight: "100vh", background: "var(--stone-50)", padding: "24px 28px 40px" }}>
      <div style={{ maxWidth: 900, margin: "0 auto" }}>
        <div style={{ fontSize: 12, color: "var(--stone-600)", marginBottom: 12 }}>
          <Link href="/home" style={{ color: "var(--copper-600)", textDecoration: "none" }}>Home</Link>
          <span style={{ margin: "0 6px" }}>›</span>
          <Link href="/intake" style={{ color: "var(--copper-600)", textDecoration: "none" }}>Intake Admin</Link>
          <span style={{ margin: "0 6px" }}>›</span>
          <span>New Phone Intake</span>
        </div>

        <h1 style={{ fontFamily: "var(--app-font-display)", fontSize: 22, fontWeight: 600, color: "var(--stone-950)", marginBottom: 6 }}>
          New Phone Intake
        </h1>
        <div style={{ fontSize: 13, color: "var(--stone-600)", marginBottom: 24 }}>
          Capture caller info, book the consult, log payment, create their portal account. <b>One form, one submit.</b>
        </div>

        {error && (
          <div style={{ background: "var(--copper-50)", border: "1px solid var(--copper-100)", borderRadius: 6, padding: "10px 14px", fontSize: 13, color: "var(--copper-800)", marginBottom: 16 }}>
            {error}
          </div>
        )}

        <div style={{ display: "grid", gridTemplateColumns: "1fr 320px", gap: 20 }}>
          <form onSubmit={handleSubmit}>
            {/* Section 1: Caller info */}
            <Section num={1} label="Caller Information">
              <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
                <Field label="First Name" required>
                  <input type="text" value={firstName} onChange={(e) => setFirstName(e.target.value)} required />
                </Field>
                <Field label="Last Name" required>
                  <input type="text" value={lastName} onChange={(e) => setLastName(e.target.value)} required />
                </Field>
              </div>
              <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12, marginTop: 12 }}>
                <Field label="Email" required>
                  <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} required />
                </Field>
                <Field label="Phone" required>
                  <input type="tel" value={phone} onChange={(e) => setPhone(e.target.value)} required />
                </Field>
              </div>
            </Section>

            {/* Section 2: Matter details */}
            <Section num={2} label="Matter Details">
              <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
                <Field label="Practice Area" required>
                  <select value={practiceArea} onChange={(e) => setPracticeArea(e.target.value)}>
                    {PRACTICE_AREAS.map((pa) => (
                      <option key={pa.slug} value={pa.slug}>{pa.label}</option>
                    ))}
                  </select>
                </Field>
                <Field label="Referral Source" required>
                  <select value={referralSource} onChange={(e) => setReferralSource(e.target.value)}>
                    {REFERRAL_SOURCES.map((rs) => (
                      <option key={rs} value={rs}>{rs}</option>
                    ))}
                  </select>
                </Field>
              </div>
              <Field label="Brief situation" style={{ marginTop: 12 }}>
                <textarea
                  value={situationBrief}
                  onChange={(e) => setSituationBrief(e.target.value)}
                  placeholder="Brief description of why the caller is reaching out"
                  style={{ minHeight: 80 }}
                  maxLength={500}
                />
                <div style={{ fontSize: 11, color: "var(--stone-400)", marginTop: 2 }}>{situationBrief.length} / 500</div>
              </Field>
              <div style={{ display: "flex", alignItems: "center", gap: 8, marginTop: 12, padding: "8px 10px", background: "var(--stone-50)", borderRadius: 4 }}>
                <input type="checkbox" id="emergency" checked={emergency} onChange={(e) => handleEmergencyChange(e.target.checked)} />
                <label htmlFor="emergency" style={{ fontSize: 13, color: "var(--stone-800)" }}>Emergency (within 4 days, $500)</label>
              </div>
            </Section>

            {/* Section 3: Appointment */}
            <Section num={3} label="Appointment">
              {loadingSlots && (
                <div style={{ fontSize: 13, color: "var(--stone-600)", padding: "8px 0" }}>Loading available times...</div>
              )}

              {!loadingSlots && slotsError && (
                <div style={{ fontSize: 13, color: "var(--copper-800)", padding: "8px 0" }}>{slotsError}</div>
              )}

              {!loadingSlots && !slotsError && availableDates.length === 0 && (
                <div style={{ fontSize: 13, color: "var(--stone-600)", padding: "8px 0" }}>
                  No times available. Try toggling Emergency or check the calendar.
                </div>
              )}

              {!loadingSlots && !slotsError && availableDates.length > 0 && (
                <>
                  {/* Date chips */}
                  <div style={{ fontSize: 12, fontWeight: 500, color: "var(--stone-800)", marginBottom: 8 }}>Select a date</div>
                  <div style={{ display: "flex", flexWrap: "wrap", gap: 8, marginBottom: 16 }}>
                    {availableDates.map((date) => (
                      <button
                        key={date}
                        type="button"
                        onClick={() => handleDateSelect(date)}
                        style={{
                          padding: "6px 14px",
                          fontSize: 12,
                          fontWeight: 500,
                          border: "1px solid " + (selectedDate === date ? "var(--copper-600)" : "var(--stone-200)"),
                          borderRadius: 6,
                          background: selectedDate === date ? "var(--copper-50)" : "white",
                          color: selectedDate === date ? "var(--copper-800)" : "var(--stone-800)",
                          cursor: "pointer",
                        }}
                      >
                        {formatSlotDate(date)}
                      </button>
                    ))}
                  </div>

                  {/* Time slots for selected date */}
                  {selectedDate && (
                    <>
                      <div style={{ fontSize: 12, fontWeight: 500, color: "var(--stone-800)", marginBottom: 8 }}>Select a time</div>
                      <div style={{ display: "flex", flexWrap: "wrap", gap: 8, marginBottom: 16 }}>
                        {(slotsByDate[selectedDate] ?? []).map((slot) => (
                          <button
                            key={slot.startTime}
                            type="button"
                            onClick={() => handleTimeSelect(slot)}
                            style={{
                              padding: "6px 14px",
                              fontSize: 12,
                              fontWeight: 500,
                              border: "1px solid " + (selectedSlotStart === slot.startTime ? "var(--copper-600)" : "var(--stone-200)"),
                              borderRadius: 6,
                              background: selectedSlotStart === slot.startTime ? "var(--copper-50)" : "white",
                              color: selectedSlotStart === slot.startTime ? "var(--copper-800)" : "var(--stone-800)",
                              cursor: "pointer",
                            }}
                          >
                            {formatSlotTime(slot.startTime)} ({slot.durationMinutes} min)
                          </button>
                        ))}
                      </div>
                    </>
                  )}

                  {/* Meeting format */}
                  {selectedSlotStart && (
                    <>
                      <div style={{ fontSize: 12, fontWeight: 500, color: "var(--stone-800)", marginBottom: 8 }}>Meeting format</div>
                      {selectedIsZoomOnly && (
                        <div style={{ fontSize: 12, color: "var(--stone-600)", marginBottom: 8 }}>
                          This date is Zoom/Telephone only.
                        </div>
                      )}
                      <div style={{ display: "flex", gap: 8, marginBottom: 14 }}>
                        {[
                          { value: "in_person" as const, label: "In-Person" },
                          { value: "zoom" as const, label: "Zoom" },
                          { value: "telephone" as const, label: "Telephone" },
                        ].map((fmt) => {
                          const disabled = fmt.value === "in_person" && selectedIsZoomOnly;
                          return (
                            <button
                              key={fmt.value}
                              type="button"
                              disabled={disabled}
                              onClick={() => !disabled && setMeetingFormat(fmt.value)}
                              style={{
                                padding: "6px 14px",
                                fontSize: 12,
                                fontWeight: 500,
                                border: "1px solid " + (meetingFormat === fmt.value ? "var(--copper-600)" : "var(--stone-200)"),
                                borderRadius: 6,
                                background: meetingFormat === fmt.value ? "var(--copper-50)" : "white",
                                color: disabled ? "var(--stone-400)" : meetingFormat === fmt.value ? "var(--copper-800)" : "var(--stone-800)",
                                cursor: disabled ? "not-allowed" : "pointer",
                                opacity: disabled ? 0.5 : 1,
                              }}
                            >
                              {fmt.label}
                            </button>
                          );
                        })}
                      </div>
                    </>
                  )}

                  {/* Selection summary */}
                  {selectedSlotStart && meetingFormat && (
                    <div style={{ display: "flex", alignItems: "center", gap: 8, padding: "10px 12px", background: "var(--stone-50)", border: "1px solid var(--stone-200)", borderRadius: 6, fontSize: 13, color: "var(--stone-800)" }}>
                      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="var(--copper-600)" strokeWidth="2.5"><path d="M5 13l4 4L19 7" /></svg>
                      <span>
                        {formatSlotDate(selectedDate)}, {formatSlotTime(selectedSlotStart)} ({selectedDuration} min) &mdash; {meetingFormat === "in_person" ? "In-Person" : meetingFormat === "zoom" ? "Zoom" : "Telephone"}
                      </span>
                    </div>
                  )}
                </>
              )}
            </Section>

            {/* Section 4: Payment */}
            <Section num={4} label="Payment">
              <div style={{ display: "flex", gap: 8, marginBottom: 14 }}>
                {[
                  { value: "lawpay_card", label: "Credit Card" },
                  { value: "check", label: "Check" },
                  { value: "cash", label: "Cash" },
                  { value: "waived", label: "No Consult Fee (Returning Client)" },
                  { value: "pro_bono", label: "Pro Bono" },
                ].map((m) => (
                  <button
                    key={m.value}
                    type="button"
                    onClick={() => setPaymentMethod(m.value)}
                    style={{
                      padding: "6px 14px",
                      fontSize: 12,
                      fontWeight: 500,
                      border: "1px solid " + (paymentMethod === m.value ? "var(--copper-600)" : "var(--stone-200)"),
                      borderRadius: 6,
                      background: paymentMethod === m.value ? "var(--copper-50)" : "white",
                      color: paymentMethod === m.value ? "var(--copper-800)" : "var(--stone-800)",
                      cursor: "pointer",
                    }}
                  >
                    {m.label}
                  </button>
                ))}
              </div>
              <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", padding: "10px 14px", background: "var(--stone-50)", borderRadius: 6, marginBottom: 14 }}>
                <span style={{ fontSize: 13, color: "var(--stone-800)" }}>
                  {emergency ? "Emergency Consultation" : "Standard Consultation"}
                </span>
                <span style={{ fontFamily: "var(--app-font-display)", fontSize: 18, fontWeight: 600, color: "var(--stone-950)" }}>
                  {isZeroFee ? "$0.00" : `$${consultFee}.00`}
                </span>
              </div>
              {paymentMethod === "lawpay_card" && (
                <StaffCardFields
                  ref={cardRef}
                  name={`${firstName} ${lastName}`.trim()}
                  email={email}
                  onReadyChange={setCardReady}
                />
              )}
              {paymentMethod === "check" && (
                <div style={{ fontSize: 12, color: "var(--stone-600)" }}>Record the check payment; no card is charged.</div>
              )}
              {paymentMethod === "cash" && (
                <div style={{ fontSize: 12, color: "var(--stone-600)" }}>Record the cash payment; no card is charged.</div>
              )}
              {paymentMethod === "waived" && (
                <div style={{ fontSize: 12, color: "var(--stone-600)" }}>Returning client; consultation fee waived. A $0 payment is recorded on the matter for the audit trail; no card is charged.</div>
              )}
              {paymentMethod === "pro_bono" && (
                <div style={{ fontSize: 12, color: "var(--stone-600)" }}>Pro bono: no charge recorded.</div>
              )}
            </Section>

            {/* Submit */}
            <div style={{ marginTop: 20 }}>
              <button
                type="submit"
                disabled={saving || (paymentMethod === "lawpay_card" && !cardReady)}
                style={{
                  width: "100%",
                  padding: "12px 0",
                  fontSize: 14,
                  fontWeight: 600,
                  background: "var(--stone-950)",
                  color: "white",
                  border: "none",
                  borderRadius: 6,
                  cursor: saving || (paymentMethod === "lawpay_card" && !cardReady) ? "not-allowed" : "pointer",
                  opacity: saving || (paymentMethod === "lawpay_card" && !cardReady) ? 0.7 : 1,
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  gap: 8,
                }}
              >
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5"><path d="M5 13l4 4L19 7" /></svg>
                {saving ? "Creating..." : isZeroFee ? "Complete Intake (No Fee)" : `Complete Intake & Charge $${consultFee}.00`}
              </button>
              <div style={{ fontSize: 11, color: "var(--stone-400)", textAlign: "center", marginTop: 6 }}>
                Creates contact, matter, appointment, payment, and portal account in one transaction.
              </div>
            </div>
          </form>

          {/* Right column */}
          <div>
            <RightCard title="Call progress">
              {["Caller info captured", "Matter scoped", "Book appointment", "Take payment", "Submit and confirm"].map((step, i) => (
                <div key={step} style={{ display: "flex", alignItems: "center", gap: 8, padding: "6px 0", fontSize: 12 }}>
                  <span style={{ width: 20, height: 20, borderRadius: "50%", display: "grid", placeItems: "center", fontSize: 10, fontWeight: 600, background: "var(--stone-100)", color: "var(--stone-600)" }}>{i + 1}</span>
                  <span style={{ color: "var(--stone-800)" }}>{step}</span>
                </div>
              ))}
            </RightCard>
            <RightCard title="Call notes">
              <textarea
                value={callNotes}
                onChange={(e) => setCallNotes(e.target.value)}
                placeholder="Scratch notes while you're on the call. Saved as a matter note when you submit."
                style={{ minHeight: 120, fontSize: 12 }}
              />
              <div style={{ fontSize: 11, color: "var(--stone-400)", marginTop: 4 }}>Not visible to the client. Not visible on invoices.</div>
            </RightCard>
          </div>
        </div>
      </div>

      {guardDialog && (
        <GuardDialog
          dialog={guardDialog}
          saving={saving}
          onPickContact={resolveWithContact}
          onNewPerson={resolveNewPerson}
          onAttachMatter={resolveAttachMatter}
          onForceNewMatter={resolveForceNewMatter}
          onCancel={() => setGuardDialog(null)}
        />
      )}
    </div>
  );
}

function GuardDialog({
  dialog,
  saving,
  onPickContact,
  onNewPerson,
  onAttachMatter,
  onForceNewMatter,
  onCancel,
}: {
  dialog: NonNullable<GuardDialog>;
  saving: boolean;
  onPickContact: (contactId: string) => void;
  onNewPerson: () => void;
  onAttachMatter: (matterId: string) => void;
  onForceNewMatter: () => void;
  onCancel: () => void;
}) {
  const isContact = dialog.type === "ambiguous_contact";
  return (
    <div
      style={{
        position: "fixed", inset: 0, background: "rgba(0,0,0,0.4)",
        display: "grid", placeItems: "center", zIndex: 50, padding: 20,
      }}
      role="dialog"
      aria-modal="true"
    >
      <div style={{ background: "white", borderRadius: 10, maxWidth: 560, width: "100%", maxHeight: "85vh", overflow: "auto", boxShadow: "0 10px 40px rgba(0,0,0,0.25)" }}>
        <div style={{ padding: "18px 22px", borderBottom: "1px solid var(--stone-200)" }}>
          <h2 style={{ fontFamily: "var(--app-font-display)", fontSize: 18, fontWeight: 600, color: "var(--stone-950)", margin: 0 }}>
            {isContact ? "This caller may already be in the system" : "This client already has a matter here"}
          </h2>
          <p style={{ fontSize: 13, color: "var(--stone-600)", margin: "6px 0 0" }}>
            {isContact
              ? "More than one contact matches the email or phone you entered. Pick the right person, or create a new one. Nothing has been created yet."
              : "This client already has an open matter in this practice area. Add this consult to one of them, or deliberately create a separate matter. Nothing has been created yet."}
          </p>
        </div>

        <div style={{ padding: "14px 22px", display: "flex", flexDirection: "column", gap: 10 }}>
          {isContact
            ? (dialog.candidates.length === 0
                ? <div style={{ fontSize: 13, color: "var(--stone-600)" }}>No candidate details returned.</div>
                : dialog.candidates.map((c) => (
                    <button
                      key={c.id}
                      type="button"
                      disabled={saving}
                      onClick={() => onPickContact(c.id)}
                      style={rowBtnStyle(saving)}
                    >
                      <span style={{ fontWeight: 600, color: "var(--stone-950)" }}>{c.fullName || "(no name)"}</span>
                      <span style={{ fontSize: 12, color: "var(--stone-600)" }}>{c.email || "(no email)"}</span>
                    </button>
                  )))
            : (dialog.matters.length === 0
                ? <div style={{ fontSize: 13, color: "var(--stone-600)" }}>No matter details returned.</div>
                : dialog.matters.map((m) => (
                    <button
                      key={m.id}
                      type="button"
                      disabled={saving}
                      onClick={() => onAttachMatter(m.id)}
                      style={rowBtnStyle(saving)}
                    >
                      <span style={{ fontWeight: 600, color: "var(--stone-950)" }}>{m.name || "(unnamed matter)"}</span>
                      <span style={{ fontSize: 12, color: "var(--stone-600)" }}>
                        {m.internalNumber || "—"}
                        {m.lifecycleStatus ? ` · ${m.lifecycleStatus.replace(/_/g, " ")}` : ""}
                        {m.openedOn ? ` · opened ${m.openedOn}` : ""}
                      </span>
                    </button>
                  )))}
        </div>

        <div style={{ padding: "14px 22px", borderTop: "1px solid var(--stone-200)", display: "flex", gap: 10, justifyContent: "space-between", alignItems: "center" }}>
          <button type="button" onClick={onCancel} disabled={saving} style={{ fontSize: 13, color: "var(--stone-600)", background: "none", border: "none", cursor: saving ? "not-allowed" : "pointer" }}>
            Cancel
          </button>
          <button
            type="button"
            disabled={saving}
            onClick={isContact ? onNewPerson : onForceNewMatter}
            style={{ padding: "9px 16px", fontSize: 13, fontWeight: 600, borderRadius: 6, border: "1px solid var(--stone-300)", background: "white", color: "var(--stone-800)", cursor: saving ? "not-allowed" : "pointer", opacity: saving ? 0.7 : 1 }}
          >
            {saving ? "Working…" : isContact ? "None of these — create a new person" : "Create a separate matter anyway"}
          </button>
        </div>
      </div>
    </div>
  );
}

function rowBtnStyle(saving: boolean): React.CSSProperties {
  return {
    display: "flex", flexDirection: "column", alignItems: "flex-start", gap: 2,
    textAlign: "left", width: "100%", padding: "10px 14px",
    border: "1px solid var(--stone-200)", borderRadius: 6, background: "white",
    cursor: saving ? "not-allowed" : "pointer", opacity: saving ? 0.7 : 1,
  };
}

function Section({ num, label, children }: { num: number; label: string; children: React.ReactNode }) {
  return (
    <div style={{ marginBottom: 24, background: "white", border: "1px solid var(--stone-200)", borderRadius: 8, padding: "16px 18px" }}>
      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 14 }}>
        <span style={{ width: 22, height: 22, borderRadius: "50%", background: "var(--copper-600)", color: "white", display: "grid", placeItems: "center", fontSize: 11, fontWeight: 600 }}>{num}</span>
        <span style={{ fontSize: 14, fontWeight: 600, color: "var(--stone-950)" }}>{label}</span>
      </div>
      {children}
    </div>
  );
}

function Field({ label, required, children, style }: { label: string; required?: boolean; children: React.ReactNode; style?: React.CSSProperties }) {
  return (
    <div style={style}>
      <label style={{ display: "block", fontSize: 12, fontWeight: 500, color: "var(--stone-800)", marginBottom: 4 }}>
        {label}{required && <span style={{ color: "var(--copper-600)" }}>*</span>}
      </label>
      {children}
    </div>
  );
}

function RightCard({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section style={{ background: "white", border: "1px solid var(--stone-200)", borderRadius: 8, padding: "14px 16px", marginBottom: 14 }}>
      <h2 style={{ fontFamily: "var(--app-font-display)", fontSize: 14, fontWeight: 600, color: "var(--stone-950)", marginBottom: 10 }}>{title}</h2>
      {children}
    </section>
  );
}
