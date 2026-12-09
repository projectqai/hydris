import "./text-decoder";

import { createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { HistoryService } from "@projectqai/proto/history";
import { WorldService } from "@projectqai/proto/world";
import Constants from "expo-constants";

import { str } from "../json-field";
import { streamingFetch } from "./streaming-fetch";

function getBaseUrl(): string {
  const configured = str(Constants.expoConfig?.extra?.PUBLIC_HYDRIS_API_URL);

  if (configured) return configured;

  if (process.env.EXPO_OS !== "web") {
    return "http://localhost:50051";
  }

  if (typeof window !== "undefined" && window.location?.origin) {
    return window.location.origin;
  }

  return "http://localhost:50051";
}

export const baseUrl = getBaseUrl();

const transport = createConnectTransport({
  baseUrl,
  useBinaryFormat: true,
  fetch: streamingFetch,
});

export const worldClient = createClient(WorldService, transport);

export const historyClient = createClient(HistoryService, transport);
