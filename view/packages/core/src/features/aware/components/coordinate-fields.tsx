import { ControlInput } from "@hydris/ui/controls";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { ClipboardPaste } from "lucide-react-native";
import type { Ref } from "react";
import { Platform, Text, type TextInput, type TextInputProps, View } from "react-native";

import type { CoordFormat } from "../store/map-store";
import type { createCoordinateChangeHandler } from "../utils/format-coordinates";

type CoordinateFieldsProps = {
  format: CoordFormat;
  lat: string;
  lng: string;
  mgrs: string;
  onChange: ReturnType<typeof createCoordinateChangeHandler>;
  onSubmitEditing: TextInputProps["onSubmitEditing"];
  returnKeyType?: TextInputProps["returnKeyType"];
  activeInputRef?: Ref<TextInput>;
};

export function CoordinateFields({
  format,
  lat,
  lng,
  mgrs,
  onChange,
  onSubmitEditing,
  returnKeyType,
  activeInputRef,
}: CoordinateFieldsProps) {
  const numberKeyboard = Platform.OS === "web" ? "numeric" : "default";
  const selectOnFocus = Platform.OS === "web";

  if (format === "mgrs") {
    return (
      <View className="gap-1.5">
        <Text className="text-foreground font-sans-medium text-sm">MGRS</Text>
        <ControlInput
          ref={activeInputRef}
          value={mgrs}
          onChangeText={(value) => onChange(value, "mgrs")}
          placeholder="33T XP 04897 12345"
          autoComplete="off"
          autoCapitalize="characters"
          selectTextOnFocus={selectOnFocus}
          returnKeyType={returnKeyType}
          onSubmitEditing={onSubmitEditing}
          accessibilityLabel="MGRS grid reference"
        />
      </View>
    );
  }

  return (
    <>
      <View className="gap-1.5">
        <Text className="text-foreground font-sans-medium text-sm">Latitude</Text>
        <ControlInput
          ref={activeInputRef}
          value={lat}
          onChangeText={(value) => onChange(value, "lat")}
          placeholder="-90 to 90"
          keyboardType={numberKeyboard}
          autoComplete="off"
          selectTextOnFocus={selectOnFocus}
          returnKeyType={returnKeyType}
          onSubmitEditing={onSubmitEditing}
          accessibilityLabel="Latitude"
        />
      </View>
      <View className="gap-1.5">
        <Text className="text-foreground font-sans-medium text-sm">Longitude</Text>
        <ControlInput
          value={lng}
          onChangeText={(value) => onChange(value, "lng")}
          placeholder="-180 to 180"
          keyboardType={numberKeyboard}
          autoComplete="off"
          selectTextOnFocus={selectOnFocus}
          returnKeyType={returnKeyType}
          onSubmitEditing={onSubmitEditing}
          accessibilityLabel="Longitude"
        />
      </View>
    </>
  );
}

export function CoordinatePasteHint() {
  const t = useThemeColors();

  return (
    <View className="flex-row items-center gap-1.5">
      <ClipboardPaste size={15} strokeWidth={2} color={t.iconMuted} />
      <Text className="text-muted-foreground font-mono text-xs" numberOfLines={1}>
        Paste lat/long or MGRS to autofill
      </Text>
    </View>
  );
}
