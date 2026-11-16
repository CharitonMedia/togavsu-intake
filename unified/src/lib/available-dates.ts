/**
 * available-dates.ts — ported availability engine for the staff portal.
 *
 * Ported from intake/scripts/available-dates.js. The renderers, month
 * grouping, and FIRM block are kept byte-for-byte
 * equivalent to the CLI so that output format is identical to filed pleadings.
 *
 * Key additions over the CLI stub:
 *   - listEvents added to google-calendar.ts (see below — imported here)
 *   - Real applyTravelBuffer: expands busy blocks by travel time on both sides
 *     when the Google event id is matched to a calendar_events row that carries
 *     a county or travel_minutes value.
 *   - computeAvailability is async; uses Google as the busy spine (D-3 spec).
 *
 * READ-ONLY — nothing in this file creates, patches, or deletes any event.
 */

import { pool } from "@/lib/db";
import { listEvents } from "@/lib/google-calendar";
import { travelMinutesForCounty } from "@/config/travel-minutes";
import { getFirmSettings, getFirmTimezoneSync } from "@/lib/firm-settings";
import { zonedDateIn } from "@/lib/format-datetime-core";
import { todayInFirmZone } from "@/lib/format-datetime";
import { firmTimezoneLabel } from "@/lib/timezones";

// ---------------------------------------------------------------------------
// Constants (mirror the CLI exactly)
// ---------------------------------------------------------------------------

const WORK_START_HOUR = 9;   // 9:00 AM firm zone
const WORK_END_HOUR = 16;    // 4:00 PM firm zone
const AM_END_HOUR = 12;      // AM half-day window is [WORK_START, 12:00)
const PM_START_HOUR = 13;    // PM half-day window is [13:00, WORK_END)

// The FIRM identity block that reaches certificate-of-service / signature output.
// Values now come from firm_settings at render time (Settings Phase 1.5) rather
// than a hardcoded const; the shape (keys) stays identical so the renderers below
// are unchanged. Built once per doc in generateAvailabilityDoc and threaded down.
export interface FirmBlock {
  name: string;
  attorney: string;
  barNo: string;
  addr1: string;
  addr2: string;
  cityStateZip: string;
  phone: string;
  fax: string;
  email: string;
}

async function loadFirmBlock(): Promise<FirmBlock> {
  const f = await getFirmSettings();
  return {
    name: f.firmName,
    attorney: f.attorneyName,
    barNo: f.barNumberMo,
    addr1: f.addressLine1,
    addr2: f.addressLine2,
    cityStateZip: `${f.city}, ${f.stateCode} ${f.zip}`,
    phone: f.phone,
    fax: f.fax,
    email: f.email,
  };
}

export const MONTHS = [
  "January", "February", "March", "April", "May", "June",
  "July", "August", "September", "October", "November", "December",
];

// ---------------------------------------------------------------------------
// Firm-zone time helpers (firm_settings.timezone)
// ---------------------------------------------------------------------------

/** `hour`:00 on day `dateStr` in the firm zone (firm_settings.timezone), DST-correct. */
export function centralDate(dateStr: string, hour: number): Date {
  return zonedDateIn(dateStr, hour, getFirmTimezoneSync());
}

export const dayStr = (d: Date): string => d.toISOString().slice(0, 10);

// ---------------------------------------------------------------------------
// Formatting helpers (ported verbatim from the CLI)
// ---------------------------------------------------------------------------

export function ordinal(n: number): string {
  const s = ["th", "st", "nd", "rd"];
  const v = n % 100;
  return n + (s[(v - 20) % 10] ?? s[v] ?? s[0]);
}

export function longDate(d: Date): string {
  return d.toLocaleDateString("en-US", {
    weekday: "long",
    month: "long",
    day: "numeric",
    year: "numeric",
    timeZone: getFirmTimezoneSync(),
  });
}

