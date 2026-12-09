import { shownDialog } from "@hydris/ui/storybook/queries";
import { MetricKind, MetricUnit } from "@projectqai/proto/metrics";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, mocked, screen, userEvent, waitFor } from "storybook/test";

import { worldClient } from "../../../lib/api/world-client";
import { alarm, DOSE_RATE } from "../../../storybook/alarms";
import { STORY_NOW } from "../../../storybook/clock";
import { entity, metric, radiationSensor } from "../../../storybook/entities";
import { coreProviders } from "../../../storybook/providers";
import { acceptPushes } from "../../../storybook/requests";
import { rewindTo, seedAlarms, seedEntities } from "../../../storybook/seed";
import { exactToasts } from "../../../storybook/toasts";
import { useAlarmAudio } from "../use-alarm-audio";
import { AlarmOverlay } from "./alarm-overlay";
import { SensorWidgetShell } from "./sensor-widget-shell";

function hazardFlagMetric(value: number) {
  return metric(MetricKind.MetricKindCount, MetricUnit.MetricUnitBin, value, { id: 99 });
}

function radiationWithFlag(flag: number) {
  const kind = MetricKind.MetricKindRadiationHazard;

  return radiationSensor("rad-1", 0.42, {
    label: "Radiation sensor",
    metric: {
      metrics: [
        metric(kind, MetricUnit.MetricUnitMicrosievertPerHour, 0.42, { id: 1 }),
        hazardFlagMetric(flag),
      ],
    },
  });
}

function OverlayWithWidget() {
  return (
    <>
      <SensorWidgetShell entityId="rad-1">{() => null}</SensorWidgetShell>
      <AlarmOverlay />
    </>
  );
}

function player() {
  const result = mocked(useAlarmAudio).mock.results[0];

  if (!result) throw new Error("The overlay never rendered");

  return result.value;
}

const meta = {
  title: "Core/Sensors/AlarmOverlay",
  component: AlarmOverlay,
  tags: ["!autodocs"],
  decorators: [coreProviders()],
  parameters: { layout: "fullscreen" },
} satisfies Meta<typeof AlarmOverlay>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  parameters: { a11y: { test: "todo" } },
  beforeEach: () => seedAlarms([alarm("rad-north-1", DOSE_RATE)]),
  play: async () => {
    const dialog = await shownDialog();

    await expect(dialog.getByText("rad-north-1 sensor")).toBeVisible();
    await expect(player().play).toHaveBeenCalledOnce();
    await expect(player().pause).not.toHaveBeenCalled();
  },
};

export const NoAlarm: Story = {
  play: async () => {
    await expect(screen.queryByText("ACKNOWLEDGE")).toBeNull();
    await expect(player().play).not.toHaveBeenCalled();
  },
};

export const AcknowledgesOldestFirst: Story = {
  parameters: { a11y: { test: "todo" } },
  beforeEach: [
    () =>
      seedAlarms([
        alarm("rad-north-1", DOSE_RATE),
        { ...alarm("rad-south-2", DOSE_RATE), triggeredAt: STORY_NOW - 90_000 },
      ]),
    () =>
      seedEntities([entity("rad-south-2", { config: { value: { threshold: 3 }, version: 2n } })]),
  ],
  play: async () => {
    const dialog = await shownDialog();

    await expect(dialog.getByText("rad-south-2 sensor")).toBeVisible();

    await userEvent.click(dialog.getByText("ACKNOWLEDGE"));
    await expect(await dialog.findByText("rad-north-1 sensor")).toBeVisible();

    await expect(player().pause).not.toHaveBeenCalled();
    await expect(worldClient.push).toHaveBeenCalledWith({
      changes: [
        expect.objectContaining({
          id: "rad-south-2",
          config: expect.objectContaining({ value: { threshold: 3, cooldown: true }, version: 3n }),
        }),
      ],
    });

    await userEvent.click(dialog.getByText("ACKNOWLEDGE"));
    await waitFor(() => expect(screen.queryByText("ACKNOWLEDGE")).toBeNull());
    await expect(player().play).toHaveBeenCalledOnce();
    await expect(player().pause).toHaveBeenCalledOnce();
    await expect(worldClient.push).toHaveBeenCalledOnce();
  },
};

export const AcknowledgesWithTheLiveConfigWhileRewound: Story = {
  parameters: { a11y: { test: "todo" } },
  beforeEach: [
    () => seedAlarms([alarm("rad-south-2", DOSE_RATE)]),
    () =>
      seedEntities([entity("rad-south-2", { config: { value: { threshold: 3 }, version: 7n } })]),
    acceptPushes,
    () =>
      rewindTo(
        [
          entity("rad-south-2", {
            config: { value: { threshold: 11, silent: false }, version: 4n },
          }),
        ],
        STORY_NOW - 3_600_000,
      ),
  ],
  play: async () => {
    const dialog = await shownDialog();

    await userEvent.click(dialog.getByText("ACKNOWLEDGE"));

    await waitFor(() => expect(worldClient.push).toHaveBeenCalledOnce());
    await expect(worldClient.push).toHaveBeenCalledWith({
      changes: [
        expect.objectContaining({
          id: "rad-south-2",
          config: expect.objectContaining({ value: { threshold: 3, cooldown: true }, version: 8n }),
        }),
      ],
    });
  },
};

async function raiseAndAcknowledge() {
  seedEntities([radiationWithFlag(1)]);
  await waitFor(() => expect(screen.queryByText("ACKNOWLEDGE"), "first alarm").not.toBeNull());

  await userEvent.click(screen.getByText("ACKNOWLEDGE"));
  await waitFor(() => expect(screen.queryByText("ACKNOWLEDGE"), "acknowledged").toBeNull());
}

export const FailedCooldownNamesTheSensor: Story = {
  parameters: { a11y: { test: "todo" } },
  beforeEach: () => seedEntities([radiationWithFlag(0)]),
  render: () => <OverlayWithWidget />,
  play: async () => {
    mocked(worldClient.push).mockRejectedValue(new Error("Engine unreachable"));
    await raiseAndAcknowledge();

    const [toast] = await exactToasts(1);

    await expect(toast).toContain("Radiation sensor");
  },
};
