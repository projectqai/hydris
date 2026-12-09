import { useListNav } from "@hydris/ui/command-palette/use-list-nav";
import { useEffect, useId, useState } from "react";
import { Platform } from "react-native";

import { type LocationResult, searchLocations } from "../../../../../lib/location-search";

const DEBOUNCE_MS = 300;
const NO_RESULTS: LocationResult[] = [];

type Search =
  | { status: "idle" }
  | { status: "debouncing"; query: string }
  | { status: "fetching"; query: string }
  | { status: "results"; query: string; results: LocationResult[] }
  | { status: "error"; query: string };

export function useLocationSearch(query: string, onActivate: (result: LocationResult) => void) {
  const id = useId();
  const inputId = `${id}-input`;
  const listId = `${id}-results`;
  const [search, setSearch] = useState<Search>({ status: "idle" });

  useEffect(() => {
    if (!query.trim()) {
      setSearch({ status: "idle" });

      return;
    }

    setSearch({ status: "debouncing", query });

    const controller = new AbortController();

    const settle = (next: Search) => {
      if (!controller.signal.aborted) setSearch(next);
    };

    const timer = setTimeout(() => {
      setSearch({ status: "fetching", query });
      searchLocations(query, controller.signal)
        .then((results) => settle({ status: "results", query, results }))
        .catch(() => settle({ status: "error", query }));
    }, DEBOUNCE_MS);

    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [query]);

  const settled =
    (search.status === "results" || search.status === "error") && search.query === query
      ? search
      : null;

  const results = settled?.status === "results" ? settled.results : NO_RESULTS;
  const isFocusOutsideInput = () => Platform.OS === "web" && document.activeElement?.id !== inputId;

  const { highlightedIndex, setHighlightedIndex, setHighlightedEl } = useListNav({
    items: results,
    onActivate,
    resetKey: `${query}:${settled?.status ?? "pending"}`,
    guard: () => !query.trim() || isFocusOutsideInput(),
  });

  const selectedResult = results[highlightedIndex] ?? results[0] ?? null;
  const optionId = (placeId: number) => `${id}-result-${placeId}`;

  const inputProps = {
    nativeID: inputId,
    ...(Platform.OS === "web" && {
      role: "combobox" as const,
      "aria-autocomplete": "list" as const,
      "aria-expanded": results.length > 0,
      "aria-controls": results.length > 0 ? listId : undefined,
      "aria-activedescendant": selectedResult ? optionId(selectedResult.place_id) : undefined,
    }),
  };

  return {
    inputProps,
    listId,
    optionId,
    query,
    results,
    status: settled?.status ?? "pending",
    highlightedIndex,
    setHighlightedIndex,
    setHighlightedEl,
    selectedResult,
  };
}
