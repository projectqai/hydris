import { ControlButton, ControlInput } from "@hydris/ui/controls";
import { FieldGroup } from "@hydris/ui/field";
import { useKeyboardShortcut } from "@hydris/ui/keyboard";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { ScrollArea } from "@hydris/ui/scroll-area";
import { SegmentedControl } from "@hydris/ui/segmented-control";
import { GridType } from "@ngageoint/mgrs-js";
import { X } from "lucide-react-native";
import { useState } from "react";
import { Platform, Pressable, Text, View } from "react-native";

import type { CoordFormat } from "../store/map-store";
import { useMapStore } from "../store/map-store";
import {
  createCoordinateChangeHandler,
  parseAltitude,
  parseCoord,
  parseMgrs,
  toMgrs,
} from "../utils/format-coordinates";
import { CoordinateFields, CoordinatePasteHint } from "./coordinate-fields";
import { PickerModalShell } from "./layout/picker-modal-shell";

const MODES: { id: CoordFormat; label: string }[] = [
  { id: "latlng", label: "Lat / Long" },
  { id: "mgrs", label: "MGRS" },
];

type CoordinateEntryModalProps = {
  initial: { latitude: number; longitude: number; altitude?: number };
  onApply: (coords: { latitude: number; longitude: number; altitude?: number }) => void;
  onClose: () => void;
};

export function CoordinateEntryModal({ initial, onApply, onClose }: CoordinateEntryModalProps) {
  const t = useThemeColors();
  const coordEntryFormat = useMapStore((s) => s.coordEntryFormat);
  const setCoordEntryFormat = useMapStore((s) => s.setCoordEntryFormat);
  const [mode, setMode] = useState<CoordFormat>(coordEntryFormat);
  const [lat, setLat] = useState(() => initial.latitude.toFixed(6));
  const [lng, setLng] = useState(() => initial.longitude.toFixed(6));
  const [mgrs, setMgrs] = useState(() =>
    coordEntryFormat === "mgrs" ? toMgrs(initial.latitude, initial.longitude, GridType.METER) : "",
  );
  const [alt, setAlt] = useState(() =>
    initial.altitude != null ? String(Math.round(initial.altitude)) : "",
  );

  useKeyboardShortcut(
    "Escape",
    () => {
      onClose();

      return true;
    },
    { priority: 200 },
  );

  const latValue = parseCoord(lat, -90, 90);
  const lngValue = parseCoord(lng, -180, 180);
  const mgrsPoint = parseMgrs(mgrs);

  const latlngPoint =
    latValue != null && lngValue != null ? { lat: latValue, lng: lngValue } : null;
  const point = mode === "mgrs" ? mgrsPoint : latlngPoint;

  // altitude is optional: blank (undefined) is fine, non-numeric text (null) blocks apply
  const altValue = alt.trim() === "" ? undefined : parseAltitude(alt);
  const valid = point != null && altValue !== null;

  const latlngMatchesMgrs =
    mgrsPoint != null && lat === mgrsPoint.lat.toFixed(6) && lng === mgrsPoint.lng.toFixed(6);

  const switchMode = (next: CoordFormat) => {
    if (next === mode) return;
    if (next === "mgrs" && latValue != null && lngValue != null) {
      if (!latlngMatchesMgrs) setMgrs(toMgrs(latValue, lngValue, GridType.METER));
    } else if (next === "latlng" && mgrsPoint) {
      setLat(mgrsPoint.lat.toFixed(6));
      setLng(mgrsPoint.lng.toFixed(6));
    }
    setMode(next);
    setCoordEntryFormat(next);
  };

  const handleChange = createCoordinateChangeHandler({ setMode, setLat, setLng, setMgrs, setAlt });

  const apply = () => {
    if (point == null || altValue === null) return;
    onApply({ latitude: point.lat, longitude: point.lng, altitude: altValue });
  };

  const submitOnEnter = Platform.OS === "web";
  const selectOnFocus = Platform.OS === "web";
  const minusKeyOnNumberPad = Platform.OS === "web";

  const submitFromField = submitOnEnter ? apply : undefined;
  const numberKeyboard = minusKeyOnNumberPad ? "numeric" : "default";

  return (
    <PickerModalShell ariaLabel="Enter coordinates" onClose={onClose} maxWidth={440}>
      <View className="flex-row items-center gap-2.5 px-4 py-3">
        <Text className="text-foreground font-sans-medium flex-1 text-sm">Enter coordinates</Text>
        <Pressable onPress={onClose} aria-label="Close" tabIndex={-1} hitSlop={8} className="p-1">
          <X size={14} strokeWidth={2} color={t.iconMuted} />
        </Pressable>
      </View>
      <View className="bg-surface-overlay/6 h-px" />

      <ScrollArea style={{ flex: 1 }} keyboardShouldPersistTaps="handled">
        <View className="gap-3 px-4 py-4">
          <SegmentedControl
            tabs={MODES}
            activeTab={mode}
            onTabChange={switchMode}
            className="p-0"
          />

          <FieldGroup className="gap-3">
            <CoordinateFields
              format={mode}
              lat={lat}
              lng={lng}
              mgrs={mgrs}
              onChange={handleChange}
              onSubmitEditing={submitFromField}
            />

            <View className="gap-1.5">
              <Text className="text-foreground font-sans-medium text-sm">Altitude (m)</Text>
              <ControlInput
                value={alt}
                onChangeText={setAlt}
                placeholder="Optional"
                keyboardType={numberKeyboard}
                autoComplete="off"
                selectTextOnFocus={selectOnFocus}
                onSubmitEditing={submitFromField}
                accessibilityLabel="Altitude in meters"
              />
            </View>
          </FieldGroup>

          <CoordinatePasteHint />

          <ControlButton
            onPress={apply}
            label="Apply"
            variant={valid ? "success" : "default"}
            disabled={!valid}
            size="lg"
            fullWidth
            labelClassName="font-mono text-xs font-semibold uppercase"
            className="mt-1"
            accessibilityLabel="Apply coordinates"
          />
        </View>
      </ScrollArea>
    </PickerModalShell>
  );
}
