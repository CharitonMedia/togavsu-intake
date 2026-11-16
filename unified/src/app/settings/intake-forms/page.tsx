import { requireAdminSession } from "@/lib/auth-guard";
import { getAllTracksWithTypes } from "@/questionnaire/definitions";

export const dynamic = "force-dynamic";

// Read-only list of intake questionnaire tracks enumerated from the track registry.
// No create, edit, or delete controls; editing is managed in code.
export default async function IntakeFormsPage() {
  await requireAdminSession();

  const tracks = getAllTracksWithTypes();

  return (
    <div>
      <h2
        style={{
          fontFamily: "var(--app-font-display)",
          fontSize: 20,
          fontWeight: 600,
          color: "var(--stone-950)",
          marginBottom: 4,
        }}
      >
        Intake Forms
      </h2>
      <p style={{ fontSize: 13, color: "var(--stone-600)", marginBottom: 20 }}>
        Your firm&apos;s intake questionnaires, enumerated from the questionnaire registry.
        Form definitions are managed in code; in-app editing is pending a future update.
      </p>

      <div
        style={{
          background: "white",
          border: "1px solid var(--stone-200)",
          borderRadius: 8,
          overflow: "hidden",
        }}
      >
        <table style={{ width: "100%", borderCollapse: "collapse" }}>
          <thead>
            <tr style={{ borderBottom: "1px solid var(--stone-200)", background: "var(--stone-50)" }}>
              <th
                style={{
                  padding: "10px 16px",
                  textAlign: "left",
                  fontSize: 11,
                  fontWeight: 700,
                  letterSpacing: "0.06em",
                  textTransform: "uppercase",
                  color: "var(--stone-400)",
                }}
              >
                Form name
              </th>
              <th
                style={{
                  padding: "10px 16px",
                  textAlign: "left",
                  fontSize: 11,
                  fontWeight: 700,
                  letterSpacing: "0.06em",
                  textTransform: "uppercase",
                  color: "var(--stone-400)",
                }}
              >
                Matter types
              </th>
              <th
                style={{
                  padding: "10px 16px",
                  textAlign: "left",
                  fontSize: 11,
                  fontWeight: 700,
                  letterSpacing: "0.06em",
                  textTransform: "uppercase",
                  color: "var(--stone-400)",
                }}
              >
                Source
              </th>
            </tr>
          </thead>
          <tbody>
            {tracks.map((track, i) => (
              <tr
                key={track.id}
                style={{
                  borderBottom: i < tracks.length - 1 ? "1px solid var(--stone-100)" : undefined,
                }}
              >
                <td style={{ padding: "12px 16px", fontSize: 14, fontWeight: 600, color: "var(--stone-950)" }}>
                  {track.label}
                </td>
                <td style={{ padding: "12px 16px" }}>
                  <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
                    {track.matterTypes.map((mt) => (
                      <span
                        key={mt}
                        style={{
                          display: "inline-block",
                          padding: "2px 8px",
                          background: "var(--stone-100)",
                          borderRadius: 4,
                          fontSize: 11,
                          color: "var(--stone-700)",
                          fontFamily: "monospace",
                        }}
                      >
                        {mt}
                      </span>
                    ))}
                  </div>
                </td>
                <td style={{ padding: "12px 16px", fontSize: 12, color: "var(--stone-400)" }}>
                  Managed in code
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <p style={{ fontSize: 12, color: "var(--stone-500)", marginTop: 12 }}>
        {tracks.length} questionnaire tracks found. Pending: in-app form editing.
      </p>
    </div>
  );
}