// ---------------------------------------------------------------------------
// Availability types
// ---------------------------------------------------------------------------

export interface AvailDay {
  date: string;      // "YYYY-MM-DD"
  dateObj: Date;
  am: boolean;
  pm: boolean;
  full: boolean;     // am && pm
}

// ---------------------------------------------------------------------------
// monthLines — ported verbatim from the CLI
// ---------------------------------------------------------------------------

export function monthLines(
  avail: AvailDay[],
  startDate: Date,
  endDate: Date,
  includeHalf: boolean,
): string[] {
  const multiYear = startDate.getFullYear() !== endDate.getFullYear();
  const lines: string[] = [];
  const cursor = new Date(startDate.getFullYear(), startDate.getMonth(), 1);
  const stop = new Date(endDate.getFullYear(), endDate.getMonth(), 1);
  while (cursor <= stop) {
    const y = cursor.getFullYear();
    const mo = cursor.getMonth();
    const inMonth = avail.filter(
      (a) => a.dateObj.getFullYear() === y && a.dateObj.getMonth() === mo,
    );
    const full = inMonth.filter((a) => a.full).map((a) => a.dateObj.getDate());
    const label = multiYear ? `${MONTHS[mo]} ${y}` : MONTHS[mo];
    if (full.length) {
      let s = full.join(", ");
      if (includeHalf) {
        const halves = inMonth
          .filter((a) => !a.full)
          .map((a) => `${a.dateObj.getDate()} (${a.am ? "a.m." : "p.m."})`);
        if (halves.length) s += (s ? ", " : "") + halves.join(", ");
      }
      lines.push(`${label}: ${s}`);
    } else if (includeHalf) {
      const halves = inMonth
        .filter((a) => !a.full)
        .map((a) => `${a.dateObj.getDate()} (${a.am ? "a.m." : "p.m."})`);
      lines.push(`${label}: ${halves.length ? halves.join(", ") : "No Available Dates"}`);
    } else {
      lines.push(`${label}: No Available Dates`);
    }
    cursor.setMonth(cursor.getMonth() + 1);
  }
  return lines;
}

// ---------------------------------------------------------------------------
// Renderers (ported verbatim from the CLI)
// ---------------------------------------------------------------------------

export interface PleadingOptions {
  court?: string;
  caption?: string;
  parties?: "petitioner-respondent" | "plaintiff-defendant";
  partyA?: string;
  partyB?: string;
  // legacy aliases kept for compatibility
  petitioner?: string;
  respondent?: string;
  plaintiff?: string;
  defendant?: string;
  caseNo?: string;
  role?: string;
  purpose?: string;
  title?: string;
  coordinateWith?: string | boolean;
  serviceDate?: string;
  includeHalf?: boolean;
}

export interface LetterOptions {
  purpose?: string;
  recipient?: string;
  recipientAddr?: string;
  re?: string;
  salutation?: string;
  includeHalf?: boolean;
}

