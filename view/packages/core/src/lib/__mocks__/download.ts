import { fn } from "storybook/test";

import type * as real from "../download";

export const streamDownload = fn<typeof real.streamDownload>(async () => {
  throw new Error("streamDownload called from a story");
}).mockName("streamDownload");

export class DownloadDismissed extends Error {}
