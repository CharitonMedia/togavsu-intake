"use client";

import { useState } from "react";
import type { AnswerEntry, ScreenDef } from "../definitions/types";
import { isFieldVisible } from "./conditions";

interface SidebarProgressProps {
  screens: ScreenDef[];
  visibleScreenIds: string[];
  currentScreenIndex: number;
  answers: Record<string, AnswerEntry>;
  onNavigate: (index: number) => void;
}

/** A section header screen has no fields and id starts with "section-" */
function isSectionHeader(screen: ScreenDef): boolean {
  return screen.id.startsWith("section-") && screen.fields.length === 0;
}

export function SidebarProgress({
  screens,
  visibleScreenIds,
  currentScreenIndex,
  answers,
  onNavigate,
}: SidebarProgressProps) {
  // Track which sections are collapsed (by section header screen id)
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());

  // Build groups: [ { header: ScreenDef|null, items: {screenId, globalIndex}[] } ]
  type NavItem = { screenId: string; globalIndex: number };
  type Group = { header: ScreenDef | null; headerId: string; items: NavItem[] };

  const groups: Group[] = [];
  let currentGroup: Group = { header: null, headerId: "__shared__", items: [] };

  visibleScreenIds.forEach((screenId, index) => {
    const screen = screens.find((s) => s.id === screenId);
    if (!screen) return;
    if (isSectionHeader(screen)) {
      if (currentGroup.items.length > 0 || currentGroup.header) {
        groups.push(currentGroup);
      }
      currentGroup = { header: screen, headerId: screen.id, items: [] };
    } else {
      currentGroup.items.push({ screenId, globalIndex: index });
    }
  });
  if (currentGroup.items.length > 0 || currentGroup.header) {
    groups.push(currentGroup);
  }

  const isMultiTrack = groups.some((g) => g.header !== null);

  const toggleSection = (headerId: string) => {
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(headerId)) next.delete(headerId);
      else next.add(headerId);
      return next;
    });
  };

  return (
    <nav className="space-y-1">
      {groups.map((group) => {
        const isCollapsed = collapsed.has(group.headerId);
        const groupHasCurrent = group.items.some(
          (item) => item.globalIndex === currentScreenIndex,
        );

        return (
          <div key={group.headerId}>
            {/* Section header button (multi-track only) */}
            {isMultiTrack && group.header && (
              <button
                onClick={() => toggleSection(group.headerId)}
                className={`w-full text-left px-3 py-1.5 rounded-md text-xs font-semibold uppercase tracking-wider flex items-center justify-between transition-colors mt-2 ${
                  groupHasCurrent
                    ? "text-copper-700 bg-copper-50"
                    : "text-stone-500 hover:bg-stone-50"
                }`}
              >
                <span>{group.header.title}</span>
                <span className="text-stone-400 text-xs">{isCollapsed ? "▶" : "▼"}</span>
              </button>
            )}

            {/* Screen items within this group */}
            {!isCollapsed && (
              <div className={isMultiTrack && group.header ? "pl-2 mt-0.5 space-y-0.5" : "space-y-1"}>
                {group.items.map(({ screenId, globalIndex }) => {
                  const screen = screens.find((s) => s.id === screenId);
                  if (!screen) return null;

                  const isCurrent = globalIndex === currentScreenIndex;
                  const isComplete = getScreenCompleteness(screen, answers);
                  const isPast = globalIndex < currentScreenIndex;

                  return (
                    <button
                      key={screenId}
                      onClick={() => onNavigate(globalIndex)}
                      className={`w-full text-left px-3 py-2 rounded-md text-sm flex items-center gap-2 transition-colors ${
                        isCurrent
                          ? "bg-copper-50 text-copper-800 font-medium"
                          : isPast
                            ? "text-stone-800 hover:bg-stone-100"
                            : "text-stone-600 hover:bg-stone-50"
                      }`}
                    >
                      <span className="flex-shrink-0">
                        {isComplete === "complete" ? (
                          <span className="inline-flex h-5 w-5 items-center justify-center rounded-full bg-sage-100 text-sage-600 text-xs">
                            &#10003;
                          </span>
                        ) : isComplete === "partial" ? (
                          <span className="inline-flex h-5 w-5 items-center justify-center rounded-full bg-amber-100 text-amber-600 text-xs">
                            &#9679;
                          </span>
                        ) : (
                          <span className="inline-flex h-5 w-5 items-center justify-center rounded-full bg-stone-100 text-stone-400 text-xs">
                            {globalIndex + 1}
                          </span>
                        )}
                      </span>
                      <span className="truncate">{screen.title}</span>
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}
    </nav>
  );
}

/**
 * Get fields actually visible on this screen, respecting conditionalOn and gated logic.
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

function getScreenCompleteness(
  screen: ScreenDef,
  answers: Record<string, AnswerEntry>,
): "complete" | "partial" | "empty" {
  const visibleFields = getVisibleFields(screen, answers);
  const requiredFields = visibleFields.filter(
    (f) => f.required && f.type !== "hidden" && f.type !== "read-only",
  );

  if (requiredFields.length === 0) {
    const anyAnswered = visibleFields.some(
      (f) => answers[f.id]?.state === "answered",
    );
    return anyAnswered ? "complete" : "empty";
  }

  let answered = 0;
  for (const f of requiredFields) {
    const entry = answers[f.id];
    if (entry && (entry.state === "answered" || entry.state === "idk")) {
      answered++;
    }
  }

  if (answered === 0) return "empty";
  if (answered >= requiredFields.length) return "complete";
  return "partial";
}
