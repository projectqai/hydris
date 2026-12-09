import type { AppStateStatus } from "react-native";
import { AppState, Platform } from "react-native";

import type { MediaSession } from "../components/video-stream/media-session";
import { getMediaSession } from "../components/video-stream/use-media-subscription";
import { useChatStore } from "./chat-store";
import { useEntityStore } from "./entity-store";
import { useHistoryStore } from "./history-store";

const CLOSE_AFTER_HIDDEN_MS = 10_000;

type Visibility =
  | { kind: "visible" }
  // a hidden web tab keeps its streams, so live changes and alarms still arrive
  | { kind: "hiddenOpen" }
  | { kind: "hidden"; since: number; closeTimer: ReturnType<typeof setTimeout> }
  | { kind: "closed" };

function stopStreams() {
  useEntityStore.getState().stopStream();
  useChatStore.getState().stopStream();
}

function startStreams() {
  useEntityStore.getState().startStream();
  useChatStore.getState().startStream();
}

type Media = Pick<MediaSession, "suspend" | "resume">;

// a getter, so the media session is created only once the videos stop
export function followAppVisibility(media: () => Media = getMediaSession) {
  let visibility: Visibility = { kind: "visible" };

  // Chrome can freeze a hidden page and its streams can drop, so reconnect at once on resume
  const onResume = () => {
    stopStreams();
    startStreams();
  };

  const onChange = (state: AppStateStatus) => {
    if (state === "background" && visibility.kind === "visible") {
      useHistoryStore.getState().setHidden(true);

      if (Platform.OS === "web") {
        visibility = { kind: "hiddenOpen" };
      } else {
        const closeTimer = setTimeout(() => {
          visibility = { kind: "closed" };
          stopStreams();
          media().suspend();
        }, CLOSE_AFTER_HIDDEN_MS);

        visibility = { kind: "hidden", since: Date.now(), closeTimer };
      }
    }

    if (state !== "active" || visibility.kind === "visible") return;

    useHistoryStore.getState().setHidden(false);

    if (visibility.kind === "hiddenOpen") {
      visibility = { kind: "visible" };

      return;
    }

    if (visibility.kind === "hidden") {
      clearTimeout(visibility.closeTimer);

      // android pauses timers in the background, so the close can still be due on return
      if (Date.now() - visibility.since <= CLOSE_AFTER_HIDDEN_MS) {
        visibility = { kind: "visible" };

        return;
      }
    }

    visibility = { kind: "visible" };
    stopStreams();
    startStreams();
    media().resume();
  };

  onChange(AppState.currentState);
  const subscription = AppState.addEventListener("change", onChange);

  if (Platform.OS === "web") document.addEventListener("resume", onResume);

  return () => {
    subscription.remove();

    if (Platform.OS === "web") document.removeEventListener("resume", onResume);

    if (visibility.kind === "hidden") clearTimeout(visibility.closeTimer);

    // the session outlives this screen, so other videos must not stay suspended
    if (visibility.kind === "closed") media().resume();

    if (visibility.kind !== "visible") useHistoryStore.getState().setHidden(false);
  };
}
