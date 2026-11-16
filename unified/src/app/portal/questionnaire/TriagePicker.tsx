"use client";

import { useState } from "react";
import { useRouter } from "next/navigation";

// Matter-type options per practice area. Each value is a triage alias that
// resolves to an engine track in src/questionnaire/definitions.
const OPTIONS_BY_AREA: Record<string, { value: string; label: string; desc?: string }[]> = {
  estate_planning: [
    { value: "estate_plan", label: "Will or Revocable Trust", desc: "General estate plan" },
    { value: "gun_trust", label: "Gun Trust", desc: "NFA / firearms trust" },
    { value: "special_needs_trust", label: "Special Needs Trust" },
    { value: "guardianship", label: "Guardianship" },
    { value: "not_sure", label: "I'm not sure yet" },
  ],
  family_law: [
    { value: "divorce", label: "Divorce or Dissolution" },
    { value: "modification", label: "Modification" },
    { value: "paternity", label: "Paternity" },
    { value: "not_sure_family", label: "I'm not sure yet" },
  ],
  business: [
    { value: "llc", label: "LLC Formation" },
    { value: "corp", label: "Corporation" },
    { value: "nonprofit", label: "Nonprofit" },
    { value: "contract", label: "Contract" },
    { value: "not_sure_business", label: "I'm not sure yet" },
  ],
};

// Practice-area chooser, shown first when the matter has no known area (or an
// unrecognized one). Once an area is chosen, its matter-type options render.
const AREAS: { key: string; label: string; desc: string }[] = [
  { key: "estate_planning", label: "Estate Planning", desc: "Wills, trusts, special needs, guardianship" },
  { key: "family_law", label: "Family Law", desc: "Divorce, modification, paternity" },
  { key: "business", label: "Business Law", desc: "LLC, corporation, nonprofit, contracts" },
];

