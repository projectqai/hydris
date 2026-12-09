import { ControlButton, ControlInput } from "@hydris/ui/controls";
import { SegmentedControl } from "@hydris/ui/segmented-control";
import { useEffect, useRef, useState } from "react";
import { Platform, ScrollView, Text, type TextInput, View } from "react-native";

import { mapEngineActions } from "../../../store/map-engine-store";
import {
  createCoordinateChangeHandler,
  formatCoordinateCopyValue,
  formatMgrs,
  parseCoord,
  toMgrs,
} from "../../../utils/format-coordinates";
import {
  getAddressTarget,
  getGoToZoom,
  type GoToTarget,
  parseMgrsTarget,
} from "../../../utils/go-to-target";
import { CoordinateFields, CoordinatePasteHint } from "../../coordinate-fields";
import { LocationResultRow, LocationSearchView } from "./location-search-view";
import { useLocationSearch } from "./use-location-search";

type CoordinateFormat = "address" | "mgrs" | "latlng";

const FORMATS: { id: CoordinateFormat; label: string }[] = [
  { id: "address", label: "Address" },
  { id: "mgrs", label: "MGRS" },
  { id: "latlng", label: "Lat / Long" },
];

export function GoToView({ onClose, autoFocus }: { onClose: () => void; autoFocus: boolean }) {
  const inputRef = useRef<TextInput>(null);
  const [format, setFormat] = useState<CoordinateFormat>("address");
  const [address, setAddress] = useState("");
  const [mgrs, setMgrs] = useState("");
  const [lat, setLat] = useState("");
  const [lng, setLng] = useState("");
  const mgrsTarget = format === "mgrs" ? parseMgrsTarget(mgrs) : null;
  const latitude = parseCoord(lat, -90, 90);
  const longitude = parseCoord(lng, -180, 180);

  const latlngTarget =
    latitude != null && longitude != null ? { lat: latitude, lng: longitude } : null;

  const locationSearch = useLocationSearch(format === "address" ? address : "", (result) =>
    goTo(getAddressTarget(result)),
  );

  const addressTarget = locationSearch.selectedResult
    ? getAddressTarget(locationSearch.selectedResult)
    : null;

  const targets: Record<CoordinateFormat, GoToTarget | null> = {
    address: addressTarget,
    mgrs: mgrsTarget,
    latlng: latlngTarget,
  };

  const target = targets[format];

  const handleChange = createCoordinateChangeHandler({
    setMode: setFormat,
    setLat,
    setLng,
    setMgrs,
  });

  function goTo(destination: GoToTarget | null = target) {
    if (!destination) return;

    const zoom = getGoToZoom(
      destination,
      mapEngineActions.getView().zoom,
      mapEngineActions.getViewport(),
    );

    mapEngineActions.flyTo(destination.lat, destination.lng, undefined, undefined, zoom);
    onClose();
  }

  useEffect(() => {
    if (!autoFocus || Platform.OS !== "web") return;

    const timer = setTimeout(() => inputRef.current?.focus(), 100);

    return () => clearTimeout(timer);
  }, [autoFocus, format]);

  return (
    <ScrollView
      className="flex-1"
      contentContainerClassName="px-4 py-2"
      keyboardShouldPersistTaps="handled"
    >
      <View className="gap-3 py-3">
        <SegmentedControl
          tabs={FORMATS}
          activeTab={format}
          onTabChange={setFormat}
          className="p-0"
        />
        <View className="bg-surface-overlay/6 h-px" />

        {format === "address" ? (
          <>
            <View className="gap-1.5">
              <Text className="text-foreground font-sans-medium text-sm">Address</Text>
              <ControlInput
                ref={inputRef}
                {...locationSearch.inputProps}
                value={address}
                onChangeText={setAddress}
                placeholder="Search address or place..."
                autoComplete="off"
                returnKeyType="search"
                onSubmitEditing={() => goTo()}
                accessibilityLabel="Address"
              />
            </View>
            <LocationSearchView search={locationSearch} />
          </>
        ) : (
          <>
            <CoordinateFields
              format={format}
              lat={lat}
              lng={lng}
              mgrs={mgrs}
              onChange={handleChange}
              onSubmitEditing={() => goTo()}
              returnKeyType="go"
              activeInputRef={inputRef}
            />
            <CoordinatePasteHint />

            <View accessibilityLiveRegion="polite" className="bg-surface-overlay/8">
              {format === "mgrs" && mgrsTarget && (
                <LocationResultRow
                  primary={formatMgrs(mgrs)}
                  secondary={formatCoordinateCopyValue(mgrsTarget.lat, mgrsTarget.lng)}
                  tag={mgrsTarget.precision}
                />
              )}
              {format === "latlng" && latlngTarget && (
                <LocationResultRow
                  primary={formatCoordinateCopyValue(latlngTarget.lat, latlngTarget.lng)}
                  secondary={
                    formatMgrs(toMgrs(latlngTarget.lat, latlngTarget.lng)) || "MGRS unavailable"
                  }
                />
              )}
            </View>
          </>
        )}

        <ControlButton
          onPress={() => goTo()}
          label="Go to"
          variant={target ? "success" : "default"}
          disabled={!target}
          size="lg"
          fullWidth
          labelClassName="font-mono text-xs font-semibold uppercase"
          className="mt-3"
          accessibilityLabel="Go to coordinates"
        />
      </View>
    </ScrollView>
  );
}
