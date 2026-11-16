"use client";

import { useMemo, useEffect, useRef } from "react";
import type { TrackDef } from "../definitions/types";
import { useQuestionnaire } from "./use-questionnaire";
import { useFmt } from "@/lib/time-zone-context";
import { ScreenRenderer } from "./screen-renderer";
import { NavigationBar } from "./navigation-bar";
import { SidebarProgress } from "./sidebar-progress";
import { ReviewScreen } from "./review-screen";
import { SessionGuard } from "./session-guard";
import { computeDerivedValues } from "./computations";
import { evaluateCondition } from "./conditions";

interface QuestionnaireEngineProps {
  matterId: string;
  matterType: string;
  track: TrackDef;
}

export function QuestionnaireEngine({ matterId, matterType, track }: QuestionnaireEngineProps) {
  const { fmtTime } = useFmt();
  const {
    state,
    currentScreen,
    isFirstScreen,
    isLastScreen,
    progress,
    setAnswer,
    setIdk,
    navigateNext,
    navigatePrev,
    navigateTo,
    saveDirty,
    submit,
  } = useQuestionnaire({
    matterId,
    trackId: track.id,
    matterType,
    screens: track.screens,
  });

  const isReviewScreen = isLastScreen && state.hydrated;
  const defaultsSeeded = useRef(false);

  // Seed default values into the answer map on first hydration.
  // Fields with defaultValue render the default in the UI, but the answer
  // map has no entry — so review/sidebar see them as "unanswered."
  // This effect writes them as "answered" so the entire system is consistent.
  useEffect(() => {
    if (!state.hydrated || defaultsSeeded.current) return;
    defaultsSeeded.current = true;

    const toSeed: Array<{ fieldId: string; value: import("../definitions/types").FieldValue }> = [];

    for (const screen of track.screens) {
      // Skip screens that aren't visible (screen-level conditional)
      if (screen.conditionalOn && !evaluateCondition(screen.conditionalOn, state.answers, matterType)) {
        continue;
      }

      for (const field of screen.fields) {
        // Skip fields that already have an answer
        if (state.answers[field.id]) continue;

        // Skip hidden and read-only — they don't need answer entries
        if (field.type === "hidden" || field.type === "read-only") continue;

        // Skip fields that aren't visible (field-level conditional)
        if (field.conditionalOn && !evaluateCondition(field.conditionalOn, state.answers, matterType)) {
          continue;
        }

        // Seed the default value
        if (field.defaultValue !== undefined && field.defaultValue !== null) {
          toSeed.push({ fieldId: field.id, value: field.defaultValue });
        }
      }
    }

    // Batch-set all defaults
    for (const { fieldId, value } of toSeed) {
      setAnswer(fieldId, value);
    }
  }, [state.hydrated, state.answers, track.screens, matterType, setAnswer]);

  // Auto-compute derived values when answers change
  useEffect(() => {
    if (!state.hydrated) return;
    const computed = computeDerivedValues(state.answers);

    // Apply auto-computed values to fields that have autoCompute set
    for (const screen of track.screens) {
      for (const field of screen.fields) {
        if (field.autoCompute && computed[field.autoCompute]) {
          const current = state.answers[field.id];
          const computedVal = computed[field.autoCompute];
          // Only auto-fill if user hasn't manually answered
          if (!current || current.state !== "answered") {
            setAnswer(field.id, computedVal);
          }
        }
      }
    }
  }, [state.hydrated, state.answers, track.screens, setAnswer]);

  // Memoize screen lookup for review
  const screenLookup = useMemo(() => {
    const map = new Map<string, (typeof track.screens)[number]>();
    for (const s of track.screens) map.set(s.id, s);
    return map;
  }, [track.screens]);

  if (!state.hydrated) {
    return (
      <div className="flex min-h-[40vh] items-center justify-center">
        <div className="text-center">
          <div className="mx-auto h-8 w-8 animate-spin rounded-full border-2 border-stone-200 border-t-copper-600" />
          <p className="mt-3 text-sm text-stone-600">Loading your questionnaire...</p>
        </div>
      </div>
    );
  }

  if (state.submitted) {
    return (
      <div className="flex min-h-[40vh] items-center justify-center">
        <div className="text-center max-w-md">
          <div className="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-full bg-sage-100">
            <span className="text-sage-600 text-xl">&#10003;</span>
          </div>
          <h2 className="text-xl font-semibold text-stone-950">Questionnaire Submitted</h2>
          <p className="mt-2 text-sm text-stone-600">
            Your intake questionnaire has been submitted for attorney review.
            You will be notified when your documents are ready.
          </p>
          <div className="mt-6 flex flex-col gap-3 sm:flex-row sm:justify-center">
            <a
              href={`/dashboard/review?matterId=${matterId}`}
              className="rounded-md bg-copper-600 px-5 py-2.5 text-sm font-medium text-copper-50 hover:bg-copper-800"
            >
              Review Your Submission
            </a>
            <a
              href="/dashboard"
              className="rounded-md border border-stone-200 bg-white px-5 py-2.5 text-sm font-medium text-stone-700 hover:bg-stone-50"
            >
              Back to Dashboard
            </a>
          </div>
        </div>
      </div>
    );
  }

  if (state.error && !state.hydrated) {
    return (
      <div className="flex min-h-[40vh] items-center justify-center">
        <div className="text-center max-w-md">
          <h2 className="text-lg font-semibold text-danger-700">Error</h2>
          <p className="mt-2 text-sm text-stone-600">{state.error}</p>
          <button
            onClick={() => window.location.reload()}
            className="mt-4 rounded-md bg-copper-600 px-4 py-2 text-sm text-copper-50 hover:bg-copper-800"
          >
            Retry
          </button>
        </div>
      </div>
    );
  }

  return (
    <SessionGuard matterId={matterId} onSave={saveDirty}>
    <div className="flex gap-8 max-w-6xl mx-auto">
      {/* Sidebar */}
      <div className="hidden lg:block w-64 flex-shrink-0">
        <div className="sticky top-6">
          <div className="mb-4">
            <div className="text-xs font-medium text-stone-600 mb-1">
              Progress: {Math.round(progress)}%
            </div>
            <div className="h-1.5 w-full rounded-full bg-stone-200">
              <div
                className="h-1.5 rounded-full bg-copper-600 transition-all duration-300"
                style={{ width: `${progress}%` }}
              />
            </div>
          </div>

          <SidebarProgress
            screens={track.screens}
            visibleScreenIds={state.visibleScreenIds}
            currentScreenIndex={state.currentScreenIndex}
            answers={state.answers}
            onNavigate={navigateTo}
          />
        </div>
      </div>

      {/* Main content */}
      <div className="flex-1 min-w-0 max-w-2xl">
        {/* Mobile progress bar */}
        <div className="lg:hidden mb-6">
          <div className="flex items-center justify-between text-xs text-stone-600 mb-1">
            <span>
              Step {state.currentScreenIndex + 1} of {state.visibleScreenIds.length}
            </span>
            <span>{Math.round(progress)}%</span>
          </div>
          <div className="h-1.5 w-full rounded-full bg-stone-200">
            <div
              className="h-1.5 rounded-full bg-copper-600 transition-all duration-300"
              style={{ width: `${progress}%` }}
            />
          </div>
        </div>

        {/* Save status */}
        <div className="flex items-center justify-end mb-4 h-5">
          {state.saving && (
            <span className="text-xs text-stone-400">Saving...</span>
          )}
          {!state.saving && state.lastSavedAt && (
            <span className="text-xs text-stone-400">
              Saved {fmtTime(state.lastSavedAt)}
            </span>
          )}
          {state.error && (
            <span className="text-xs text-danger-600">{state.error}</span>
          )}
        </div>

        {/* Screen content */}
        {isReviewScreen ? (
          <ReviewScreen
            screens={track.screens}
            visibleScreenIds={state.visibleScreenIds}
            answers={state.answers}
            screenLookup={screenLookup}
            onEditSection={(index) => navigateTo(index)}
          />
        ) : currentScreen ? (
          <ScreenRenderer
            screen={currentScreen}
            answers={state.answers}
            matterType={matterType}
            matterId={matterId}
            onSet={setAnswer}
            onIdk={setIdk}
          />
        ) : null}

        {/* Navigation */}
        <div className="mt-8">
          <NavigationBar
            isFirst={isFirstScreen}
            isLast={isLastScreen}
            saving={state.saving}
            submitting={state.submitting}
            submitted={state.submitted}
            onPrev={navigatePrev}
            onNext={navigateNext}
            onSubmit={submit}
          />
        </div>
      </div>
    </div>
    </SessionGuard>
  );
}
