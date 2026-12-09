import type { Entity } from "@projectqai/proto/world";

// The path of GET /artifacts/{id}.
export function artifactPath(
  entity: Pick<Entity, "id" | "lifetime" | "audio">,
  showingHistory: boolean,
  toPlay: boolean,
): string {
  const q = new URLSearchParams();

  // Asks for the artifact as it was when it began, not at the playhead, so scrubbing does not
  // reload a player.
  const lived = entity.lifetime?.from ?? entity.lifetime?.fresh;

  if (showingHistory && lived) {
    // in exact ns, because a rounded time could fall before the artifact began
    q.set("at", (lived.seconds * 1_000_000_000n + BigInt(lived.nanos)).toString());
  }

  // audio of more than two channels plays mixed to one
  if (toPlay && (entity.audio?.channels ?? 0) > 2) {
    q.set("mix", "mono");
    q.set("normalize", "1");
  }

  const query = q.toString();

  return `/artifacts/${encodeURIComponent(entity.id)}${query ? `?${query}` : ""}`;
}
