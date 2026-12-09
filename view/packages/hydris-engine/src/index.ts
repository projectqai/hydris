import HydrisEngineModule from "./hydris-engine-module";

const isAndroid = process.env.EXPO_OS === "android";

export function requestRequiredPermissions(): Promise<boolean> {
  if (!isAndroid) return Promise.resolve(true);
  return HydrisEngineModule.requestRequiredPermissions();
}

export function startEngineService(): Promise<string> {
  if (!isAndroid) return Promise.resolve("unsupported");
  return HydrisEngineModule.startEngineService();
}

/**
 * Says the UI is up, so the app and the engine may ask for permissions now.
 * Their system dialogs pause the app.
 */
export function uiReady(): Promise<boolean> {
  if (!isAndroid) return Promise.resolve(true);
  return HydrisEngineModule.uiReady();
}

export function stopEngine(): Promise<string> {
  if (!isAndroid) return Promise.resolve("unsupported");
  return HydrisEngineModule.stopEngine();
}

export function isRunning(): Promise<boolean> {
  if (!isAndroid) return Promise.resolve(false);
  return HydrisEngineModule.isRunning();
}
