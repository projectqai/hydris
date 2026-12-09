import { create } from "@bufbuild/protobuf";
import {
  EntityChangeResponseSchema,
  RunTaskResponseSchema,
  TaskStatus,
} from "@projectqai/proto/world";
import { mocked } from "storybook/test";

import { historyClient, worldClient } from "../lib/api/world-client";
import { streamDownload } from "../lib/download";
import { type LocationResult, searchLocations } from "../lib/location-search";

export function acceptPushes() {
  mocked(worldClient.push).mockResolvedValue(
    create(EntityChangeResponseSchema, { accepted: true }),
  );
}

// nothing answers the history polls, so the seeded history state stays
export function historyNeverAnswers() {
  const pending = () => new Promise<never>(() => {});

  mocked(historyClient.range).mockImplementation(pending);
  mocked(historyClient.histogram).mockImplementation(pending);
  mocked(historyClient.lanes).mockImplementation(pending);
}

export function acceptRuns() {
  mocked(worldClient.runTask).mockImplementation(async ({ entityId }) =>
    create(RunTaskResponseSchema, { executionId: entityId, status: TaskStatus.TaskStatusRunning }),
  );
}

// The story answers the latest request itself, so it can act while the request is on its way
export function answerRunLater(executionId: string) {
  let answer = () => {};
  let fail = () => {};

  mocked(worldClient.runTask).mockImplementation(
    () =>
      new Promise((resolve, reject) => {
        answer = () =>
          resolve(
            create(RunTaskResponseSchema, { executionId, status: TaskStatus.TaskStatusRunning }),
          );

        fail = () => reject(new Error("Engine unreachable"));
      }),
  );

  return { answer: () => answer(), fail: () => fail() };
}

export function answerSearchLater() {
  const answers = new Map<string, (places: LocationResult[]) => void>();

  mocked(searchLocations).mockImplementation(
    (query) =>
      new Promise((resolve) => {
        answers.set(query, resolve);
      }),
  );

  return {
    answer: (query: string, places: LocationResult[]) => {
      const answer = answers.get(query);

      if (!answer) throw new Error(`searchLocations was not called with "${query}"`);

      answer(places);
    },
  };
}

export function downloadNeverFinishes() {
  mocked(streamDownload).mockReturnValue(new Promise(() => {}));
}