export function renderPleading(
  avail: AvailDay[],
  startDate: Date,
  endDate: Date,
  o: PleadingOptions,
  firm: FirmBlock,
): string {
  const pair =
    o.parties === "plaintiff-defendant"
      ? { a: "Plaintiff", b: "Defendant" }
      : { a: "Petitioner", b: "Respondent" };

  const partyA =
    o.partyA ?? o.petitioner ?? o.plaintiff ?? `[${pair.a.toUpperCase()}]`;
  const partyB =
    o.partyB ?? o.respondent ?? o.defendant ?? `[${pair.b.toUpperCase()}]`;
  const role = o.role ?? pair.a;
  const otherSide = role === pair.a ? pair.b : pair.a;

  const L: string[] = [];
  L.push(`IN THE CIRCUIT COURT OF ${(o.court ?? "ADAIR COUNTY").toUpperCase()}`);
  L.push("STATE OF MISSOURI");
  L.push("");
  if (o.caption) { L.push(o.caption); L.push(""); }
  L.push("");
  L.push(`${partyA.toUpperCase()},`);
  L.push(`    ${pair.a}`);
  L.push(`        Case No. ${o.caseNo ?? "____________"}`);
  L.push(" v.");
  L.push(`${partyB.toUpperCase()},`);
  L.push(`    ${pair.b}`);
  L.push("");
  L.push(`**${(o.title ?? "AVAILABLE DATES FOR HEARING").toUpperCase()}**`);
  L.push("");
  const coordName = o.coordinateWith === true ? otherSide : o.coordinateWith;
  const coord = coordName
    ? ` in coordination with ${coordName}'s previously filed dates`
    : "";
  L.push(
    `  COMES NOW Counsel for ${role}, and per the request of the Court, provides the following available dates for ${o.purpose ?? "one day trial"}${coord}.`,
  );
  L.push("");
  for (const line of monthLines(avail, startDate, endDate, !!o.includeHalf)) {
    L.push(line + "  ");
  }
  L.push("");
  L.push(
    "  Please be advised these dates have been provided to other Courts as well. If you should need more dates, please let me know.",
  );
  L.push("");
  L.push("Respectfully Submitted,");
  L.push("");
  L.push(firm.name);
  L.push(firm.addr1);
  L.push(firm.addr2);
  L.push(firm.cityStateZip);
  L.push(`${firm.phone} - ph`);
  L.push(`${firm.fax} - fax`);
  L.push(firm.email);
  L.push(`Attorney for ${role}`);
  L.push("");
  L.push("By: __/s/ Patrick Nolan____________");
  L.push(` ${firm.attorney}, Mo Bar No. ${firm.barNo}`);
  L.push("");
  L.push("---");
  L.push("");
  L.push("**Certificate of Service**");
  L.push("");
  const sd = o.serviceDate
    ? new Date(o.serviceDate + "T12:00:00")
    : new Date(todayInFirmZone() + "T12:00:00");
  L.push(
    `  I hereby certify that on this ${ordinal(sd.getDate())} day of ${MONTHS[sd.getMonth()]}, ${sd.getFullYear()}, an electronic copy of the foregoing was sent through the Missouri e-Filing system to counsel of record.`,
  );
  L.push("");
  L.push("/s/ Patrick Nolan");
  L.push("_______________________________");
  L.push("Patrick Nolan");
  return L.join("\n");
}

export function renderLetter(avail: AvailDay[], o: LetterOptions, firm: FirmBlock): string {
  const whole = avail.filter((a) => a.full);
  const am = avail.filter((a) => a.am && !a.pm);
  const pm = avail.filter((a) => !a.am && a.pm);
  const today = new Date();
  const L: string[] = [];
  L.push(
    `**${firm.name}**`,
    firm.addr1,
    firm.addr2,
    firm.cityStateZip,
    `${firm.phone} | ${firm.email}`,
    "",
    "---",
    "",
    longDate(today),
    "",
  );
  L.push(
    o.recipient ?? "[Recipient Name]",
    o.recipientAddr ?? "[Recipient Address]",
    "",
    `**Re:** ${o.re ?? "[Matter / Cause No.]"}`,
    "",
    `Dear ${o.salutation ?? "Counsel"}:`,
    "",
  );
  L.push(
    `The following reflects this office's availability for ${o.purpose ?? "the above-referenced matter"} between ${longDate(avail.length ? avail[0].dateObj : today)} and ${longDate(avail.length ? avail[avail.length - 1].dateObj : today)}. Times are ${firmTimezoneLabel(getFirmTimezoneSync())}. Please confirm a date and we will calendar it accordingly.`,
    "",
  );
  if (whole.length) {
    L.push("**Available full days:**", "");
    whole.forEach((d) => L.push(`- ${longDate(d.dateObj)}`));
    L.push("");
  }
  if (am.length) {
    L.push("**Available mornings (9:00 a.m. to 12:00 p.m.):**", "");
    am.forEach((d) => L.push(`- ${longDate(d.dateObj)}`));
    L.push("");
  }
  if (pm.length) {
    L.push("**Available afternoons (1:00 p.m. to 4:00 p.m.):**", "");
    pm.forEach((d) => L.push(`- ${longDate(d.dateObj)}`));
    L.push("");
  }
  L.push("Sincerely,", "", "", firm.attorney, firm.name);
  return L.join("\n");
}

