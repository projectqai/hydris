import { create } from "@bufbuild/protobuf";
import { EntityComponent } from "@projectqai/proto/components";
import {
  type Entity,
  type MediaStream as ProtoMediaStream,
  MediaStreamProtocol,
  MediaStreamRole,
  MediaStreamSchema,
} from "@projectqai/proto/world";

// the media server's names of the components it plays (pkg/mediaserver ParseComponent)
export type StreamComponentName = "video_frame" | "image";

type CameraEntity = Pick<Entity, "id" | "camera" | "video" | "stream">;

type StreamEntity = Pick<Entity, "id" | "label" | "device" | "video" | "stream">;

// The entity a camera stream is written to. The main stream goes to the camera itself, other
// encodings to the child named by their role (cam.sub, cam.snapshot).
export function streamEntityIdOf(cameraId: string, stream: ProtoMediaStream): string {
  switch (stream.role) {
    case MediaStreamRole.MediaStreamRoleSub:
      return `${cameraId}.sub`;
    case MediaStreamRole.MediaStreamRoleSnapshot:
      return `${cameraId}.snapshot`;
    default:
      return cameraId;
  }
}

// Video when the entity says what its video is or streams video frames. Otherwise images (JPEG)
// when those are what it streams.
function componentOf(
  entity: Pick<Entity, "video" | "stream"> | undefined,
  stream?: ProtoMediaStream,
): StreamComponentName {
  if (entity?.video) return "video_frame";

  const streamed = entity?.stream?.streams.map((s) => s.component) ?? [];

  if (streamed.includes(EntityComponent.EntityComponentVideoFrame)) return "video_frame";

  if (streamed.includes(EntityComponent.EntityComponentImage)) return "image";

  if (
    stream?.protocol === MediaStreamProtocol.MediaStreamProtocolMjpeg ||
    stream?.protocol === MediaStreamProtocol.MediaStreamProtocolImage ||
    stream?.role === MediaStreamRole.MediaStreamRoleSnapshot
  )
    return "image";

  return "video_frame";
}

// An undeclared child carries a stream when it says what its video is, or the engine sees samples
// or readers on it.
function streams(entity: Pick<Entity, "video" | "stream"> | undefined): boolean {
  return !!(entity?.video || entity?.stream?.streams.length);
}

export type CameraFeed = {
  // describes the media (label, role, size); never played from directly
  stream: ProtoMediaStream;
  // index into entity.camera.streams; -1 for a stream entity no declared stream names
  index: number;
  // the camera or a child; undefined when nothing publishes the stream
  entityId: string | undefined;
  component: StreamComponentName;
  // a web page to embed instead, e.g. a YouTube live stream (MediaStreamProtocolIframe)
  embedUrl: string | undefined;
};

// The camera's feeds: each declared stream with the entity carrying it, or the page to embed. The
// carrier is the camera or a child stream entity among `children` (device.parent = camera). Child
// stream entities that no declared stream names come last.
export function getCameraFeeds(
  entity: CameraEntity | undefined,
  children: readonly StreamEntity[] = [],
): CameraFeed[] {
  if (!entity?.camera) return [];

  const kids = children.filter((c) => c.device?.parent === entity.id && c.id !== entity.id);
  const byId = new Map(kids.map((c) => [c.id, c]));
  // The engine pulls only the first stream written to an entity (builtin/ingress Declarations). A
  // later one written there has no frames of its own.
  const taken = new Set<string>();

  const feeds: CameraFeed[] = entity.camera.streams.map((stream, index) => {
    if (stream.protocol === MediaStreamProtocol.MediaStreamProtocolIframe) {
      return {
        stream,
        index,
        entityId: undefined,
        component: "video_frame",
        embedUrl: stream.url || undefined,
      };
    }

    const id = streamEntityIdOf(entity.id, stream);
    const target = taken.has(id) ? undefined : id === entity.id ? entity : byId.get(id);
    taken.add(id);

    return {
      stream,
      index,
      // A declared source plays once its entity exists. Producers start when someone reads, so
      // nothing streams before a subscription.
      entityId: target ? id : undefined,
      component: componentOf(target, stream),
      embedUrl: undefined,
    };
  });

  for (const child of kids) {
    if (taken.has(child.id) || !streams(child)) continue;

    const suffix = child.id.startsWith(`${entity.id}.`)
      ? child.id.slice(entity.id.length + 1)
      : child.id;

    feeds.push({
      stream: create(MediaStreamSchema, { label: child.label || suffix }),
      index: -1,
      entityId: child.id,
      component: componentOf(child),
      embedUrl: undefined,
    });
  }

  return feeds;
}
