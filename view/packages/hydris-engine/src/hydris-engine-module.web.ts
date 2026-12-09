export default null as unknown as {
  requestRequiredPermissions(): Promise<boolean>;
  startEngineService(): Promise<string>;
  uiReady(): Promise<boolean>;
  stopEngine(): Promise<string>;
  isRunning(): Promise<boolean>;
};
