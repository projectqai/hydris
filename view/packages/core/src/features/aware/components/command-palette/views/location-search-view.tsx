import { Empty, EmptyDescription, EmptyMedia, EmptyTitle } from "@hydris/ui/empty-state";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { cn } from "@hydris/ui/lib/utils";
import { Tag } from "@hydris/ui/tag";
import { MapPin } from "lucide-react-native";
import { ActivityIndicator, Platform, Pressable, Text, View } from "react-native";

import type { useLocationSearch } from "./use-location-search";

function formatResult(displayName: string): { primary: string; secondary: string } {
  const parts = displayName.split(",").map((s) => s.trim());
  const primary = parts[0] || displayName;
  const secondary = parts.slice(1, 3).join(", ");

  return { primary, secondary };
}

export function LocationResultRow({
  primary,
  secondary,
  tag,
}: {
  primary: string;
  secondary: string;
  tag?: string;
}) {
  const t = useThemeColors();

  return (
    <View className="flex-row items-center gap-3 px-4 py-3">
      <View className="bg-surface-overlay/6 size-8 items-center justify-center rounded">
        <MapPin size={16} strokeWidth={2} color={t.iconMuted} />
      </View>
      <View className="flex-1 gap-0.5">
        <Text className="font-sans-medium text-foreground text-sm" numberOfLines={1}>
          {primary}
        </Text>
        {secondary ? (
          <Text className="text-muted-foreground font-sans text-xs" numberOfLines={1}>
            {secondary}
          </Text>
        ) : null}
      </View>
      {tag ? <Tag>{tag}</Tag> : null}
    </View>
  );
}

export function LocationSearchView({ search }: { search: ReturnType<typeof useLocationSearch> }) {
  const t = useThemeColors();

  const {
    query,
    results,
    status,
    inputProps,
    listId,
    optionId,
    setHighlightedIndex,
    setHighlightedEl,
    selectedResult,
  } = search;

  if (!query.trim()) return null;

  if (status === "pending") {
    return (
      <View className="flex-1 items-center justify-center">
        <ActivityIndicator size="small" color={t.iconMuted} accessibilityLabel="Searching" />
      </View>
    );
  }

  if (status === "error") {
    return (
      <View className="flex-1 items-center justify-center">
        <Empty>
          <EmptyMedia icon={MapPin} />
          <EmptyTitle>Search failed</EmptyTitle>
          <EmptyDescription>Try a different search term</EmptyDescription>
        </Empty>
      </View>
    );
  }

  if (results.length === 0) {
    return (
      <View className="flex-1 items-center justify-center">
        <Empty>
          <EmptyMedia icon={MapPin} />
          <EmptyTitle>No results found</EmptyTitle>
          <EmptyDescription>Try a different search term</EmptyDescription>
        </Empty>
      </View>
    );
  }

  return (
    <View>
      <View accessibilityLiveRegion="polite" className="sr-only">
        <Text>
          {results.length} {results.length === 1 ? "result" : "results"}
        </Text>
      </View>
      <View
        nativeID={listId}
        // @ts-expect-error listbox is a React Native Web role
        role={Platform.OS === "web" ? "listbox" : undefined}
        accessibilityLabel="Address results"
      >
        {results.map((item, index) => {
          const { primary, secondary } = formatResult(item.display_name);
          const isSelected = item.place_id === selectedResult?.place_id;

          return (
            <Pressable
              key={item.place_id}
              nativeID={optionId(item.place_id)}
              ref={isSelected ? setHighlightedEl : undefined}
              onPress={() => {
                setHighlightedIndex(index);

                if (Platform.OS === "web") document.getElementById(inputProps.nativeID)?.focus();
              }}
              role="option"
              aria-selected={isSelected}
              tabIndex={-1}
              className={cn(
                "active:bg-surface-overlay/8",
                isSelected ? "bg-surface-overlay/8" : "hover:bg-surface-overlay/5",
              )}
            >
              <LocationResultRow primary={primary} secondary={secondary} />
            </Pressable>
          );
        })}
      </View>
    </View>
  );
}