// ---------------------------------------------------------------------------
// Busy-block helpers
// ---------------------------------------------------------------------------

interface BusyBlock {
  start: number; // ms epoch
  end: number;   // ms epoch
}

const overlaps = (busy: BusyBlock[], s: number, e: number): boolean =>
  busy.some((b) => b.end > s && b.start < e);

// ---------------------------------------------------------------------------
// computeAvailability — D-3 Google-as-busy-spine with real travel buffers
// ---------------------------------------------------------------------------

/**
 * Compute available half-days in [startDate, endDate] (inclusive, weekdays only).
 *
 * Algorithm:
 *   1. Fetch Google events in the range (the canonical busy spine).
 *   2. Load calendar_events rows that have a google_calendar_event_id; build a
 *      Map<googleId, {county, travel_minutes}> so we can look up the county
 *      context for each Google event.
 *   3. For each Google event:
 *      - All-day → adds every covered calendar date to blockedWholeDays.
 *      - Timed → builds a {start,end} block in ms epoch; if matched in the
 *        local DB map, expands both ends by travel_minutes (or county-derived
 *        minutes) so that transit time flanking the event is also unavailable.
 *   4. Walk weekdays in [startDate, endDate]; skip blocked whole days; test AM
 *      [09:00, 12:00) and PM [13:00, 16:00) against the buffered busy list.
 */
export async function computeAvailability(
  startDate: Date,
  endDate: Date,
): Promise<AvailDay[]> {
  await getFirmSettings(); // warm the firm-zone memo for centralDate()
  // Fetch window — pad slightly so events that straddle the boundary are included
  const fetchStart = new Date(startDate);
  fetchStart.setUTCHours(0, 0, 0, 0);
  const fetchEnd = new Date(endDate);
  fetchEnd.setUTCDate(fetchEnd.getUTCDate() + 1);
  fetchEnd.setUTCHours(23, 59, 59, 999);

  // (a) Google events — the busy spine
  const events = await listEvents(fetchStart, fetchEnd);

  // (b) Load calendar_events that are linked to a Google event id
  const client = await pool.connect();
  let googleMeta: Map<string, { county: string | null; travel_minutes: number | null }>;
  try {
    const res = await client.query<{
      google_calendar_event_id: string;
      county: string | null;
      travel_minutes: number | null;
    }>(
      `SELECT google_calendar_event_id, county, travel_minutes
       FROM calendar_events
       WHERE google_calendar_event_id IS NOT NULL
         AND starts_at < $1
         AND ends_at   > $2`,
      [fetchEnd.toISOString(), fetchStart.toISOString()],
    );
    googleMeta = new Map(
      res.rows.map((r) => [
        r.google_calendar_event_id,
        { county: r.county, travel_minutes: r.travel_minutes },
      ]),
    );
  } finally {
    client.release();
  }

  // (c) Split events into whole-day blocks and timed blocks
  const blockedWholeDays = new Set<string>();
  const timed: BusyBlock[] = [];

  for (const e of events) {
    if (e.start.date && !e.start.dateTime) {
      // All-day event: block every calendar date covered
      const s = new Date(e.start.date + "T00:00:00Z");
      const en = new Date(e.end.date + "T00:00:00Z");
      for (const c = new Date(s); c < en; c.setUTCDate(c.getUTCDate() + 1)) {
        blockedWholeDays.add(dayStr(c));
      }
    } else if (e.start.dateTime && e.end.dateTime) {
      let startMs = new Date(e.start.dateTime).getTime();
      let endMs = new Date(e.end.dateTime).getTime();

      // applyTravelBuffer: if this Google event is matched to a DB row, expand
      // the block by travel time on both sides.
      const meta = googleMeta.get(e.id ?? "");
      if (meta) {
        const tMins =
          meta.travel_minutes != null
            ? meta.travel_minutes
            : travelMinutesForCounty(meta.county);
        const bufMs = tMins * 60_000;
        startMs -= bufMs;
        endMs += bufMs;
      }

      timed.push({ start: startMs, end: endMs });
    }
  }

  // (d) Walk weekdays in [startDate, endDate]
  const results: AvailDay[] = [];
  const cur = new Date(startDate);
  cur.setHours(12, 0, 0, 0); // noon local — avoids DST edge cases when iterating
  const last = new Date(endDate);
  last.setHours(12, 0, 0, 0);

  while (cur <= last) {
    const dow = cur.getDay();
    if (dow !== 0 && dow !== 6) {
      // weekday
      const ds = dayStr(cur);
      if (!blockedWholeDays.has(ds)) {
        const amStart = centralDate(ds, WORK_START_HOUR).getTime();
        const amEnd = centralDate(ds, AM_END_HOUR).getTime();
        const pmStart = centralDate(ds, PM_START_HOUR).getTime();
        const pmEnd = centralDate(ds, WORK_END_HOUR).getTime();
        const amFree = !overlaps(timed, amStart, amEnd);
        const pmFree = !overlaps(timed, pmStart, pmEnd);
        if (amFree || pmFree) {
          results.push({
            date: ds,
            dateObj: new Date(cur),
            am: amFree,
            pm: pmFree,
            full: amFree && pmFree,
          });
        }
      }
    }
    cur.setDate(cur.getDate() + 1);
  }

  return results;
}

