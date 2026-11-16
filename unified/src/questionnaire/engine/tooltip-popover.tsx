"use client";

import { useState, useRef, useEffect } from "react";
import tooltipsData from "../data/field-tooltips.json";

const tooltips = tooltipsData as Record<string, { text: string; category: string; source: string }>;

interface TooltipPopoverProps {
  tooltipId: string;
}

export function TooltipPopover({ tooltipId }: TooltipPopoverProps) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);

  // Look up tooltip by exact match, then by leaf segment
  const entry = tooltips[tooltipId] ?? tooltips[tooltipId.split(".").pop() ?? ""];

  // Close on click outside
  useEffect(() => {
    if (!open) return;
    function handleClick(e: MouseEvent) {
      if (ref.current && !ref.current.contains(e.target as Node)) {
        setOpen(false);
      }
    }
    document.addEventListener("mousedown", handleClick);
    return () => document.removeEventListener("mousedown", handleClick);
  }, [open]);

  if (!entry) return null;

  return (
    <div className="relative inline-block" ref={ref}>
      <button
        type="button"
        onClick={() => setOpen(!open)}
        className="ml-1 inline-flex h-4 w-4 items-center justify-center rounded-full bg-stone-200 text-xs text-stone-600 hover:bg-stone-200 hover:text-stone-800"
        aria-label="Help"
      >
        ?
      </button>

      {open && (
        <div className="absolute left-0 top-6 z-50 w-72 rounded-lg border border-stone-200 bg-white p-3 shadow-lg">
          <p className="text-sm text-stone-800 leading-relaxed">{entry.text}</p>
          <button
            type="button"
            onClick={() => setOpen(false)}
            className="mt-2 text-xs text-stone-400 hover:text-stone-600"
          >
            Close
          </button>
        </div>
      )}
    </div>
  );
}
