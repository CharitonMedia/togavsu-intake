"use client";

import { useCallback, useRef, useState } from "react";
import type { FileUploadMeta } from "../definitions/types";
import { MAX_QUESTIONNAIRE_FILE_BYTES } from "@/lib/upload-limits";

interface FileUploadProps {
  fieldId: string;
  matterId: string;
  label: string;
  accept?: string;
  multiple?: boolean;
  maxFiles?: number;
  maxFileSize?: number;
  value: FileUploadMeta[];
  onChange: (files: FileUploadMeta[]) => void;
}

function formatFileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

interface UploadingFile {
  name: string;
  size: number;
}

export function FileUpload({
  fieldId,
  matterId,
  label,
  accept = ".pdf,.jpg,.jpeg,.png",
  multiple = true,
  maxFiles = 10,
  maxFileSize = MAX_QUESTIONNAIRE_FILE_BYTES, // UPLOAD-LIMIT-MARKER
  value,
  onChange,
}: FileUploadProps) {
  const [dragOver, setDragOver] = useState(false);
  const [uploading, setUploading] = useState<UploadingFile[]>([]);
  const [error, setError] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  const isUploading = uploading.length > 0;

  const validateFiles = useCallback(
    (files: File[]): { valid: File[]; error: string | null } => {
      const remainingSlots = maxFiles - value.length;
      if (remainingSlots <= 0) {
        return { valid: [], error: `Maximum of ${maxFiles} files allowed.` };
      }

      const oversized = files.filter((f) => f.size > maxFileSize); // UPLOAD-LIMIT-MARKER
      if (oversized.length > 0) {
        const names = oversized.map((f) => f.name).join(", ");
        return {
          valid: [],
          error: `${oversized.length > 1 ? "Files exceed" : "File exceeds"} the ${formatFileSize(maxFileSize)} limit: ${names}`,
        };
      }

      if (files.length > remainingSlots) {
        return {
          valid: files.slice(0, remainingSlots),
          error: `Only ${remainingSlots} more file${remainingSlots === 1 ? "" : "s"} can be added. The first ${remainingSlots} will be uploaded.`,
        };
      }

      return { valid: files, error: null };
    },
    [maxFiles, maxFileSize, value.length],
  );

  const uploadFiles = useCallback(
    async (files: File[]) => {
      const { valid, error: validationError } = validateFiles(files);
      if (validationError && valid.length === 0) {
        setError(validationError);
        return;
      }
      if (validationError) {
        setError(validationError);
      } else {
        setError(null);
      }

      if (valid.length === 0) return;

      setUploading(valid.map((f) => ({ name: f.name, size: f.size })));

      const newFiles: FileUploadMeta[] = [];

      for (const file of valid) {
        try {
          const formData = new FormData();
          formData.append("file", file);
          formData.append("description", label);

          const res = await fetch(`/api/matters/${matterId}/documents`, {
            method: "POST",
            body: formData,
          });

          if (!res.ok) {
            const body = await res.json().catch(() => ({ error: "Upload failed" }));
            setError(body.error ?? `Failed to upload ${file.name}`);
            setUploading((prev) => prev.filter((u) => u.name !== file.name));
            continue;
          }

          const { document: doc } = await res.json();
          newFiles.push({
            id: doc.id,
            fileName: doc.fileName,
            fileSize: doc.fileSize,
            mimeType: doc.mimeType,
            uploadedAt: doc.createdAt,
          });
          setUploading((prev) => prev.filter((u) => u.name !== file.name));
        } catch {
          setError(`Network error uploading ${file.name}. Please try again.`);
          setUploading((prev) => prev.filter((u) => u.name !== file.name));
        }
      }

      if (newFiles.length > 0) {
        onChange([...value, ...newFiles]);
      }
    },
    [validateFiles, label, matterId, onChange, value],
  );

  const handleDrop = useCallback(
    (e: React.DragEvent) => {
      e.preventDefault();
      e.stopPropagation();
      setDragOver(false);
      if (isUploading) return;
      const files = Array.from(e.dataTransfer.files);
      if (files.length > 0) uploadFiles(files);
    },
    [isUploading, uploadFiles],
  );

  const handleDragOver = useCallback(
    (e: React.DragEvent) => {
      e.preventDefault();
      e.stopPropagation();
      if (!isUploading) setDragOver(true);
    },
    [isUploading],
  );

  const handleDragLeave = useCallback((e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    setDragOver(false);
  }, []);

  const handleInputChange = useCallback(
    (e: React.ChangeEvent<HTMLInputElement>) => {
      const files = Array.from(e.target.files ?? []);
      if (files.length > 0) uploadFiles(files);
      // Reset input so the same file can be selected again
      if (inputRef.current) inputRef.current.value = "";
    },
    [uploadFiles],
  );

  const handleRemove = useCallback(
    async (fileId: string) => {
      try {
        const res = await fetch(`/api/matters/${matterId}/documents/${fileId}`, {
          method: "DELETE",
        });
        if (!res.ok) {
          const body = await res.json().catch(() => ({ error: "Delete failed" }));
          setError(body.error ?? "Failed to remove file.");
          return;
        }
      } catch {
        setError("Network error removing file. Please try again.");
        return;
      }
      setError(null);
      onChange(value.filter((f) => f.id !== fileId));
    },
    [matterId, onChange, value],
  );

  return (
    <div className="space-y-3">
      {/* Drop zone */}
      <button
        type="button"
        onClick={() => !isUploading && inputRef.current?.click()}
        onDrop={handleDrop}
        onDragOver={handleDragOver}
        onDragLeave={handleDragLeave}
        disabled={isUploading}
        className={`
          w-full rounded-md border-2 border-dashed px-6 py-8
          flex flex-col items-center justify-center gap-2
          transition-colors cursor-pointer
          focus:outline-none focus:ring-2 focus:ring-copper-400 focus:ring-offset-2
          disabled:cursor-not-allowed disabled:opacity-60
          ${
            dragOver
              ? "border-copper-200 bg-copper-50"
              : "border-stone-200 bg-stone-50 hover:border-stone-300"
          }
        `}
      >
        {/* Upload arrow icon */}
        <svg
          className={`h-8 w-8 ${dragOver ? "text-copper-600" : "text-stone-400"}`}
          fill="none"
          viewBox="0 0 24 24"
          stroke="currentColor"
          strokeWidth={1.5}
        >
          <path
            strokeLinecap="round"
            strokeLinejoin="round"
            d="M12 16.5V4.5m0 0l-4 4m4-4l4 4M4.5 19.5h15"
          />
        </svg>
        <span className="text-sm text-stone-600">
          Drag files here or click to browse
        </span>
        <span className="text-xs text-stone-400">
          {accept.replace(/\./g, "").toUpperCase().replace(/,/g, ", ")} -- up to{" "}
          {formatFileSize(maxFileSize)} each
        </span>
      </button>

      {/* Hidden file input */}
      <input
        ref={inputRef}
        type="file"
        accept={accept}
        multiple={multiple}
        onChange={handleInputChange}
        className="hidden"
        aria-label={`Upload files for ${label}`}
        id={fieldId}
      />

      {/* Error message */}
      {error && (
        <p className="text-sm text-danger-600" role="alert">
          {error}
        </p>
      )}

      {/* Uploading files */}
      {uploading.length > 0 && (
        <ul className="space-y-1">
          {uploading.map((file) => (
            <li
              key={file.name}
              className="flex items-center gap-3 rounded-md bg-white px-3 py-2 shadow-sm border border-stone-100"
            >
              {/* Spinner */}
              <svg
                className="h-4 w-4 animate-spin text-copper-600 shrink-0"
                viewBox="0 0 24 24"
                fill="none"
              >
                <circle
                  className="opacity-25"
                  cx="12"
                  cy="12"
                  r="10"
                  stroke="currentColor"
                  strokeWidth="4"
                />
                <path
                  className="opacity-75"
                  fill="currentColor"
                  d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z"
                />
              </svg>
              <span className="text-sm text-stone-600 truncate flex-1">
                {file.name}
              </span>
              <span className="text-xs text-stone-400 shrink-0">
                {formatFileSize(file.size)}
              </span>
            </li>
          ))}
        </ul>
      )}

      {/* Uploaded file list */}
      {value.length > 0 && (
        <ul className="space-y-1">
          {value.map((file) => (
            <li
              key={file.id}
              className="flex items-center gap-3 rounded-md bg-white px-3 py-2 shadow-sm border border-stone-100"
            >
              {/* Document icon */}
              <svg
                className="h-4 w-4 text-stone-400 shrink-0"
                fill="none"
                viewBox="0 0 24 24"
                stroke="currentColor"
                strokeWidth={1.5}
              >
                <path
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  d="M19.5 14.25v-2.625a3.375 3.375 0 00-3.375-3.375h-1.5A1.125 1.125 0 0113.5 7.125v-1.5a3.375 3.375 0 00-3.375-3.375H8.25m2.25 0H5.625c-.621 0-1.125.504-1.125 1.125v17.25c0 .621.504 1.125 1.125 1.125h12.75c.621 0 1.125-.504 1.125-1.125V11.25a9 9 0 00-9-9z"
                />
              </svg>
              <span
                className="text-sm text-stone-800 truncate flex-1"
                title={file.fileName}
              >
                {file.fileName}
              </span>
              <span className="text-xs text-stone-400 shrink-0">
                {formatFileSize(file.fileSize)}
              </span>
              <button
                type="button"
                onClick={() => handleRemove(file.id)}
                className="shrink-0 rounded p-0.5 text-stone-400 hover:text-danger-600 hover:bg-stone-50 transition-colors"
                aria-label={`Remove ${file.fileName}`}
              >
                <svg
                  className="h-4 w-4"
                  fill="none"
                  viewBox="0 0 24 24"
                  stroke="currentColor"
                  strokeWidth={2}
                >
                  <path
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    d="M6 18L18 6M6 6l12 12"
                  />
                </svg>
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
