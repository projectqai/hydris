import { TextDecoder } from "@exodus/bytes/encoding-lite.js";

// Hermes has no TextDecoder, and the JS one Expo installs is slow on the many short strings protobuf decodes.
// protobuf-es keeps the first decoder it sees, so this must run before the first decode.
globalThis.TextDecoder = TextDecoder;
