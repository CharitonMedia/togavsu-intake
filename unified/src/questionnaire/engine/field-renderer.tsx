"use client";

import { useCallback } from "react";
import type { AnswerEntry, FieldDef, FieldValue, FileUploadMeta, RepeatingEntry } from "../definitions/types";
import { RepeatingGroup } from "./repeating-group";
import { FileUpload } from "./file-upload";
import { TooltipPopover } from "./tooltip-popover";

interface FieldRendererProps {
  field: FieldDef;
  entry: AnswerEntry | undefined;
  onSet: (fieldId: string, value: FieldValue) => void;
  onIdk: (fieldId: string) => void;
  answers: Record<string, AnswerEntry>;
  matterType: string;
  matterId: string;
}

export function FieldRenderer({ field, entry, onSet, onIdk, answers, matterType, matterId }: FieldRendererProps) {
  const value = entry?.value ?? field.defaultValue ?? null;
  const isIdk = entry?.state === "idk";

  const handleChange = useCallback(
    (v: FieldValue) => onSet(field.id, v),
    [field.id, onSet],
  );

  const handleIdk = useCallback(() => onIdk(field.id), [field.id, onIdk]);

  // Hidden fields render nothing visible
  if (field.type === "hidden") return null;

  // Read-only fields
  if (field.type === "read-only") {
    const displayValue = field.readOnlyValue ?? (value as string) ?? "—";
    return (
      <div className="space-y-1">
        <label className="block text-sm font-medium text-stone-800">{field.label}</label>
        <div className="rounded-md bg-stone-50 px-3 py-2 text-sm text-stone-600 border border-stone-200">
          {displayValue}
        </div>
        {field.helpText && <p className="text-xs text-stone-600">{field.helpText}</p>}
      </div>
    );
  }

  // File upload
  if (field.type === "file") {
    return (
      <div className="space-y-1">
        <label className="block text-sm font-medium text-stone-800">{field.label}</label>
        <FileUpload
          fieldId={field.id}
          matterId={matterId}
          label={field.label}
          accept={field.accept}
          multiple={field.multiple}
          maxFiles={field.maxFiles}
          maxFileSize={field.maxFileSize}
          value={(value as FileUploadMeta[]) ?? []}
          onChange={(files) => handleChange(files)}
        />
        {field.helpText && <p className="text-xs text-stone-600">{field.helpText}</p>}
      </div>
    );
  }

  // Repeating group
  if (field.type === "repeating") {
    return (
      <RepeatingGroup
        field={field}
        entries={(value as RepeatingEntry[]) ?? []}
        onChange={(entries) => handleChange(entries)}
        answers={answers}
        matterType={matterType}
      />
    );
  }

  return (
    <div className="space-y-1">
      <label htmlFor={field.id} className="block text-sm font-medium text-stone-800">
        {field.label}
        {field.required && <span className="text-danger-600 ml-1">*</span>}
        {field.tooltipId && <TooltipPopover tooltipId={field.tooltipId} />}
        {isIdk && (
          <span className="ml-2 inline-flex items-center rounded bg-amber-100 px-1.5 py-0.5 text-xs text-amber-700">
            I don&apos;t know
          </span>
        )}
      </label>

      {!isIdk && renderInput(field, value, handleChange)}

      {field.helpText && <p className="text-xs text-stone-600">{field.helpText}</p>}

      {field.allowIdk && !isIdk && (
        <button
          type="button"
          onClick={handleIdk}
          className="text-xs text-amber-600 hover:text-amber-700 underline"
        >
          I don&apos;t know
        </button>
      )}
      {isIdk && (
        <button
          type="button"
          onClick={() => handleChange(field.defaultValue ?? "")}
          className="text-xs text-copper-600 hover:text-copper-800 underline"
        >
          Clear &ldquo;I don&apos;t know&rdquo; and answer
        </button>
      )}
    </div>
  );
}

