"use client";

import { useReducer, useCallback, useEffect, useRef } from "react";
import type {
  AnswerMap,
  FieldValue,
  QuestionnaireState,
  QuestionnaireAction,
  ScreenDef,
} from "../definitions/types";
import { computeVisibleScreens } from "./conditions";

function questionnaireReducer(
  state: QuestionnaireState,
  action: QuestionnaireAction,
): QuestionnaireState {
  switch (action.type) {
    case "HYDRATE":
      return {
        ...state,
        answers: action.answers,
        currentScreenIndex: action.screenIndex,
        hydrated: true,
        dirty: new Set(),
      };

    case "SET_ANSWER": {
      const newDirty = new Set(state.dirty);
      newDirty.add(action.fieldId);
      return {
        ...state,
        answers: {
          ...state.answers,
          [action.fieldId]: { value: action.value, state: "answered" },
        },
        dirty: newDirty,
      };
    }

    case "SET_IDK": {
      const newDirty = new Set(state.dirty);
      newDirty.add(action.fieldId);
      return {
        ...state,
        answers: {
          ...state.answers,
          [action.fieldId]: { value: "__IDK__", state: "idk" },
        },
        dirty: newDirty,
      };
    }

    case "SKIP_FIELD": {
      const newDirty = new Set(state.dirty);
      newDirty.add(action.fieldId);
      return {
        ...state,
        answers: {
          ...state.answers,
          [action.fieldId]: { value: null, state: "skipped" },
        },
        dirty: newDirty,
      };
    }

    case "CLEAR_ANSWER": {
      const { [action.fieldId]: _, ...rest } = state.answers;
      const newDirty = new Set(state.dirty);
      newDirty.add(action.fieldId);
      return { ...state, answers: rest, dirty: newDirty };
    }

    case "NAVIGATE_NEXT": {
      const nextIdx = Math.min(
        state.currentScreenIndex + 1,
        state.visibleScreenIds.length - 1,
      );
      return { ...state, currentScreenIndex: nextIdx };
    }

    case "NAVIGATE_PREV": {
      const prevIdx = Math.max(state.currentScreenIndex - 1, 0);
      return { ...state, currentScreenIndex: prevIdx };
    }

    case "NAVIGATE_TO":
      return { ...state, currentScreenIndex: action.screenIndex };

    case "RECOMPUTE_VISIBILITY":
      return {
        ...state,
        visibleScreenIds: action.visibleScreenIds,
        // Clamp screen index if it now exceeds the visible list
        currentScreenIndex: Math.min(
          state.currentScreenIndex,
          action.visibleScreenIds.length - 1,
        ),
      };

    case "SAVE_START":
      return { ...state, saving: true };

    case "SAVE_SUCCESS":
      return { ...state, saving: false, lastSavedAt: action.savedAt, error: null };

    case "SAVE_ERROR":
      return { ...state, saving: false, error: action.error };

    case "MARK_CLEAN": {
      const newDirty = new Set(state.dirty);
      for (const id of action.fieldIds) newDirty.delete(id);
      return { ...state, dirty: newDirty };
    }

    case "SUBMIT_START":
      return { ...state, submitting: true };

    case "SUBMIT_SUCCESS":
      return { ...state, submitting: false, submitted: true, error: null };

    case "SUBMIT_ERROR":
      return { ...state, submitting: false, error: action.error };

    case "SET_ERROR":
      return { ...state, error: action.error };

    default:
      return state;
  }
}

function createInitialState(matterId: string, trackId: string): QuestionnaireState {
  return {
    matterId,
    trackId,
    answers: {},
    currentScreenIndex: 0,
    visibleScreenIds: [],
    dirty: new Set(),
    saving: false,
    lastSavedAt: null,
    submitting: false,
    submitted: false,
    hydrated: false,
    error: null,
  };
}

interface UseQuestionnaireOptions {
  matterId: string;
  trackId: string;
  matterType: string;
  screens: ScreenDef[];
}

