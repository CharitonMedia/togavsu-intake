import { requireStaffSession } from "@/lib/auth-guard";
import Sidebar from "@/components/Sidebar";
import ChromeBar from "@/components/ChromeBar";
import { pool } from "@/lib/db";
import Link from "next/link";

function fmt$(n: number | string): string {
  const num = typeof n === "string" ? parseFloat(n) : n;
  return "$" + num.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
}

function timeAgo(d: string | Date): string {
  const diff = Date.now() - new Date(d).getTime();
  const hrs = Math.floor(diff / 3600000);
  if (hrs < 1) return "just now";
  if (hrs < 24) return `${hrs} hrs ago`;
  const days = Math.floor(hrs / 24);
  if (days === 1) return "yesterday";
  return `${days} days ago`;
}

const STAGE_COLORS: Record<string, string> = {
  new: "var(--stone-400)",
  contacted: "var(--slate-400)",
  consult_scheduled: "var(--sage-800)",
  pending: "var(--amber)",
  orientation_started: "var(--copper-400)",
  conflicts_check: "var(--coral-700)",
  fee_pending: "var(--copper-600)",
};

type IntakeMatterRow = {
  id: string;
  name: string;
  lifecycle_status: string;
  practice_area_slug: string;
  intake_track_slug: string | null;
  intake_emergency_confirmed: boolean;
  intake_source: string | null;
  created_at: Date;
  updated_at: Date;
  client_name: string | null;
  client_email: string | null;
  client_phone: string | null;
  total_paid: string | null;
};
type HungUpRow = {
  id: string;
  name: string;
  lifecycle_status: string;
  practice_area_slug: string;
  created_at: Date;
  intake_emergency_confirmed: boolean;
  client_name: string | null;
  client_email: string | null;
  client_phone: string | null;
};