function renderInput(
  field: FieldDef,
  value: FieldValue,
  onChange: (v: FieldValue) => void,
) {
  const inputClasses =
    "mt-1 block w-full rounded-md border border-stone-200 px-3 py-2 text-sm shadow-sm focus:border-copper-400 focus:ring-1 focus:ring-copper-400";

  switch (field.type) {
    case "text":
      return (
        <input
          id={field.id}
          type="text"
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          placeholder={field.placeholder}
          className={inputClasses}
        />
      );

    case "email":
      return (
        <input
          id={field.id}
          type="email"
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          placeholder={field.placeholder}
          className={inputClasses}
        />
      );

    case "tel":
      return (
        <input
          id={field.id}
          type="tel"
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          placeholder={field.placeholder}
          className={inputClasses}
        />
      );

    case "textarea":
      return (
        <textarea
          id={field.id}
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          placeholder={field.placeholder}
          rows={4}
          className={inputClasses}
        />
      );

    case "number":
      return (
        <input
          id={field.id}
          type="number"
          value={value !== null && value !== undefined ? String(value) : ""}
          onChange={(e) => onChange(e.target.value ? Number(e.target.value) : null)}
          min={field.min}
          max={field.max}
          className={inputClasses}
        />
      );

    case "date":
      return (
        <input
          id={field.id}
          type="date"
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          className={inputClasses}
        />
      );

    case "select":
      return (
        <select
          id={field.id}
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          className={inputClasses}
        >
          <option value="">Select...</option>
          {field.options?.map((opt) => (
            <option key={opt.value} value={opt.value}>
              {opt.label}
            </option>
          ))}
        </select>
      );

    case "multi-select": {
      const selected = (value as string[]) ?? [];
      return (
        <div className="mt-1 space-y-2">
          {field.options?.map((opt) => (
            <label key={opt.value} className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={selected.includes(opt.value)}
                onChange={(e) => {
                  if (e.target.checked) {
                    onChange([...selected, opt.value]);
                  } else {
                    onChange(selected.filter((v) => v !== opt.value));
                  }
                }}
                className="rounded border-stone-200"
              />
              {opt.label}
            </label>
          ))}
        </div>
      );
    }

    case "boolean":
      return (
        <div className="mt-1 flex gap-4">
          <label className="flex items-center gap-2 text-sm">
            <input
              type="radio"
              name={field.id}
              checked={value === true}
              onChange={() => onChange(true)}
              className="border-stone-200 text-copper-600"
            />
            Yes
          </label>
          <label className="flex items-center gap-2 text-sm">
            <input
              type="radio"
              name={field.id}
              checked={value === false}
              onChange={() => onChange(false)}
              className="border-stone-200 text-copper-600"
            />
            No
          </label>
        </div>
      );

    case "radio":
      return (
        <div className="mt-1 space-y-2">
          {field.options?.map((opt) => (
            <label key={opt.value} className="flex items-center gap-2 text-sm">
              <input
                type="radio"
                name={field.id}
                checked={value === opt.value}
                onChange={() => onChange(opt.value)}
                className="border-stone-200 text-copper-600"
              />
              {opt.label}
            </label>
          ))}
        </div>
      );

    case "masked":
      return (
        <MaskedInput
          id={field.id}
          value={(value as string) ?? ""}
          onChange={(v) => onChange(v)}
        />
      );

    case "address":
      return (
        <input
          id={field.id}
          type="text"
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          placeholder={field.placeholder ?? "Full address"}
          className={inputClasses}
        />
      );

    default:
      return (
        <input
          id={field.id}
          type="text"
          value={(value as string) ?? ""}
          onChange={(e) => onChange(e.target.value)}
          className={inputClasses}
        />
      );
  }
}

function MaskedInput({
  id,
  value,
  onChange,
}: {
  id: string;
  value: string;
  onChange: (v: string) => void;
}) {
  // Format SSN: XXX-XX-XXXX
  const formatSSN = (raw: string) => {
    const digits = raw.replace(/\D/g, "").slice(0, 9);
    if (digits.length <= 3) return digits;
    if (digits.length <= 5) return `${digits.slice(0, 3)}-${digits.slice(3)}`;
    return `${digits.slice(0, 3)}-${digits.slice(3, 5)}-${digits.slice(5)}`;
  };

  // Display masked: only show last 4
  const display = value.length === 11 ? `***-**-${value.slice(7)}` : value;

  return (
    <input
      id={id}
      type="text"
      value={display}
      onChange={(e) => {
        // If the user is typing, work with raw digits
        const raw = e.target.value.replace(/[*-]/g, "");
        onChange(formatSSN(raw));
      }}
      onFocus={(e) => {
        // Show full value on focus for editing
        e.target.value = value;
      }}
      placeholder="XXX-XX-XXXX"
      className="mt-1 block w-full rounded-md border border-stone-200 px-3 py-2 text-sm shadow-sm focus:border-copper-400 focus:ring-1 focus:ring-copper-400 font-mono"
      maxLength={11}
      autoComplete="off"
    />
  );
}
