"use client";

interface NavigationBarProps {
  isFirst: boolean;
  isLast: boolean;
  saving: boolean;
  submitting: boolean;
  submitted: boolean;
  onPrev: () => void;
  onNext: () => void;
  onSubmit: () => void;
}

export function NavigationBar({
  isFirst,
  isLast,
  saving,
  submitting,
  submitted,
  onPrev,
  onNext,
  onSubmit,
}: NavigationBarProps) {
  return (
    <div className="flex items-center justify-between border-t border-stone-200 pt-6">
      <button
        type="button"
        onClick={onPrev}
        disabled={isFirst}
        className="rounded-md border border-stone-200 bg-white px-4 py-2 text-sm font-medium text-stone-800 hover:bg-stone-50 disabled:opacity-40 disabled:cursor-not-allowed"
      >
        Back
      </button>

      <div className="flex items-center gap-3">
        {saving && (
          <span className="text-xs text-stone-400">Saving...</span>
        )}

        {isLast ? (
          <button
            type="button"
            onClick={onSubmit}
            disabled={submitting || submitted}
            className="rounded-md bg-sage-800 px-6 py-2 text-sm font-semibold text-white hover:opacity-90 disabled:bg-stone-200 disabled:cursor-not-allowed"
          >
            {submitted ? "Submitted" : submitting ? "Submitting..." : "Review & Submit"}
          </button>
        ) : (
          <button
            type="button"
            onClick={onNext}
            className="rounded-md bg-copper-600 px-6 py-2 text-sm font-semibold text-copper-50 hover:bg-copper-800"
          >
            Next
          </button>
        )}
      </div>
    </div>
  );
}