export default async function IntakeAdminPage() {
  const session = await requireStaffSession();

  const client = await pool.connect();
  try {
    const intakeMatters = await client.query<IntakeMatterRow>(`
      SELECT m.id, m.name, m.lifecycle_status, m.practice_area_slug, m.intake_track_slug,
             m.intake_emergency_confirmed, m.intake_source, m.created_at, m.updated_at,
             c.full_name as client_name, c.email as client_email,
             (SELECT ppn.e164 FROM person_phone_numbers ppn
              JOIN matter_parties mp2 ON mp2.contact_id = ppn.contact_id
              WHERE mp2.matter_id = m.id AND mp2.role = 'client' AND ppn.is_primary = true LIMIT 1) as client_phone,
             (SELECT SUM(p.amount::numeric) FROM payments p WHERE p.matter_id = m.id AND p.status = 'completed') as total_paid
      FROM matters m
      LEFT JOIN matter_parties mp ON mp.matter_id = m.id AND mp.role = 'client'
      LEFT JOIN contacts c ON c.id = mp.contact_id
      WHERE m.lifecycle_status NOT IN ('open', 'closed_engaged', 'closed_non_engaged')
        AND m.intake_source IN ('client_self_portal', 'staff_phone', 'staff_walkin', 'referral_call')
      ORDER BY m.updated_at DESC
    `);

    const hungUp = await client.query<HungUpRow>(`
      SELECT m.id, m.name, m.lifecycle_status, m.practice_area_slug, m.created_at,
             m.intake_emergency_confirmed,
             c.full_name as client_name, c.email as client_email,
             (SELECT ppn.e164 FROM person_phone_numbers ppn
              JOIN matter_parties mp2 ON mp2.contact_id = ppn.contact_id
              WHERE mp2.matter_id = m.id AND mp2.role = 'client' AND ppn.is_primary = true LIMIT 1) as client_phone
      FROM matters m
      LEFT JOIN matter_parties mp ON mp.matter_id = m.id AND mp.role = 'client'
      LEFT JOIN contacts c ON c.id = mp.contact_id
      WHERE m.lifecycle_status IN ('new', 'contacted')
        AND m.intake_source = 'client_self_portal'
        AND m.created_at >= NOW() - INTERVAL '7 days'
      ORDER BY m.created_at DESC
    `);

    const triageCounts = {
      hungUp: hungUp.rows.length,
      newPayments: intakeMatters.rows.filter((m) => m.total_paid && parseFloat(m.total_paid) > 0).length,
      questionnaires: intakeMatters.rows.filter((m) => m.lifecycle_status === "orientation_started").length,
      awaitingFee: intakeMatters.rows.filter((m) => m.lifecycle_status === "fee_pending").length,
      conflicts: intakeMatters.rows.filter((m) => m.lifecycle_status === "conflicts_check").length,
    };

    return (
      <div style={{ display: "grid", gridTemplateColumns: "240px 1fr", minHeight: "100vh" }}>
        <Sidebar staffName={session.staffName} staffRole={session.staffRole} />
        <div>
          <ChromeBar staffName={session.staffName} staffInitials={session.staffInitials} notificationCount={0} />
          <main style={{ padding: "24px 28px 40px", background: "var(--stone-50)" }}>
            <div style={{ fontSize: 12, color: "var(--stone-600)", marginBottom: 12 }}>
              <Link href="/home" style={{ color: "var(--copper-600)", textDecoration: "none" }}>Home</Link>
              <span style={{ margin: "0 6px" }}>›</span>
              <span>Intake Admin</span>
            </div>

            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", marginBottom: 20 }}>
              <div>
                <h1 style={{ fontFamily: "var(--app-font-display)", fontSize: 22, fontWeight: 600, color: "var(--stone-950)" }}>Intake Admin</h1>
                <div style={{ fontSize: 13, color: "var(--stone-600)", marginTop: 4 }}>
                  {intakeMatters.rows.length} matters in intake pipeline
                </div>
              </div>
              <div style={{ display: "flex", gap: 8 }}>
                <Link href="/intake/new" style={{ padding: "8px 14px", fontSize: 12, fontWeight: 500, background: "var(--copper-600)", color: "white", borderRadius: 6, textDecoration: "none", display: "inline-flex", alignItems: "center", gap: 4 }}>
                  + New Phone Intake
                </Link>
              </div>
            </div>

            {/* Triage strip */}
            <div style={{ display: "grid", gridTemplateColumns: "repeat(5, 1fr)", gap: 10, marginBottom: 20 }}>
              {[
                { label: "Hung-up starts", count: triageCounts.hungUp, warn: triageCounts.hungUp > 0 },
                { label: "New payments", count: triageCounts.newPayments },
                { label: "Questionnaires in", count: triageCounts.questionnaires },
                { label: "Awaiting fee agmt", count: triageCounts.awaitingFee },
                { label: "Conflicts pending", count: triageCounts.conflicts },
              ].map((t) => (
                <div
                  key={t.label}
                  style={{
                    background: t.warn ? "var(--copper-50)" : "white",
                    border: "1px solid " + (t.warn ? "var(--copper-100)" : "var(--stone-200)"),
                    borderRadius: 6,
                    padding: "12px 14px",
                    textAlign: "center",
                  }}
                >
                  <div style={{ fontSize: 10, textTransform: "uppercase", letterSpacing: "0.8px", color: t.warn ? "var(--copper-800)" : "var(--stone-400)", fontWeight: 600 }}>{t.label}</div>
                  <div style={{ fontFamily: "var(--app-font-display)", fontSize: 24, fontWeight: 600, color: t.warn ? "var(--copper-800)" : "var(--stone-950)", marginTop: 2 }}>{t.count}</div>
                </div>
              ))}
            </div>

            {/* Hung-up starts */}
            {hungUp.rows.length > 0 && (
              <section style={{ background: "white", border: "1px solid var(--copper-100)", borderLeft: "3px solid var(--copper-600)", borderRadius: 8, padding: "16px 18px", marginBottom: 18 }}>
                <h2 style={{ fontFamily: "var(--app-font-display)", fontSize: 15, fontWeight: 600, color: "var(--stone-950)", marginBottom: 12 }}>
                  Hung-up starts
                </h2>
                {hungUp.rows.map((row) => (
                  <div key={row.id} style={{ display: "grid", gridTemplateColumns: "1fr 1fr auto auto", gap: 12, alignItems: "center", padding: "10px 0", borderBottom: "1px solid var(--stone-100)", fontSize: 13 }}>
                    <div>
                      <div style={{ fontWeight: 600, color: "var(--stone-950)" }}>{row.client_name || row.name}</div>
                      <div style={{ fontSize: 11, color: "var(--stone-600)" }}>
                        {row.practice_area_slug?.replace(/_/g, " ")}
                        {row.intake_emergency_confirmed && <span style={{ color: "var(--coral-700)", marginLeft: 6 }}>Emergency</span>}
                      </div>
                    </div>
                    <div style={{ fontSize: 11, color: "var(--stone-600)" }}>
                      {row.client_phone && <div>{row.client_phone}</div>}
                      {row.client_email && <div>{row.client_email}</div>}
                    </div>
                    <div style={{ fontSize: 11, color: "var(--stone-400)" }}>{timeAgo(row.created_at)}</div>
                    <Link href={`/matters/${row.id}/design-sheet`} style={{ padding: "4px 12px", fontSize: 11, fontWeight: 600, color: "var(--copper-600)", border: "1px solid var(--copper-100)", borderRadius: 4, textDecoration: "none" }}>
                      Open →
                    </Link>
                  </div>
                ))}
              </section>
            )}

            {/* Full intake table */}
            <section style={{ background: "white", border: "1px solid var(--stone-200)", borderRadius: 8, padding: "16px 18px" }}>
              <h2 style={{ fontFamily: "var(--app-font-display)", fontSize: 15, fontWeight: 600, color: "var(--stone-950)", marginBottom: 12 }}>
                Intake matters ({intakeMatters.rows.length})
              </h2>
              <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 12 }}>
                <thead>
                  <tr style={{ borderBottom: "2px solid var(--stone-200)" }}>
                    <th style={thStyle}>Stage</th>
                    <th style={thStyle}>Client</th>
                    <th style={thStyle}>Practice / type</th>
                    <th style={thStyle}>Money in</th>
                    <th style={thStyle}>Last update</th>
                    <th style={{ ...thStyle, textAlign: "right" }}>Action</th>
                  </tr>
                </thead>
                <tbody>
                  {intakeMatters.rows.map((m) => (
                    <tr key={m.id} style={{ borderBottom: "1px solid var(--stone-100)" }}>
                      <td style={tdStyle}>
                        <span style={{
                          display: "inline-flex", alignItems: "center", gap: 5,
                          padding: "2px 8px", borderRadius: 10, fontSize: 10, fontWeight: 600,
                          background: "var(--stone-100)", color: "var(--stone-800)",
                        }}>
                          <span style={{ width: 6, height: 6, borderRadius: "50%", background: STAGE_COLORS[m.lifecycle_status] || "var(--stone-400)" }} />
                          {m.lifecycle_status.replace(/_/g, " ")}
                        </span>
                      </td>
                      <td style={tdStyle}>
                        <div style={{ fontWeight: 500 }}>{m.client_name || m.name}</div>
                        {m.client_phone && <div style={{ fontSize: 11, color: "var(--stone-400)" }}>{m.client_phone}</div>}
                      </td>
                      <td style={tdStyle}>{m.practice_area_slug?.replace(/_/g, " ")}{m.intake_track_slug ? ` ; ${m.intake_track_slug.replace(/-/g, " ")}` : ""}</td>
                      <td style={tdStyle}>{m.total_paid ? fmt$(m.total_paid) : "—"}</td>
                      <td style={tdStyle}>{timeAgo(m.updated_at)}</td>
                      <td style={{ ...tdStyle, textAlign: "right" }}>
                        <Link href={`/matters/${m.id}/design-sheet`} style={{ color: "var(--copper-600)", textDecoration: "none", fontSize: 11, fontWeight: 600 }}>
                          Open →
                        </Link>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              {intakeMatters.rows.length === 0 && (
                <div style={{ fontSize: 13, color: "var(--stone-400)", padding: "20px 0", textAlign: "center" }}>No matters in intake.</div>
              )}
            </section>
          </main>
        </div>
      </div>
    );
  } finally {
    client.release();
  }
}

const thStyle: React.CSSProperties = { textAlign: "left", padding: "8px", fontSize: 10, color: "var(--stone-400)", fontWeight: 600, textTransform: "uppercase", letterSpacing: "0.8px" };
const tdStyle: React.CSSProperties = { padding: "10px 8px", color: "var(--stone-800)" };
