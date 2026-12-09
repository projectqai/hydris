import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createMediaSession, holdSubscription, type MediaSession } from "./media-session";
import type { MediaSubKind } from "./types";

// derived from globals, as eslint doesn't know the WebRTC dictionary types
type SdpInit = { type: RTCSessionDescription["type"]; sdp?: string };
type DataChannelInit = Parameters<RTCPeerConnection["createDataChannel"]>[1];
type PeerConfig = ConstructorParameters<typeof RTCPeerConnection>[0];

class FakeDataChannel extends EventTarget {
  readyState: RTCDataChannel["readyState"] = "connecting";
  sent: Record<string, string>[] = [];
  // the next send throws, as a full or closing channel does
  sendThrows = false;

  send(data: string) {
    if (this.sendThrows) {
      this.sendThrows = false;
      throw new Error("RTCDataChannel send queue is full");
    }

    this.sent.push(JSON.parse(data));
  }

  close() {
    if (this.readyState === "closed") return;
    this.readyState = "closed";
    this.dispatchEvent(new Event("close"));
  }

  open() {
    this.readyState = "open";
    this.dispatchEvent(new Event("open"));
  }

  receive(msg: object) {
    this.dispatchEvent(new MessageEvent("message", { data: JSON.stringify(msg) }));
  }
}

class FakeSessionDescription {
  type: RTCSessionDescription["type"];
  sdp: string;

  constructor(init: SdpInit) {
    this.type = init.type;
    this.sdp = init.sdp ?? "";
  }
}

class FakePeerConnection extends EventTarget {
  static instances: FakePeerConnection[] = [];

  iceGatheringState: RTCPeerConnection["iceGatheringState"] = "complete";
  connectionState: RTCPeerConnection["connectionState"] = "new";
  localDescription: SdpInit | null = null;
  remoteDescription: SdpInit | null = null;
  channels: { label: string; init?: DataChannelInit; dc: FakeDataChannel }[] = [];
  closed = false;
  answers = 0;

  constructor(public config: PeerConfig) {
    super();
    FakePeerConnection.instances.push(this);
  }

  get dc() {
    return this.channels[0]!.dc;
  }

  createDataChannel(label: string, init?: DataChannelInit) {
    const dc = new FakeDataChannel();
    this.channels.push({ label, init, dc });

    return dc;
  }

  async createOffer() {
    return { type: "offer" as const, sdp: "client-offer" };
  }

  async createAnswer() {
    return { type: "answer" as const, sdp: `client-answer-${++this.answers}` };
  }

  async setLocalDescription(desc: SdpInit) {
    this.localDescription = desc;
  }

  async setRemoteDescription(desc: SdpInit) {
    this.remoteDescription = desc;
  }

  getReceivers() {
    return [];
  }

  close() {
    this.closed = true;
  }

  emitTrack(streamId: string) {
    const stream = { id: streamId } as MediaStream;
    const event = Object.assign(new Event("track"), { streams: [stream] });
    this.dispatchEvent(event);

    return stream;
  }

  fail() {
    this.connectionState = "failed";
    this.dispatchEvent(new Event("connectionstatechange"));
  }
}

const flush = () => vi.advanceTimersByTimeAsync(0);

let media: MediaSession;
let fetchMock: ReturnType<typeof vi.fn>;

function latestPc() {
  return FakePeerConnection.instances.at(-1)!;
}

async function openSession() {
  await flush();
  const pc = latestPc();
  pc.dc.open();

  return pc;
}

function subscribes(pc: FakePeerConnection) {
  return pc.dc.sent.filter((m) => m.op === "subscribe");
}

beforeEach(() => {
  vi.useFakeTimers();
  FakePeerConnection.instances = [];
  fetchMock = vi.fn(async () => new Response("server-answer", { status: 201 }));
  media = createMediaSession({
    baseUrl: "http://hydris.test:50051",
    RTCPeerConnection: FakePeerConnection as unknown as typeof RTCPeerConnection,
    RTCSessionDescription: FakeSessionDescription as unknown as typeof RTCSessionDescription,
    fetch: fetchMock,
    graceMs: 5000,
  });
});

afterEach(() => {
  media.close();
  vi.useRealTimers();
});

