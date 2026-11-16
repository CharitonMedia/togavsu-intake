"use client";

import type { AnswerEntry, ScreenDef } from "../definitions/types";
import { isFieldVisible } from "./conditions";

interface ReviewScreenProps {
  screens: ScreenDef[];
  visibleScreenIds: string[];
  answers: Record<string, AnswerEntry>;
  screenLookup: Map<string, ScreenDef>;
  onEditSection: (index: number) => void;
}

/** A section header screen has no fields and id starts with "section-" */
function isSectionHeader(screen: ScreenDef): boolean {
  return screen.id.startsWith("section-") && screen.fields.length === 0;
}

export function ReviewScreen({
  visibleScreenIds,
  answers,
  screenLookup,
  onEditSection,
}: ReviewScreenProps) {
  // Don't include the review screen itself (last item)
  const reviewableIds = visibleScreenIds.slice(0, -1);

  // Group screens: shared (no section header above them) + per-track sections
  // We walk the list and whenever we hit a section-header screen, we start a new group.
  type Group = { header: ScreenDef | null; screenIds: string[] };
  const groups: Group[] = [];
  let currentGroup: Group = { header: null, screenIds: [] };

  for (const screenId of reviewableIds) {
    const screen = screenLookup.get(screenId);
    if (!screen) continue;
    if (isSectionHeader(screen)) {
      if (currentGroup.screenIds.length > 0 || currentGroup.header) {
        groups.push(currentGroup);
      }
      currentGroup = { header: screen, screenIds: [] };
    } else {
      currentGroup.screenIds.push(screenId);
    }
  }
  if (currentGroup.screenIds.length > 0 || currentGroup.header) {
    groups.push(currentGroup);
  }

  // If only one group with no header, render flat (single-track — existing behavior)
  const isMultiTrack = groups.some((g) => g.header !== null);

  return (
    <div className="space-y-6">
      <div>
        <h2 className="text-xl font-semibold text-stone-950">Review &amp; Submit</h2>
        <p className="mt-1 text-sm text-stone-600">
          Review your answers before submitting. Click &ldquo;Edit&rdquo; on any section to make changes.
        </p>
      </div>

      {groups.map((group, groupIndex) => (
        <div key={groupIndex}>
          {/* Track section heading (multi-track only) */}
          {isMultiTrack && group.header && (
            <div className="flex items-center gap-3 mb-3">
              <div className="h-px flex-1 bg-stone-200" />
              <span className="text-xs font-semibold uppercase tracking-wider text-stone-500 whitespace-nowrap">
                {group.header.title}
              </span>
              <div className="h-px flex-1 bg-stone-200" />
            </div>
          )}

          <div className="space-y-4">
            {group.screenIds.map((screenId) => {
              const screen = screenLookup.get(screenId);
              if (!screen) return null;

              // Compute the real index in reviewableIds for onEditSection
              const globalIndex = reviewableIds.indexOf(screenId);

              const visibleFields = getVisibleFields(screen, answers);
              const { answeredCount, skippedCount, idkCount, totalRequired } =
                getScreenStats(visibleFields, answers);

              // If gated screen and gate is "No", show collapsed summary
              const isGatedClosed =
                screen.isGated &&
                screen.fields[0] &&
                answers[screen.fields[0].id]?.value === false;

              return (
                <div
                  key={screenId}
                  className="rounded-xl border border-stone-200 overflow-hidden"
                >
                  <div className="flex items-center justify-between bg-stone-50 px-4 py-3">
                    <div>
                      <h3 className="text-sm font-medium text-stone-950">
                        {screen.title}
                      </h3>
                      <div className="flex items-center gap-3 mt-0.5">
                        {isGatedClosed ? (
                          <span className="text-xs text-stone-400 italic">
                            Section skipped
                          </span>
                        ) : (
                          <>
                            {answeredCount > 0 && (
                              <span className="text-xs text-sage-600">
                                {answeredCount} answered
                              </span>
                            )}
                            {skippedCount > 0 && (
                              <span className="text-xs text-danger-500">
                                {skippedCount} skipped
                              </span>
                            )}
                            {idkCount > 0 && (
                              <span className="text-xs text-amber-600">
                                {idkCount} unknown
                              </span>
                            )}
                            {totalRequired > 0 &&
                              answeredCount + idkCount < totalRequired && (
                                <span className="text-xs text-danger-600 font-medium">
                                  Incomplete
                                </span>
                              )}
                          </>
                        )}
                      </div>
                    </div>
                    <button
                      onClick={() => onEditSection(globalIndex)}
                      className="text-xs text-copper-600 hover:text-copper-800 font-medium"
                    >
                      Edit
                    </button>
                  </div>

                  {!isGatedClosed && (
                    <div className="px-4 py-3 space-y-2">
                      {visibleFields
                        .filter((f) => f.type !== "hidden" && f.type !== "read-only")
                        .map((field) => {
                          const entry = answers[field.id];
                          if (!entry) return null;

                          const isSsn =
                            field.id.includes("ssn") ||
                            field.id.includes("social_security");
                          const displayValue = isSsn
                            ? maskSsn(entry)
                            : formatDisplayValue(entry);

                          return (
                            <div
                              key={field.id}
                              className="flex items-start justify-between text-sm"
                            >
                              <span className="text-stone-600">{field.label}</span>
                              <span
                                className={`ml-4 text-right ${
                                  entry.state === "idk"
                                    ? "text-amber-600"
                                    : entry.state === "skipped"
                                      ? "text-danger-600 italic"
                                      : "text-stone-950"
                                }`}
                              >
                                {displayValue}
                              </span>
                            </div>
                          );
                        })}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      ))}
    </div>
  );
}

/**
 * Get the list of fields that are actually visible on a screen,
 * respecting both field-level conditionalOn and gated screen logic.
 */
function getVisibleFields(screen: ScreenDef, answers: Record<string, AnswerEntry>) {
  if (screen.isGated) {
    const gateField = screen.fields[0];
    if (gateField) {
      const gateEntry = answers[gateField.id];
      if (gateEntry?.value === false) {
        return [gateField];
      }
    }
  }
  return screen.fields.filter((field) => isFieldVisible(field, answers));
}

function getScreenStats(
  visibleFields: ScreenDef["fields"],
  answers: Record<string, AnswerEntry>,
) {
  let answeredCount = 0;
  let skippedCount = 0;
  let idkCount = 0;
  let totalRequired = 0;

  for (const field of visibleFields) {
    if (field.type === "hidden" || field.type === "read-only") continue;
    if (field.required) totalRequired++;

    const entry = answers[field.id];
    if (!entry) continue;

    switch (entry.state) {
      case "answered":
        answeredCount++;
        break;
      case "skipped":
        skippedCount++;
        break;
      case "idk":
        idkCount++;
        break;
    }
  }

  return { answeredCount, skippedCount, idkCount, totalRequired };
}

function maskSsn(entry: AnswerEntry): string {
  if (entry.state === "idk") return "I don't know";
  if (entry.state === "skipped") return "Skipped";
  const v = entry.value;
  if (typeof v !== "string" || !v) return "—";
  const digits = v.replace(/\D/g, "");
  if (digits.length >= 4) {
    return `***-**-${digits.slice(-4)}`;
  }
  return "***-**-****";
}

function formatDisplayValue(entry: AnswerEntry): string {
  if (entry.state === "idk") return "I don't know";
  if (entry.state === "skipped") return "Skipped";

  const v = entry.value;
  if (v === null || v === undefined) return "—";
  if (typeof v === "boolean") return v ? "Yes" : "No";
  if (Array.isArray(v)) {
    if (v.length === 0) return "—";
    if (typeof v[0] === "object") return `${v.length} entries`;
    return v.join(", ");
  }
  if (typeof v === "string" && v.length > 60) return v.slice(0, 57) + "...";
  return String(v);
}
