import { fetch as nitroFetch } from "react-native-nitro-fetch";

// On Android nitro-fetch stops reading while JS holds a few unread chunks, so a busy JS thread slows the
// stream and the engine merges the updates it has not sent yet.
export const streamingFetch: typeof globalThis.fetch = (input, init) =>
  nitroFetch(input, { ...init, stream: true });
