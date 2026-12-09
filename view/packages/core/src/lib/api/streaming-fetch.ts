// Browsers stream fetch bodies natively. Importing nitro-fetch here would only add its web stub, whose
// NitroFetch proxy warns each time Fast Refresh probes it for $$typeof.
export const streamingFetch: typeof globalThis.fetch = (input, init) =>
  globalThis.fetch(input, init);