export function TriagePicker({
  matterId,
  practiceArea,
}: {
  matterId: string;
  practiceArea: string | null;
}) {
  const router = useRouter();
  // If intake already resolved a known area, skip the area step. Otherwise the
  // client picks an area first, then its options.
  const presetArea = practiceArea && OPTIONS_BY_AREA[practiceArea] ? practiceArea : null;
  const [area, setArea] = useState<string | null>(presetArea);
  const [selected, setSelected] = useState<string[]>([]);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Set when the server answers that this pick is an ADDITIONAL concern on a free
  // veterans consult (BUG-017). Nothing has been written to the matter at this
  // point and nothing will be unless the client goes and books.
  const [additional, setAdditional] = useState<
    { consultType: string; bookingUrl: string } | null
  >(null);
  // Set when the client picked "I'm not sure yet" on a free veterans consult.
  // A veterans law consultation is required to be free by federal law, so
  // uncertainty is never sent to a paid booking; the call sorts it out.
  const [coveredAtConsult, setCoveredAtConsult] = useState(false);

  function toggle(value: string) {
    setSelected((cur) =>
      cur.includes(value) ? cur.filter((v) => v !== value) : [...cur, value],
    );
  }

  function chooseArea(key: string) {
    setArea(key);
    setSelected([]);
    setError(null);
  }

  async function onSubmit() {
    setError(null);
    if (selected.length === 0) {
      setError("Please choose at least one option, or pick \u201cI'm not sure yet.\u201d");
      return;
    }
    setSubmitting(true);
    try {
      const res = await fetch(`/api/matters/${matterId}/triage`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ matterTypes: selected }),
      });
      const data = await res.json();
      if (!res.ok) {
        setError(data?.error ?? "Something went wrong. Please try again.");
        return;
      }
      if (data?.coveredAtConsult) {
        setCoveredAtConsult(true);
        return;
      }
      if (data?.additionalService) {
        setAdditional({
          consultType: String(data.consultType ?? "additional"),
          bookingUrl: String(data.bookingUrl ?? ""),
        });
        return;
      }
      // Reload so the server page re-resolves the track and mounts the engine.
      router.refresh();
    } catch {
      setError("Something went wrong. Please try again.");
    } finally {
      setSubmitting(false);
    }
  }

  // "I'm not sure yet" on a free veterans consult. Nothing to book, nothing to
  // pay, nothing written. The consultation is the answer.
  if (coveredAtConsult) {
    return (
      <main className="mx-auto max-w-2xl px-6 py-12">
        <h1 className="font-display text-3xl text-stone-950">We will cover that at your consultation</h1>
        <p className="mt-4 text-stone-600">
          You are not sure yet what you need, and that is what the consultation is for. We will
          sort it out on the call.
        </p>
        <p className="mt-4 text-stone-600">
          Your veteran&apos;s claim appointment is booked and nothing here changes it. You may also
          call the office at{" "}
          <a href="tel:+16609564502" className="font-medium text-copper-600 underline">
            660.956.4502
          </a>{" "}
          if you would rather talk it through before then.
        </p>
        <a
          href="/dashboard"
          className="mt-8 inline-block rounded-lg bg-copper-600 px-5 py-3.5 text-[15px] font-semibold text-white transition hover:bg-copper-800"
        >
          Go to Dashboard
        </a>
      </main>
    );
  }

  // An additional concern on a free veterans consult. The wording is Patrick's:
  // say plainly what the free consultation covers, name the fee for the thing
  // they asked about, offer the booking, and promise the VA appointment either
  // way. Declining is a real option and so is the telephone.
  if (additional) {
    return (
      <main className="mx-auto max-w-2xl px-6 py-12">
        <h1 className="font-display text-3xl text-stone-950">One thing before we continue</h1>
        <p className="mt-4 text-stone-600">
          It seems you are attempting to add a {additional.consultType} concern to your file.
          We only provide free consultations for veterans disability claim post denial. For our{" "}
          {additional.consultType} consultations we charge a consultation fee.
        </p>
        <p className="mt-4 font-medium text-stone-900">
          Would you like to be transferred to the booking for that?
        </p>
        <p className="mt-4 text-stone-600">
          Your veteran&apos;s claim appointment will not be impacted by the choice either way.
          You may also call the office at{" "}
          <a href="tel:+16609564502" className="font-medium text-copper-600 underline">
            660.956.4502
          </a>{" "}
          to schedule additional services.
        </p>

        <div className="mt-8 flex flex-col gap-3 sm:flex-row">
          <a
            href={additional.bookingUrl}
            className="rounded-lg bg-copper-600 px-5 py-3.5 text-center text-[15px] font-semibold text-white transition hover:bg-copper-800"
          >
            Yes, take me to booking
          </a>
          <button
            type="button"
            onClick={() => {
              setAdditional(null);
              setSelected([]);
              setError(null);
            }}
            className="rounded-lg border border-stone-200 bg-white px-5 py-3.5 text-[15px] font-medium text-stone-700 transition hover:border-stone-300"
          >
            No, go back
          </button>
        </div>
      </main>
    );
  }

  // Step 1 — choose a practice area (only when intake didn't resolve one).
  if (!area) {
    return (
      <main className="mx-auto max-w-2xl px-6 py-12">
        <h1 className="font-display text-3xl text-stone-950">Before we begin</h1>
        <p className="mt-3 text-stone-600">
          First, which area does your matter fall under?
        </p>

        <div className="mt-7 grid grid-cols-1 gap-3 sm:grid-cols-2">
          {AREAS.map((a) => (
            <button
              key={a.key}
              type="button"
              onClick={() => chooseArea(a.key)}
              className="rounded-lg border border-stone-200 bg-white p-4 text-left transition hover:border-stone-300"
            >
              <div className="text-sm font-semibold text-stone-950">{a.label}</div>
              <div className="mt-1 text-[11.5px] leading-snug text-stone-500">{a.desc}</div>
            </button>
          ))}
        </div>
      </main>
    );
  }

  // Step 2 — matter-type options for the chosen (or preset) area.
  const options = OPTIONS_BY_AREA[area];
  const areaLabel = AREAS.find((a) => a.key === area)?.label ?? "";

  return (
    <main className="mx-auto max-w-2xl px-6 py-12">
      <h1 className="font-display text-3xl text-stone-950">Before we begin</h1>
      <p className="mt-3 text-stone-600">
        Tell us what you need help with so we can ask the right questions. You can choose more than
        one.
      </p>

      {!presetArea && (
        <button
          type="button"
          onClick={() => { setArea(null); setSelected([]); setError(null); }}
          className="mt-4 text-sm font-medium text-copper-600 underline transition hover:text-copper-800"
        >
          &larr; Change area{areaLabel ? ` (${areaLabel})` : ""}
        </button>
      )}

      <div className="mt-7 grid grid-cols-1 gap-3 sm:grid-cols-2">
        {options.map((o) => {
          const sel = selected.includes(o.value);
          return (
            <button
              key={o.value}
              type="button"
              onClick={() => toggle(o.value)}
              className={`rounded-lg border p-4 text-left transition ${
                sel
                  ? "border-copper-600 bg-copper-50 ring-1 ring-copper-600"
                  : "border-stone-200 bg-white hover:border-stone-300"
              }`}
            >
              <div className={`text-sm font-semibold ${sel ? "text-copper-800" : "text-stone-950"}`}>
                {o.label}
              </div>
              {o.desc && <div className="mt-1 text-[11.5px] leading-snug text-stone-500">{o.desc}</div>}
            </button>
          );
        })}
      </div>

      {error && (
        <p className="mt-5 rounded-md border border-coral-700/30 bg-copper-50 px-3 py-2.5 text-sm text-coral-700">
          {error}
        </p>
      )}

      <button
        type="button"
        onClick={onSubmit}
        disabled={submitting}
        className="mt-7 w-full rounded-lg bg-copper-600 px-4 py-3.5 text-[15px] font-semibold text-white transition hover:bg-copper-800 disabled:opacity-60"
      >
        {submitting ? "Saving..." : "Start my questionnaire"}
      </button>
    </main>
  );
}