export function useQuestionnaire({ matterId, trackId, matterType, screens }: UseQuestionnaireOptions) {
  const [state, dispatch] = useReducer(
    questionnaireReducer,
    { matterId, trackId },
    ({ matterId, trackId }) => createInitialState(matterId, trackId),
  );

  const saveTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const autoSaveTimerRef = useRef<ReturnType<typeof setInterval> | null>(null);
  const screensRef = useRef(screens);
  const matterTypeRef = useRef(matterType);
  // Keep the latest props for the hydrate continuation (declared before it, so it runs first).
  useEffect(() => {
    screensRef.current = screens;
    matterTypeRef.current = matterType;
  });

  // Recompute visible screens when answers change
  useEffect(() => {
    const visible = computeVisibleScreens(screens, state.answers, matterType);
    // Only dispatch if the list actually changed
    const currentStr = state.visibleScreenIds.join(",");
    const newStr = visible.join(",");
    if (currentStr !== newStr) {
      dispatch({ type: "RECOMPUTE_VISIBILITY", visibleScreenIds: visible });
    }
  }, [screens, state.answers, matterType, state.visibleScreenIds]);

  // Hydrate from server on mount
  useEffect(() => {
    let cancelled = false;
    async function hydrate() {
      try {
        const res = await fetch(`/api/matters/${matterId}/answers`);
        if (!res.ok) throw new Error("Failed to load answers");
        const data = await res.json();
        if (cancelled) return;
        const answers: AnswerMap = {};
        if (data.answers && typeof data.answers === "object") {
          for (const [fieldId, entry] of Object.entries(data.answers)) {
            const e = entry as { value: FieldValue; state: string };
            answers[fieldId] = { value: e.value, state: e.state as "answered" | "skipped" | "idk" };
          }
        }
        // Restore screen position from hash or saved position
        const hash = window.location.hash.replace("#", "");
        const visible = computeVisibleScreens(screensRef.current, answers, matterTypeRef.current);
        let screenIndex = 0;
        if (hash) {
          const idx = visible.indexOf(hash);
          if (idx >= 0) screenIndex = idx;
        } else if (data.currentScreenId) {
          const idx = visible.indexOf(data.currentScreenId);
          if (idx >= 0) screenIndex = idx;
        }
        dispatch({ type: "HYDRATE", answers, screenIndex });
      } catch {
        dispatch({ type: "SET_ERROR", error: "Failed to load your saved answers. Please refresh the page." });
      }
    }
    hydrate();
    return () => { cancelled = true; };
  }, [matterId]);

  // Save dirty fields to server (debounced)
  const saveDirty = useCallback(async () => {
    if (state.dirty.size === 0) return;
    const dirtyFields = [...state.dirty];
    const patch: Record<string, { value: FieldValue; state: string }> = {};
    for (const fieldId of dirtyFields) {
      const entry = state.answers[fieldId];
      if (entry) {
        patch[fieldId] = { value: entry.value, state: entry.state };
      } else {
        patch[fieldId] = { value: null, state: "na" };
      }
    }
    // Include current screen position
    const currentScreenId = state.visibleScreenIds[state.currentScreenIndex] ?? null;

    dispatch({ type: "SAVE_START" });
    try {
      const res = await fetch(`/api/matters/${state.matterId}/answers`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ answers: patch, currentScreenId }),
      });
      if (!res.ok) throw new Error("Save failed");
      dispatch({ type: "SAVE_SUCCESS", savedAt: new Date() });
      dispatch({ type: "MARK_CLEAN", fieldIds: dirtyFields });
    } catch {
      dispatch({ type: "SAVE_ERROR", error: "Failed to save. Your answers are safe locally." });
    }
  }, [state.dirty, state.answers, state.matterId, state.visibleScreenIds, state.currentScreenIndex]);

  // Debounced save: 500ms after last change
  useEffect(() => {
    if (state.dirty.size === 0 || !state.hydrated) return;
    if (saveTimerRef.current) clearTimeout(saveTimerRef.current);
    saveTimerRef.current = setTimeout(() => {
      saveDirty();
    }, 500);
    return () => {
      if (saveTimerRef.current) clearTimeout(saveTimerRef.current);
    };
  }, [state.dirty, state.hydrated, saveDirty]);

  // Auto-save every 60 seconds
  useEffect(() => {
    if (!state.hydrated) return;
    autoSaveTimerRef.current = setInterval(() => {
      saveDirty();
    }, 60_000);
    return () => {
      if (autoSaveTimerRef.current) clearInterval(autoSaveTimerRef.current);
    };
  }, [state.hydrated, saveDirty]);

  // Update URL hash on navigation
  useEffect(() => {
    const screenId = state.visibleScreenIds[state.currentScreenIndex];
    if (screenId && state.hydrated) {
      window.history.replaceState(null, "", `#${screenId}`);
    }
  }, [state.currentScreenIndex, state.visibleScreenIds, state.hydrated]);

  // Action helpers
  const setAnswer = useCallback((fieldId: string, value: FieldValue) => {
    dispatch({ type: "SET_ANSWER", fieldId, value });
  }, []);

  const setIdk = useCallback((fieldId: string) => {
    dispatch({ type: "SET_IDK", fieldId });
  }, []);

  const skipField = useCallback((fieldId: string) => {
    dispatch({ type: "SKIP_FIELD", fieldId });
  }, []);

  const clearAnswer = useCallback((fieldId: string) => {
    dispatch({ type: "CLEAR_ANSWER", fieldId });
  }, []);

  const navigateNext = useCallback(() => {
    dispatch({ type: "NAVIGATE_NEXT" });
  }, []);

  const navigatePrev = useCallback(() => {
    dispatch({ type: "NAVIGATE_PREV" });
  }, []);

  const navigateTo = useCallback((screenIndex: number) => {
    dispatch({ type: "NAVIGATE_TO", screenIndex });
  }, []);

  const submit = useCallback(async () => {
    // Save any remaining dirty fields first
    await saveDirty();
    dispatch({ type: "SUBMIT_START" });
    try {
      const res = await fetch(`/api/matters/${state.matterId}/submit`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ trackId: state.trackId }),
      });
      if (!res.ok) {
        const data = await res.json().catch(() => ({ error: "Submission failed" }));
        throw new Error(data.error || "Submission failed");
      }
      dispatch({ type: "SUBMIT_SUCCESS" });
    } catch (err) {
      dispatch({
        type: "SUBMIT_ERROR",
        error: err instanceof Error ? err.message : "Submission failed",
      });
    }
  }, [saveDirty, state.matterId, state.trackId]);

  // Derived values
  const currentScreenId = state.visibleScreenIds[state.currentScreenIndex] ?? null;
  const currentScreen = screens.find((s) => s.id === currentScreenId) ?? null;
  const isFirstScreen = state.currentScreenIndex === 0;
  const isLastScreen = state.currentScreenIndex === state.visibleScreenIds.length - 1;
  const progress = state.visibleScreenIds.length > 0
    ? ((state.currentScreenIndex + 1) / state.visibleScreenIds.length) * 100
    : 0;

  return {
    state,
    dispatch,
    currentScreen,
    currentScreenId,
    isFirstScreen,
    isLastScreen,
    progress,
    setAnswer,
    setIdk,
    skipField,
    clearAnswer,
    navigateNext,
    navigatePrev,
    navigateTo,
    saveDirty,
    submit,
  };
}
