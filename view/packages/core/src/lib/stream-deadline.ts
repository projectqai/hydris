// The engine sends a heartbeat only after a silent 30 s tick, so a healthy stream can be quiet for
// 60 s.
const SILENCE_LIMIT_MS = 90_000;

export function startStreamDeadline(appSignal: AbortSignal) {
  const controller = new AbortController();
  let lastHeard = Date.now();

  const check = () => {
    const silentFor = Date.now() - lastHeard;

    if (silentFor >= SILENCE_LIMIT_MS) {
      controller.abort(new Error(`stream silent for ${silentFor} ms`));

      return;
    }

    timer = setTimeout(check, SILENCE_LIMIT_MS - silentFor);
  };

  let timer = setTimeout(check, SILENCE_LIMIT_MS);

  const stop = () => {
    clearTimeout(timer);
    appSignal.removeEventListener("abort", onAppAbort);
  };

  const onAppAbort = () => {
    stop();
    controller.abort(appSignal.reason);
  };

  appSignal.addEventListener("abort", onAppAbort);

  return {
    signal: controller.signal,
    heard() {
      lastHeard = Date.now();
    },
    stop,
  };
}
