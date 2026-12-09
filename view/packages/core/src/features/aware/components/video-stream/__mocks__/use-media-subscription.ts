import { fn } from "storybook/test";

import type * as real from "../use-media-subscription";

const subscription: ReturnType<typeof real.useMediaSubscription> = {
  stream: null,
  receiver: null,
  connectionState: "connecting",
  error: null,
  source: { kind: "live" },
  mode: null,
  delayMs: null,
  retry: fn().mockName("retry"),
  frame: fn().mockName("frame"),
};

export const useMediaSubscription = fn<typeof real.useMediaSubscription>(
  () => subscription,
).mockName("useMediaSubscription");

export const useSyncDelay = fn<typeof real.useSyncDelay>(() => null).mockName("useSyncDelay");

export const useLiveStreams = fn<typeof real.useLiveStreams>(() => "").mockName("useLiveStreams");

export const getMediaSession = fn<typeof real.getMediaSession>(() => {
  throw new Error("getMediaSession called from a story");
}).mockName("getMediaSession");
