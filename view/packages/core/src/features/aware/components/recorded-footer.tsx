import { Badge } from "@hydris/ui/badge";
import { TileFooter } from "@hydris/ui/tile";

import { useEntityStore } from "../store/entity-store";

export function RecordedFooter() {
  const rewound = useEntityStore((state) => state.historyAt !== null);

  if (!rewound) return null;

  return (
    <TileFooter>
      <Badge variant="neutral" size="sm">
        Recorded
      </Badge>
    </TileFooter>
  );
}
