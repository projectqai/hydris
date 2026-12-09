// What survives JSON.stringify and JSON.parse unchanged. A Set, Map or Date does not, so it is left out.
// An undefined field is dropped by the round trip, which leaves an optional field optional.
export type JsonSafe =
  | string
  | number
  | boolean
  | null
  | readonly JsonSafe[]
  | { [key: string]: JsonSafe | undefined };

export type Json<T> = string & { readonly __json: T };

export function encodeJson<T extends JsonSafe>(value: T): Json<T> {
  // SAFETY: a brand on the string that encodes value
  return JSON.stringify(value) as Json<T>;
}

export function decodeJson<T>(json: Json<T>): T {
  // SAFETY: only encodeJson makes a Json<T>, from a JsonSafe T
  // eslint-disable-next-line no-restricted-syntax -- the one place the brand is read back
  return JSON.parse(json) as T;
}
