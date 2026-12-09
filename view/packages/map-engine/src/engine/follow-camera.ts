import type { GeoPosition } from "../types";

// The camera jumps to a position only after the map has drawn it. Markers jump to each reported position, so a
// camera that eases, or that reads data newer than the drawn frame, leaves the marker off centre.
export function createFollowCamera({
  jumpTo,
  onTrackingLost,
}: {
  jumpTo: (position: GeoPosition) => void;
  onTrackingLost: () => void;
}) {
  let last: GeoPosition | null = null;

  return (trackedId: string | null, position: GeoPosition | undefined) => {
    if (!trackedId) {
      last = null;

      return;
    }

    if (!position) {
      if (last) {
        last = null;
        onTrackingLost();
      }

      return;
    }

    if (last && last.lat === position.lat && last.lng === position.lng) return;

    last = { lat: position.lat, lng: position.lng };
    jumpTo(position);
  };
}
