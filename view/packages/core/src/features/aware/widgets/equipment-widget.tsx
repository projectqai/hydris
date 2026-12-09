import { Tile, TileContent } from "@hydris/ui/tile";
import { MetricKind } from "@projectqai/proto/metrics";
import { Gauge } from "lucide-react-native";

import { RecordedFooter } from "../components/recorded-footer";
import { MetricTile, type MetricTileConfig } from "./metric-tile";

export const EQUIPMENT_CONFIG: MetricTileConfig = {
  title: "Equipment",
  icon: Gauge,
  categories: ["equipment"],
  heroPriority: [MetricKind.MetricKindHealth, MetricKind.MetricKindFuel, MetricKind.MetricKindAmmo],
  gaugeRanges: {
    [MetricKind.MetricKindHealth]: { min: 0, max: 100 },
    [MetricKind.MetricKindAmmo]: { min: 0, max: 100 },
    [MetricKind.MetricKindFuel]: { min: 0, max: 100 },
  },
};

export function EquipmentWidget() {
  return (
    <Tile>
      <TileContent>
        <MetricTile config={EQUIPMENT_CONFIG} />
      </TileContent>
      <RecordedFooter />
    </Tile>
  );
}