// ---------------------------------------------------------------------------
// Top-level entrypoint: generateAvailabilityDoc
// ---------------------------------------------------------------------------

export interface AvailabilityParams {
  start: string;    // YYYY-MM-DD
  end: string;      // YYYY-MM-DD
  // Pleading fields
  court?: string;
  caption?: string;
  parties?: "petitioner-respondent" | "plaintiff-defendant";
  partyA?: string;
  partyB?: string;
  caseNo?: string;
  role?: string;
  purpose?: string;
  title?: string;
  coordinateWith?: string;
  serviceDate?: string;
  includeHalf?: boolean;
  format?: "pleading" | "letter";
  // Letter-only fields
  recipient?: string;
  recipientAddr?: string;
  re?: string;
  salutation?: string;
}

/**
 * Run computeAvailability + the chosen renderer; return the markdown string.
 * READ-ONLY — does not write to Google or the DB.
 */
export async function generateAvailabilityDoc(
  params: AvailabilityParams,
): Promise<string> {
  const startDate = new Date(params.start + "T12:00:00");
  const endDate = new Date(params.end + "T12:00:00");

  const avail = await computeAvailability(startDate, endDate);
  const firm = await loadFirmBlock();

  if (params.format === "letter") {
    return renderLetter(avail, {
      purpose: params.purpose,
      recipient: params.recipient,
      recipientAddr: params.recipientAddr,
      re: params.re,
      salutation: params.salutation,
      includeHalf: params.includeHalf,
    }, firm);
  }

  return renderPleading(avail, startDate, endDate, {
    court: params.court,
    caption: params.caption,
    parties: params.parties,
    partyA: params.partyA,
    partyB: params.partyB,
    caseNo: params.caseNo,
    role: params.role,
    purpose: params.purpose,
    title: params.title,
    coordinateWith: params.coordinateWith,
    serviceDate: params.serviceDate,
    includeHalf: params.includeHalf,
  }, firm);
}
