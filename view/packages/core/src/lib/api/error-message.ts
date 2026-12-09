import { ConnectError } from "@connectrpc/connect";

// The server's own message, without the status code prefix the client adds
export function errorMessage(err: unknown) {
  if (err instanceof ConnectError) return err.rawMessage;

  return err instanceof Error ? err.message : "";
}