describe("media session", () => {
  it("negotiates one session with a control channel and no media", async () => {
    media.acquire("cam-1", "video/0");
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("connecting");
    await flush();

    const pc = latestPc();
    expect(pc.config).toEqual({ iceServers: [] });
    expect(pc.channels).toMatchObject([{ label: "control", init: { ordered: true } }]);
    expect(fetchMock).toHaveBeenCalledWith("http://hydris.test:50051/media/session", {
      method: "POST",
      headers: { "Content-Type": "application/sdp" },
      body: "client-offer",
      signal: expect.any(AbortSignal),
    });
    expect(pc.remoteDescription).toMatchObject({ type: "answer", sdp: "server-answer" });
  });

  it("subscribes once the channel opens and maps the track by msid", async () => {
    media.acquire("cam-1", "video/1");
    const pc = await openSession();

    const [sub] = subscribes(pc);
    expect(sub).toMatchObject({ op: "subscribe", entity: "cam-1", component: "video/1" });

    const stream = pc.emitTrack(sub!.sub!);
    expect(media.getSnapshot("cam-1", "video/1")).toMatchObject({
      stream,
      connectionState: "connecting",
    });

    pc.dc.receive({ op: "state", sub: sub!.sub, state: "playing", mode: "live", delay_ms: 80 });
    expect(media.getSnapshot("cam-1", "video/1")).toEqual({
      stream,
      connectionState: "connected",
      error: null,
      source: { kind: "live" },
      mode: "live",
      delayMs: 80,
    });
  });

  it("asks for synced by default and keeps a live subscription of the same component apart", async () => {
    media.acquire("cam-1", "video/0");
    media.acquire("cam-1", "video/0", "live");
    const pc = await openSession();

    const [synced, live] = subscribes(pc);
    expect(synced).toMatchObject({ entity: "cam-1", component: "video/0", mode: "synced" });
    expect(live).toMatchObject({ entity: "cam-1", component: "video/0", mode: "live" });
    expect(synced!.sub).not.toBe(live!.sub);
  });

  it("replays as recorded apart from with detections, each seeking on its own", async () => {
    const at = { at: 1_000_000, paused: true, rate: 1, generation: 1 };
    media.acquire("cam-1", "video/0", "replay", at);
    media.acquire("cam-1", "video/0", "replay-live", at);
    const pc = await openSession();

    const [synced, raw] = subscribes(pc);
    expect(synced).toMatchObject({ mode: "synced", at: 1_000_000 });
    expect(raw).toMatchObject({ mode: "live", at: 1_000_000 });
    expect(synced!.sub).not.toBe(raw!.sub);

    const sought = { at: 2_000_000, paused: true, rate: 1, generation: 2 };
    media.seek("cam-1", "video/0", sought, "replay-live");
    expect(pc.dc.sent.filter((m) => m.op === "seek")).toEqual([
      { op: "seek", sub: raw!.sub, at: 2_000_000, paused: true, rate: 1 },
    ]);
  });

  it("replays from a position, apart from live, and sends each new position once", async () => {
    const start = { at: 1_000_000, paused: false, rate: 1, generation: 1 };
    media.acquire("cam-1", "video/0", "replay", start);
    media.acquire("cam-1", "video/0");
    const pc = await openSession();

    const [replay, live] = subscribes(pc);
    expect(replay).toMatchObject({
      entity: "cam-1",
      component: "video/0",
      at: 1_000_000,
      paused: false,
      rate: 1,
    });
    expect(live).not.toHaveProperty("at");
    const seeks = () => pc.dc.sent.filter((m) => m.op === "seek");

    // the position it subscribed with, played on: the server is there already
    vi.advanceTimersByTime(1000);
    media.seek("cam-1", "video/0", { ...start, at: 1_001_000 });
    expect(seeks()).toEqual([]);

    media.seek("cam-1", "video/0", { at: 900_000, paused: false, rate: 1, generation: 2 });
    media.seek("cam-1", "video/0", { at: 900_000, paused: true, rate: 1, generation: 3 });
    // a second view of the same subscription
    media.seek("cam-1", "video/0", { at: 900_000, paused: true, rate: 1, generation: 3 });
    media.seek("cam-1", "video/0", { at: 900_000, paused: false, rate: 4, generation: 4 });
    expect(seeks()).toEqual([
      { op: "seek", sub: replay!.sub, at: 900_000, paused: false, rate: 1 },
      { op: "seek", sub: replay!.sub, at: 900_000, paused: true, rate: 1 },
      { op: "seek", sub: replay!.sub, at: 900_000, paused: false, rate: 4 },
    ]);
  });

  it("replays on the timeline asked, and seeks when it toggles even in place", async () => {
    const held = { at: 1_000_000, paused: true, rate: 1, generation: 1 };
    media.acquire("cam-1", "video/0", "replay", { ...held, timeline: "accepted" });
    const pc = await openSession();
    const [replay] = subscribes(pc);
    expect(replay).toMatchObject({ at: 1_000_000, timeline: "accepted" });
    const seeks = () => pc.dc.sent.filter((m) => m.op === "seek");

    // the same position, as received again: nothing to do
    media.seek("cam-1", "video/0", { ...held, timeline: "accepted" });
    expect(seeks()).toEqual([]);

    // the same position, synced: every frame is elsewhere, so it is sent, and back again too
    media.seek("cam-1", "video/0", { ...held, timeline: "fresh" });
    media.seek("cam-1", "video/0", { ...held, timeline: "accepted" });
    expect(seeks()).toEqual([
      { op: "seek", sub: replay!.sub, at: 1_000_000, paused: true, rate: 1, timeline: "fresh" },
      { op: "seek", sub: replay!.sub, at: 1_000_000, paused: true, rate: 1, timeline: "accepted" },
    ]);
  });

  it("asks for timing and drawing apart, each combination its own subscription", async () => {
    media.acquire("cam-1", "video/0", "synced");
    media.acquire("cam-1", "video/0", "aligned");
    media.acquire("cam-1", "video/0", "live");
    media.acquire("cam-1", "video/0", "live-drawn");
    media.acquire("cam-1", "video/0", "replay-live", {
      at: 1_000_000,
      paused: true,
      rate: 1,
      generation: 1,
    });
    const pc = await openSession();

    const [synced, aligned, live, liveDrawn, replayRaw] = subscribes(pc);
    expect(synced).toMatchObject({ mode: "synced", draw_detections: true });
    expect(aligned).toMatchObject({ mode: "synced", draw_detections: false });
    expect(live).toMatchObject({ mode: "live", draw_detections: false });
    expect(liveDrawn).toMatchObject({ mode: "live", draw_detections: true });
    expect(replayRaw).toMatchObject({ mode: "live", draw_detections: false, at: 1_000_000 });
    expect(new Set([synced, aligned, live, liveDrawn].map((m) => m!.sub)).size).toBe(4);
  });

  it("tells the node's one sync delay and its live streams, apart from replays", async () => {
    media.acquire("cam-1", "video/0");
    media.acquire("cam-2", "video/0");
    media.acquire("cam-3", "video/0", "live");
    media.acquire("cam-4", "video/0", "replay", {
      at: 1_000_000,
      paused: true,
      rate: 1,
      generation: 1,
    });
    const pc = await openSession();
    const [a, b, live, replay] = subscribes(pc);
    let told = 0;
    const stop = media.watchSync(() => told++);
    expect(media.syncDelay()).toBeNull();
    expect(media.liveStreams()).toBe(
      ["cam-1\u0000video/0", "cam-2\u0000video/0", "cam-3\u0000video/0"].join("\n"),
    );

    pc.dc.receive({ op: "state", sub: a!.sub, state: "playing", mode: "synced", delay_ms: 280 });
    pc.dc.receive({ op: "state", sub: b!.sub, state: "playing", mode: "synced", delay_ms: 300 });
    // a live camera and a replay have nothing to do with it
    pc.dc.receive({ op: "state", sub: live!.sub, state: "playing", mode: "live" });
    pc.dc.receive({
      op: "state",
      sub: replay!.sub,
      state: "playing",
      mode: "synced",
      delay_ms: 900,
    });
    expect(media.syncDelay()).toBe(300);
    expect(told).toBeGreaterThan(0);

    // the slower camera goes: the delay is the other one's
    media.release("cam-2", "video/0");
    vi.advanceTimersByTime(60_000);
    expect(media.syncDelay()).toBe(280);
    stop();
  });

  it("sends a new position while playing, however close to where the server plays", async () => {
    const play = { paused: false, rate: 10 };
    media.acquire("cam-1", "video/0", "replay", { at: 1_000_000, ...play, generation: 4 });
    const pc = await openSession();
    const [replay] = subscribes(pc);
    vi.advanceTimersByTime(1_000);

    // the view mounts with the position it subscribed with: the server has it
    media.seek("cam-1", "video/0", { at: 1_010_000, ...play, generation: 4 });
    // a step to an event 0.8 s ahead of where the server plays
    media.seek("cam-1", "video/0", { at: 1_010_800, ...play, generation: 5 });

    expect(pc.dc.sent.filter((m) => m.op === "seek")).toEqual([
      { op: "seek", sub: replay!.sub, at: 1_010_800, paused: false, rate: 10 },
    ]);
  });

  it("subscribes a replay again where it plays now, after a lost session", async () => {
    media.acquire("cam-1", "video/0", "replay", {
      at: 1_000_000,
      paused: false,
      rate: 4,
      generation: 1,
    });
    media.acquire("cam-2", "video/1", "replay-live", {
      at: 2_000_000,
      paused: true,
      rate: 4,
      generation: 1,
    });
    const first = await openSession();

    // the view hands over the same position, played on for 1 s
    await vi.advanceTimersByTimeAsync(1_000);
    media.seek("cam-1", "video/0", { at: 1_004_000, paused: false, rate: 4, generation: 1 });

    await vi.advanceTimersByTimeAsync(2_000);
    first.fail();
    await vi.advanceTimersByTimeAsync(250);
    const second = await openSession();

    // 2.25 s since the handover at 4 times the pace; the paused one stays
    expect(subscribes(second)).toMatchObject([
      { entity: "cam-1", at: 1_013_000, paused: false, rate: 4 },
      { entity: "cam-2", at: 2_000_000, paused: true, rate: 4 },
    ]);
  });

  it("subscribes a replay again where it plays now, after the server says it failed", async () => {
    media.acquire("cam-1", "video/0", "replay", {
      at: 1_000_000,
      paused: false,
      rate: 0.5,
      generation: 1,
    });
    const pc = await openSession();
    const [first] = subscribes(pc);

    await vi.advanceTimersByTimeAsync(3_000);
    pc.dc.receive({ op: "state", sub: first!.sub, state: "error", error: "stream ended" });
    await vi.advanceTimersByTimeAsync(250);

    // 3.25 s at half the pace
    expect(subscribes(pc)[1]).toMatchObject({ at: 1_001_625, paused: false, rate: 0.5 });
  });

  it("says whether each subscription plays live video or the recording", async () => {
    const at = { at: 1_000_000, paused: false, rate: 10, generation: 1 };
    media.acquire("cam-1", "video/0");
    media.acquire("cam-1", "video/0", "live");
    media.acquire("cam-1", "video/0", "replay", at);
    media.acquire("cam-1", "video/0", "replay-live", at);
    const pc = await openSession();

    const [synced, live, replay, raw] = subscribes(pc);
    pc.dc.receive({ op: "state", sub: synced!.sub, state: "playing", mode: "synced" });
    pc.dc.receive({ op: "state", sub: live!.sub, state: "playing", mode: "live" });
    pc.dc.receive({ op: "state", sub: replay!.sub, state: "playing", mode: "synced" });
    pc.dc.receive({ op: "state", sub: raw!.sub, state: "playing", mode: "live" });

    const source = (kind?: MediaSubKind) => media.getSnapshot("cam-1", "video/0", kind).source;
    expect(source()).toEqual({ kind: "live" });
    expect(source("live")).toEqual({ kind: "live" });
    expect(source("replay")).toEqual({ kind: "recorded" });
    expect(source("replay-live")).toEqual({ kind: "recorded" });
  });

  it("says how a synced subscription plays, and when it falls back to live", async () => {
    media.acquire("cam-1", "video/0");
    const pc = await openSession();
    const sub = subscribes(pc)[0]!.sub;

    pc.dc.receive({ op: "state", sub, state: "playing", mode: "synced", delay_ms: 140 });
    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({ mode: "synced", delayMs: 140 });

    // the detector stopped: the server plays it live
    pc.dc.receive({ op: "state", sub, state: "playing", mode: "live", delay_ms: 60 });
    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({ mode: "live", delayMs: 60 });
  });

  it("shares identical subscriptions and unsubscribes after the grace period", async () => {
    const listener = vi.fn();
    media.watch("cam-1", "video/0", listener);
    media.acquire("cam-1", "video/0");
    const pc = await openSession();
    media.acquire("cam-1", "video/0");
    media.acquire("cam-2", "video/0");

    expect(subscribes(pc)).toHaveLength(2);
    expect(FakePeerConnection.instances).toHaveLength(1);
    expect(listener).toHaveBeenCalled();

    const sub = subscribes(pc)[0]!.sub;
    media.release("cam-1", "video/0");
    media.release("cam-1", "video/0");
    await vi.advanceTimersByTimeAsync(4000);
    // remounting within the grace period keeps the server subscription
    media.acquire("cam-1", "video/0");
    await vi.advanceTimersByTimeAsync(5000);
    expect(pc.dc.sent.filter((m) => m.op === "unsubscribe")).toEqual([]);

    media.release("cam-1", "video/0");
    media.release("cam-2", "video/0");
    await vi.advanceTimersByTimeAsync(5000);
    expect(pc.dc.sent.filter((m) => m.op === "unsubscribe").map((m) => m.sub)).toContain(sub);
    expect(pc.closed).toBe(true);
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("idle");
  });

  it("lets a view's old kind go at once, and keeps an unmounted view's for the grace", async () => {
    const view = { current: null };
    let leave = holdSubscription(media, view, "cam-1", "video/0", "synced");
    const pc = await openSession();
    const [synced] = subscribes(pc);
    const unsubscribed = () => pc.dc.sent.filter((m) => m.op === "unsubscribe").map((m) => m.sub);

    // rewound with Raw: the effect cleans up, then runs again with the new kind
    leave();
    const at = { at: 1_000_000, paused: true, rate: 1, generation: 1 };
    leave = holdSubscription(media, view, "cam-1", "video/0", "replay-live", at);
    const [, raw] = subscribes(pc);
    expect(unsubscribed()).toEqual([synced!.sub]);

    leave();
    await vi.advanceTimersByTimeAsync(4000);
    expect(unsubscribed()).toEqual([synced!.sub]);

    await vi.advanceTimersByTimeAsync(1000);
    expect(unsubscribed()).toEqual([synced!.sub, raw!.sub]);
  });

  it("keeps the old kind while another view of the camera still shows it", async () => {
    const tile = { current: null };
    const pane = { current: null };
    const leave = holdSubscription(media, tile, "cam-1", "video/0", "synced");
    holdSubscription(media, pane, "cam-1", "video/0", "synced");
    const pc = await openSession();

    leave();
    holdSubscription(media, tile, "cam-1", "video/0", "live");
    await vi.advanceTimersByTimeAsync(10_000);

    expect(pc.dc.sent.filter((m) => m.op === "unsubscribe")).toEqual([]);
  });

  it("answers server offers in order", async () => {
    media.acquire("cam-1", "video/0");
    const pc = await openSession();

    pc.dc.receive({ op: "offer", sdp: "server-offer-1" });
    pc.dc.receive({ op: "offer", sdp: "server-offer-2" });
    await flush();

    expect(pc.dc.sent.filter((m) => m.op === "answer")).toEqual([
      { op: "answer", sdp: "client-answer-1" },
      { op: "answer", sdp: "client-answer-2" },
    ]);
    expect(pc.remoteDescription).toMatchObject({ type: "offer", sdp: "server-offer-2" });
  });

  it("reconnects with backoff and resubscribes everything", async () => {
    media.acquire("cam-1", "video/0");
    media.acquire("cam-2", "video/1");
    const first = await openSession();
    const firstIds = subscribes(first).map((m) => m.sub);

    first.fail();
    expect(first.closed).toBe(true);
    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({
      stream: null,
      connectionState: "reconnecting",
      error: "Connection lost",
    });

    await vi.advanceTimersByTimeAsync(250);
    const second = await openSession();
    expect(second).not.toBe(first);
    const resubscribed = subscribes(second);
    expect(resubscribed.map((m) => [m.entity, m.component])).toEqual([
      ["cam-1", "video/0"],
      ["cam-2", "video/1"],
    ]);
    expect(resubscribed.map((m) => m.sub)).not.toContain(firstIds[0]);
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("connecting");
  });

  it("drops every subscription while suspended and subscribes them again on resume", async () => {
    media.acquire("cam-1", "video/0", "live");
    media.acquire("cam-2", "video/1", "replay", {
      at: 1_000_000,
      paused: false,
      rate: 4,
      generation: 1,
    });
    media.acquire("cam-3", "video/0", "replay-live", {
      at: 3_000_000,
      paused: false,
      rate: 2,
      generation: 1,
    });
    const first = await openSession();
    first.emitTrack(subscribes(first)[0]!.sub!);
    await vi.advanceTimersByTimeAsync(2_000);

    media.suspend();
    expect(first.closed).toBe(true);

    // the app holds playback when it goes to the background
    media.seek("cam-2", "video/1", { at: 1_500_000, paused: true, rate: 4, generation: 2 });
    await vi.advanceTimersByTimeAsync(60_000);

    expect(FakePeerConnection.instances, "nothing connects while suspended").toHaveLength(1);
    expect(media.getSnapshot("cam-1", "video/0", "live"), "nothing gives up").toMatchObject({
      stream: null,
      connectionState: "reconnecting",
      error: null,
    });

    media.resume();
    const second = await openSession();

    // the held one where it holds, the other 62 s on at twice the pace
    expect(subscribes(second)).toMatchObject([
      { entity: "cam-1", mode: "live" },
      { entity: "cam-2", at: 1_500_000, paused: true },
      { entity: "cam-3", at: 3_124_000, paused: false, rate: 2 },
    ]);
    expect(media.getSnapshot("cam-1", "video/0", "live").connectionState).toBe("connecting");

    second.dc.receive({ op: "state", sub: subscribes(second)[0]!.sub, state: "playing" });
    media.resume();

    expect(media.getSnapshot("cam-1", "video/0", "live").connectionState, "resumed once").toBe(
      "connected",
    );
  });

  it("treats a closed control channel as a lost session", async () => {
    media.acquire("cam-1", "video/0");
    const pc = await openSession();

    pc.dc.close();
    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({
      connectionState: "reconnecting",
      error: "Control channel closed",
    });
  });

  it("reports a failed session POST and retries it", async () => {
    fetchMock.mockResolvedValueOnce(new Response("nope", { status: 503 }));
    media.acquire("cam-1", "video/0");
    await flush();

    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({
      connectionState: "reconnecting",
      error: "Media session error: 503",
    });

    media.retry("cam-1", "video/0");
    await flush();
    expect(FakePeerConnection.instances).toHaveLength(2);
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it.each([
    [403, "policy denied"],
    [400, "WebRTC negotiation failed"],
  ])("stops on a session refused with %i and shows the server's reason", async (status, reason) => {
    fetchMock.mockResolvedValueOnce(new Response(`${reason}\n`, { status }));
    media.acquire("cam-1", "video/0");
    await flush();

    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({
      stream: null,
      connectionState: "failed",
      error: `Could not play video: ${reason}`,
    });

    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchMock).toHaveBeenCalledTimes(1);

    media.retry("cam-1", "video/0");
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("waits for Retry after a refused session, whatever other videos mount", async () => {
    fetchMock.mockResolvedValueOnce(new Response("policy denied", { status: 403 }));
    media.acquire("cam-1", "video/0");
    await flush();

    // the same stream in another kind, and another camera
    media.acquire("cam-1", "video/0", "live");
    media.acquire("cam-2", "video/3", "replay", {
      at: 1_000_000,
      paused: true,
      rate: 1,
      generation: 1,
    });
    await vi.advanceTimersByTimeAsync(60_000);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(media.getSnapshot("cam-2", "video/3", "replay")).toMatchObject({
      connectionState: "failed",
      error: "Could not play video: policy denied",
      source: { kind: "recorded" },
    });

    media.retry("cam-1", "video/0", "live");
    const pc = await openSession();
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(subscribes(pc)).toHaveLength(3);
  });

  it("subscribes again with backoff when the server says a stream failed", async () => {
    media.acquire("cam-6", "video/5");
    const pc = await openSession();
    const [first] = subscribes(pc);
    pc.emitTrack(first!.sub!);
    pc.dc.receive({ op: "state", sub: first!.sub, state: "playing", mode: "synced" });
    media.frame("cam-6", "video/5");

    await vi.advanceTimersByTimeAsync(40_000);
    pc.dc.receive({ op: "state", sub: first!.sub, state: "error", error: "stream ended" });
    expect(media.getSnapshot("cam-6", "video/5")).toMatchObject({
      stream: null,
      connectionState: "reconnecting",
      error: "stream ended",
    });

    // the session ignores stale messages for the failed id
    pc.dc.receive({ op: "state", sub: first!.sub, state: "playing" });
    expect(media.getSnapshot("cam-6", "video/5").connectionState).toBe("reconnecting");

    await vi.advanceTimersByTimeAsync(249);
    expect(subscribes(pc)).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(1);
    const [, second] = subscribes(pc);
    expect(second).toMatchObject({ entity: "cam-6", component: "video/5", mode: "synced" });
    expect(second!.sub).not.toBe(first!.sub);

    // taken again, the camera still down: the reason stays shown and the next try waits longer
    pc.dc.receive({ op: "state", sub: second!.sub, state: "pending" });
    expect(media.getSnapshot("cam-6", "video/5")).toMatchObject({
      connectionState: "reconnecting",
      error: "stream ended",
    });
    pc.dc.receive({ op: "state", sub: second!.sub, state: "error", error: "stream ended" });
    await vi.advanceTimersByTimeAsync(499);
    expect(subscribes(pc)).toHaveLength(2);

    await vi.advanceTimersByTimeAsync(1);
    expect(subscribes(pc)).toHaveLength(3);

    await vi.advanceTimersByTimeAsync(14_249);
    expect(media.getSnapshot("cam-6", "video/5").connectionState).toBe("reconnecting");

    await vi.advanceTimersByTimeAsync(1);
    expect(media.getSnapshot("cam-6", "video/5")).toMatchObject({
      connectionState: "failed",
      error: "stream ended",
    });

    // Retry subscribes at once, and the backoff does not subscribe a second time
    const third = subscribes(pc)[2]!.sub;
    pc.dc.receive({ op: "state", sub: third, state: "error", error: "stream ended" });
    media.retry("cam-6", "video/5");
    expect(subscribes(pc)).toHaveLength(4);

    await vi.advanceTimersByTimeAsync(5_000);
    expect(subscribes(pc)).toHaveLength(4);

    const last = subscribes(pc)[3]!.sub!;
    pc.emitTrack(last);
    pc.dc.receive({ op: "state", sub: last, state: "playing", mode: "synced", delay_ms: 130 });
    expect(media.getSnapshot("cam-6", "video/5")).toMatchObject({
      connectionState: "connected",
      error: null,
    });
  });

  it.each([
    ["the session POST never answers", () => fetchMock.mockReturnValueOnce(new Promise(() => {}))],
    ["the control channel never opens", () => {}],
  ])("replaces an attempt after 15 s when %s", async (_, hang) => {
    hang();
    media.acquire("cam-2", "video/1");
    await flush();
    const first = latestPc();

    await vi.advanceTimersByTimeAsync(14_999);
    expect(media.getSnapshot("cam-2", "video/1").connectionState).toBe("connecting");
    expect(first.closed).toBe(false);

    await vi.advanceTimersByTimeAsync(1);
    expect(media.getSnapshot("cam-2", "video/1")).toMatchObject({
      connectionState: "failed",
      error: "Connection lost",
    });
    expect(first.closed).toBe(true);

    await vi.advanceTimersByTimeAsync(250);
    expect(FakePeerConnection.instances).toHaveLength(2);
  });

  it("lets a view mounted during the backoff wait for it", async () => {
    fetchMock.mockImplementation(async () => new Response("busy", { status: 503 }));
    media.acquire("cam-1", "video/0");
    await flush();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetchMock).toHaveBeenCalledTimes(2);

    media.acquire("cam-3", "video/2");
    await vi.advanceTimersByTimeAsync(499);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(media.getSnapshot("cam-3", "video/2").connectionState).toBe("reconnecting");

    await vi.advanceTimersByTimeAsync(1);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("treats a message it cannot send as a lost session", async () => {
    media.acquire("cam-1", "video/0");
    await flush();
    const first = latestPc();
    first.dc.sendThrows = true;
    first.dc.open();

    expect(first.closed).toBe(true);
    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({
      connectionState: "reconnecting",
      error: "Connection lost",
    });

    await vi.advanceTimersByTimeAsync(250);
    const second = await openSession();
    expect(subscribes(second)).toMatchObject([{ entity: "cam-1", component: "video/0" }]);
  });

  it("fails after 15 s without connecting and keeps trying in the background", async () => {
    fetchMock.mockImplementation(async () => new Response("bad gateway", { status: 502 }));
    media.acquire("cam-4", "video/3");

    await vi.advanceTimersByTimeAsync(14_999);
    expect(media.getSnapshot("cam-4", "video/3").connectionState).toBe("reconnecting");

    await vi.advanceTimersByTimeAsync(1);
    expect(media.getSnapshot("cam-4", "video/3")).toMatchObject({
      connectionState: "failed",
      error: "Media session error: 502",
    });
    // tried at 0, 250, 750, 1750, 3750, 7750 and 12750 ms
    expect(fetchMock).toHaveBeenCalledTimes(7);

    // a failed attempt in the background leaves it failed, not reconnecting
    await vi.advanceTimersByTimeAsync(2_750);
    expect(fetchMock).toHaveBeenCalledTimes(8);
    expect(media.getSnapshot("cam-4", "video/3").connectionState).toBe("failed");

    fetchMock.mockImplementation(async () => new Response("server-answer", { status: 201 }));
    await vi.advanceTimersByTimeAsync(5_000);
    const pc = latestPc();
    pc.dc.open();
    expect(media.getSnapshot("cam-4", "video/3")).toMatchObject({
      connectionState: "connecting",
      error: null,
    });

    pc.dc.receive({ op: "state", sub: subscribes(pc)[0]!.sub, state: "playing", mode: "live" });
    expect(media.getSnapshot("cam-4", "video/3").connectionState).toBe("connected");
  });

  it("counts the 15 s from when a playing feed drops", async () => {
    media.acquire("cam-2", "video/1");
    const pc = await openSession();
    const sub = subscribes(pc)[0]!.sub;
    pc.emitTrack(sub!);
    pc.dc.receive({ op: "state", sub, state: "playing", mode: "synced", delay_ms: 210 });
    media.frame("cam-2", "video/1");

    fetchMock.mockImplementation(async () => new Response("unavailable", { status: 503 }));
    await vi.advanceTimersByTimeAsync(20_000);
    pc.fail();

    await vi.advanceTimersByTimeAsync(14_999);
    expect(media.getSnapshot("cam-2", "video/1").connectionState).toBe("reconnecting");

    await vi.advanceTimersByTimeAsync(1);
    expect(media.getSnapshot("cam-2", "video/1").connectionState).toBe("failed");
  });

  it("says No video received after 10 s playing without a picture, then subscribes again", async () => {
    const at = { at: 1_700_000_123_000, paused: true, rate: 1, generation: 1 };
    media.acquire("cam-5", "video/4", "replay", at);
    const pc = await openSession();
    const [first] = subscribes(pc);
    pc.emitTrack(first!.sub!);
    pc.dc.receive({ op: "state", sub: first!.sub, state: "playing", mode: "synced" });

    await vi.advanceTimersByTimeAsync(9_999);
    expect(media.getSnapshot("cam-5", "video/4", "replay").connectionState).toBe("connected");

    await vi.advanceTimersByTimeAsync(1);
    expect(media.getSnapshot("cam-5", "video/4", "replay")).toMatchObject({
      stream: null,
      connectionState: "failed",
      error: "No video received",
    });
    expect(pc.dc.sent.filter((m) => m.op === "unsubscribe")).toEqual([
      { op: "unsubscribe", sub: first!.sub },
    ]);

    await vi.advanceTimersByTimeAsync(250);
    const [, again] = subscribes(pc);
    expect(again).toMatchObject({ entity: "cam-5", component: "video/4", at: 1_700_000_123_000 });

    // taken again, still without a picture: the failure stays shown
    pc.dc.receive({ op: "state", sub: again!.sub, state: "pending" });
    expect(media.getSnapshot("cam-5", "video/4", "replay").connectionState).toBe("failed");
  });

  it("fails a subscription the server never plays after 15 s, and recovers when it plays", async () => {
    media.acquire("cam-3", "video/2", "live");
    const pc = await openSession();
    const sub = subscribes(pc)[0]!.sub;
    pc.dc.receive({ op: "state", sub, state: "pending" });

    await vi.advanceTimersByTimeAsync(15_000);
    expect(media.getSnapshot("cam-3", "video/2", "live")).toMatchObject({
      connectionState: "failed",
      error: "No video received",
    });
    expect(pc.dc.sent.filter((m) => m.op === "unsubscribe")).toEqual([]);

    pc.emitTrack(sub!);
    pc.dc.receive({ op: "state", sub, state: "playing", mode: "live", delay_ms: 90 });
    expect(media.getSnapshot("cam-3", "video/2", "live")).toMatchObject({
      connectionState: "connected",
      error: null,
    });
  });

  it("Retry cancels an attempt that is still running and starts the 15 s again", async () => {
    fetchMock.mockReturnValueOnce(new Promise(() => {}));
    media.acquire("cam-1", "video/0");
    await vi.advanceTimersByTimeAsync(3_000);
    const hung = latestPc();

    media.retry("cam-1", "video/0");
    await flush();
    expect(hung.closed).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("connecting");

    await vi.advanceTimersByTimeAsync(14_999);
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("connecting");

    await vi.advanceTimersByTimeAsync(1);
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("failed");
  });

  it("keeps a subscription that shows pictures playing", async () => {
    media.acquire("cam-2", "video/1");
    const pc = await openSession();
    const sub = subscribes(pc)[0]!.sub;
    pc.emitTrack(sub!);
    pc.dc.receive({ op: "state", sub, state: "playing", mode: "live", delay_ms: 70 });

    await vi.advanceTimersByTimeAsync(2_000);
    media.frame("cam-2", "video/1");
    await vi.advanceTimersByTimeAsync(30_000);

    expect(media.getSnapshot("cam-2", "video/1").connectionState).toBe("connected");
    expect(pc.dc.sent.filter((m) => m.op === "unsubscribe")).toEqual([]);
  });

  it("shows a picture as playing before the server says so, unless the instant was not recorded", async () => {
    const at = { at: 1_699_999_000_000, paused: false, rate: 10, generation: 1 };
    media.acquire("cam-4", "video/3", "replay-live", at);
    media.acquire("cam-1", "video/0");
    const pc = await openSession();
    const [replay, live] = subscribes(pc);
    pc.emitTrack(replay!.sub!);
    pc.emitTrack(live!.sub!);

    pc.dc.receive({ op: "state", sub: replay!.sub, state: "gap" });
    media.frame("cam-4", "video/3", "replay-live");
    expect(media.getSnapshot("cam-4", "video/3", "replay-live").connectionState).toBe("unrecorded");

    media.frame("cam-1", "video/0");
    expect(media.getSnapshot("cam-1", "video/0").connectionState).toBe("connected");
  });

  it("subscribes an ended live stream again with a backoff, reset once a picture comes", async () => {
    media.acquire("cam-1", "video/0");
    const pc = await openSession();
    const [first] = subscribes(pc);

    pc.dc.receive({ op: "state", sub: first!.sub, state: "ended", error: "producer gone" });
    expect(media.getSnapshot("cam-1", "video/0")).toMatchObject({
      connectionState: "reconnecting",
      error: "producer gone",
    });
    expect(subscribes(pc)).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(249);
    expect(subscribes(pc)).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    const [, second] = subscribes(pc);
    expect(second!.sub).not.toBe(first!.sub);

    pc.dc.receive({ op: "state", sub: second!.sub, state: "error" });
    await vi.advanceTimersByTimeAsync(499);
    expect(subscribes(pc)).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(1);
    const third = subscribes(pc)[2]!;

    pc.emitTrack(third.sub!);
    media.frame("cam-1", "video/0");
    pc.dc.receive({ op: "state", sub: third.sub, state: "ended" });
    await vi.advanceTimersByTimeAsync(250);
    expect(subscribes(pc)).toHaveLength(4);
  });

  it("caps the resubscribe backoff at 5 s", async () => {
    media.acquire("cam-1", "video/0");
    const pc = await openSession();
    for (let i = 0; i < 8; i++) {
      const last = subscribes(pc).at(-1)!;
      pc.dc.receive({ op: "state", sub: last.sub, state: "ended" });
      await vi.advanceTimersByTimeAsync(5_000);
    }
    expect(subscribes(pc)).toHaveLength(9);
  });

  it("leaves an ended replay as it is until a retry", async () => {
    media.acquire("cam-1", "video/0", "replay", {
      at: 1_000,
      paused: true,
      rate: 1,
      generation: 1,
    });
    const pc = await openSession();
    const [sub] = subscribes(pc);
    pc.dc.receive({ op: "state", sub: sub!.sub, state: "ended" });
    await vi.advanceTimersByTimeAsync(60_000);
    expect(subscribes(pc)).toHaveLength(1);
    expect(media.getSnapshot("cam-1", "video/0", "replay").connectionState).toBe("failed");
  });

  it("a manual retry subscribes at once and drops the pending resubscribe", async () => {
    media.acquire("cam-1", "video/0");
    const pc = await openSession();
    const [sub] = subscribes(pc);
    pc.dc.receive({ op: "state", sub: sub!.sub, state: "ended" });
    media.retry("cam-1", "video/0");
    expect(subscribes(pc)).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(5_000);
    expect(subscribes(pc)).toHaveLength(2);
  });
});
