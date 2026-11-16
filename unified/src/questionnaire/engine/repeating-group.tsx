"use client";

import { useCallback } from "react";
import type { FieldDef, AnswerEntry, RepeatingEntry } from "../definitions/types";
import { isRepeatingFieldVisible } from "./conditions";

interface RepeatingGroupProps {
  field: FieldDef;
  entries: RepeatingEntry[];
  onChange: (entries: RepeatingEntry[]) => void;
  answers: Record<string, AnswerEntry>;
  matterType: string;
}

export function RepeatingGroup({ field, entries, onChange }: RepeatingGroupProps) {
  const subFields = field.fields ?? [];

  const addEntry = useCallback(() => {
    const newEntry: RepeatingEntry = { _id: crypto.randomUUID() };
    for (const sf of subFields) {
      newEntry[sf.id] = sf.defaultValue ?? null;
    }
    onChange([...entries, newEntry]);
  }, [entries, onChange, subFields]);

  const removeEntry = useCallback(
    (id: string) => {
      onChange(entries.filter((e) => e._id !== id));
    },
    [entries, onChange],
  );

  const updateEntry = useCallback(
    (id: string, subFieldId: string, value: unknown) => {
      onChange(
        entries.map((e) =>
          e._id === id ? { ...e, [subFieldId]: value as RepeatingEntry[keyof RepeatingEntry] } : e,
        ) as RepeatingEntry[],
      );
    },
    [entries, onChange],
  );

  const moveUp = useCallback(
    (index: number) => {
      if (index === 0) return;
      const next = [...entries];
      [next[index - 1], next[index]] = [next[index], next[index - 1]];
      onChange(next);
    },
    [entries, onChange],
  );

  const moveDown = useCallback(
    (index: number) => {
      if (index === entries.length - 1) return;
      const next = [...entries];
      [next[index], next[index + 1]] = [next[index + 1], next[index]];
      onChange(next);
    },
    [entries, onChange],
  );

  const canRemove = !field.minEntries || entries.length > field.minEntries;
  const canAdd = !field.maxEntries || entries.length < field.maxEntries;

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between">
        <label className="block text-sm font-medium text-stone-800">
          {field.label}
          {field.required && <span className="text-danger-600 ml-1">*</span>}
        </label>
        {canAdd && (
          <button
            type="button"
            onClick={addEntry}
            className="inline-flex items-center gap-1 rounded-md bg-copper-50 px-2.5 py-1 text-xs font-medium text-copper-800 hover:bg-copper-100"
          >
            + Add
          </button>
        )}
      </div>

      {field.helpText && <p className="text-xs text-stone-600">{field.helpText}</p>}

      {entries.length === 0 && (
        <div className="rounded-md border border-dashed border-stone-200 p-4 text-center text-sm text-stone-600">
          No entries yet. Click &ldquo;+ Add&rdquo; to begin.
        </div>
      )}

      {entries.map((entry, index) => (
        <div
          key={entry._id}
          className="rounded-md border border-stone-200 bg-stone-50 p-4 space-y-3"
        >
          <div className="flex items-center justify-between">
            <span className="text-xs font-medium text-stone-600">
              #{index + 1}
            </span>
            <div className="flex items-center gap-1">
              {entries.length > 1 && (
                <>
                  <button
                    type="button"
                    onClick={() => moveUp(index)}
                    disabled={index === 0}
                    className="rounded p-1 text-stone-400 hover:text-stone-600 disabled:opacity-30"
                    title="Move up"
                  >
                    &uarr;
                  </button>
                  <button
                    type="button"
                    onClick={() => moveDown(index)}
                    disabled={index === entries.length - 1}
                    className="rounded p-1 text-stone-400 hover:text-stone-600 disabled:opacity-30"
                    title="Move down"
                  >
                    &darr;
                  </button>
                </>
              )}
              {canRemove && (
                <button
                  type="button"
                  onClick={() => removeEntry(entry._id)}
                  className="rounded p-1 text-danger-600 hover:text-danger-600"
                  title="Remove"
                >
                  &times;
                </button>
              )}
            </div>
          </div>

          {subFields.map((sf) => {
            if (!isRepeatingFieldVisible(sf, entry)) return null;

            const inputClasses =
              "mt-1 block w-full rounded-md border border-stone-200 px-3 py-2 text-sm shadow-sm focus:border-copper-400 focus:ring-1 focus:ring-copper-400";
            const val = entry[sf.id];

            return (
              <div key={sf.id} className="space-y-1">
                <label className="block text-xs font-medium text-stone-600">
                  {sf.label}
                  {sf.required && <span className="text-danger-600 ml-0.5">*</span>}
                </label>

                {sf.type === "select" ? (
                  <select
                    value={(val as string) ?? ""}
                    onChange={(e) => updateEntry(entry._id, sf.id, e.target.value)}
                    className={inputClasses}
                  >
                    <option value="">Select...</option>
                    {sf.options?.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label}
                      </option>
                    ))}
                  </select>
                ) : sf.type === "boolean" ? (
                  <div className="mt-1 flex gap-4">
                    <label className="flex items-center gap-1 text-xs">
                      <input
                        type="radio"
                        checked={val === true}
                        onChange={() => updateEntry(entry._id, sf.id, true)}
                        className="border-stone-200 text-copper-600"
                      />
                      Yes
                    </label>
                    <label className="flex items-center gap-1 text-xs">
                      <input
                        type="radio"
                        checked={val === false}
                        onChange={() => updateEntry(entry._id, sf.id, false)}
                        className="border-stone-200 text-copper-600"
                      />
                      No
                    </label>
                  </div>
                ) : sf.type === "date" ? (
                  <input
                    type="date"
                    value={(val as string) ?? ""}
                    onChange={(e) => updateEntry(entry._id, sf.id, e.target.value)}
                    className={inputClasses}
                  />
                ) : (
                  <input
                    type="text"
                    value={(val as string) ?? ""}
                    onChange={(e) => updateEntry(entry._id, sf.id, e.target.value)}
                    placeholder={sf.placeholder}
                    className={inputClasses}
                  />
                )}
              </div>
            );
          })}
        </div>
      ))}
    </div>
  );
}
