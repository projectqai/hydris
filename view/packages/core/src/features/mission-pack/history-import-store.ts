import { create } from "zustand";

export type ReviewChannel = {
  topic: string;
  schema: string;
  /** messages on it; undefined when the file does not count them */
  messages?: number;
  /** the node makes it anew from the world and never imports it, so it is not a choice */
  derived: boolean;
  checked: boolean;
};

/** A routing channel of a recording ("" the default channel), as its
 * hydris/index attachment lists it. */
export type ReviewRouting = { name: string; checked: boolean };

export type ReviewFile = {
  name: string;
  /** the routing channels its hydris/index lists, and whether some entities have none
   * (internal), each to choose. null when the file has no index (not a Hydris recording), so all
   * of it is imported */
  routing: { channels: ReviewRouting[]; internal: boolean; internalChecked: boolean } | null;
  /** ms since the epoch, when the file says */
  start?: number;
  end?: number;
  attachments: number;
} & (
  | { channels: ReviewChannel[] }
  /** No channels are known, so all of it is imported. Either the file was cut short before its
   * summary, or the summary could not be read and `unreadable` says why. */
  | { channels: null; unreadable?: string }
);

export type HistoryImportState = {
  /** reading: the files' summaries are read; review: their channels are
   * shown, to choose; importing: a file is sent, merged as it arrives;
   * finishing: all of it is in, the last of it is merged */
  phase: "idle" | "reading" | "review" | "importing" | "finishing" | "done" | "error";
  review: ReviewFile[];
  confirm: (() => void) | null;
  file: string;
  index: number;
  count: number;
  /** of the file sent (and so merged), 0..1; -1 when not known */
  share: number;
  messages: number;
  from?: string;
  to?: string;
  error?: string;
  /** set when an import starts; the view opens on it */
  startedAt: number;
  cancel: (() => void) | null;
};

export const useHistoryImportStore = create<HistoryImportState>()(() => ({
  phase: "idle",
  review: [],
  confirm: null,
  file: "",
  index: 0,
  count: 0,
  share: 0,
  messages: 0,
  startedAt: 0,
  cancel: null,
}));

/** Drops a review left without importing. An import that runs or ended stays as it is. */
export function dropReview() {
  if (useHistoryImportStore.getState().phase !== "review") return;

  useHistoryImportStore.setState({ phase: "idle", review: [], confirm: null });
}
