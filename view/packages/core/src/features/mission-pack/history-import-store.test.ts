import { beforeEach, describe, expect, it } from "vitest";

import { dropReview, useHistoryImportStore } from "./history-import-store";

const initial = useHistoryImportStore.getState();

beforeEach(() => useHistoryImportStore.setState(initial, true));

describe("dropReview", () => {
  it("drops a review left without importing", () => {
    useHistoryImportStore.setState({
      phase: "review",
      confirm: () => {},
      review: [{ name: "harbour_0412.mcap", routing: null, attachments: 0, channels: null }],
    });

    dropReview();

    expect(useHistoryImportStore.getState()).toMatchObject({
      phase: "idle",
      review: [],
      confirm: null,
    });
  });

  it("leaves an import that runs as it is", () => {
    useHistoryImportStore.setState({ phase: "importing", file: "ridge_0908.mcap", share: 0.42 });

    dropReview();

    expect(useHistoryImportStore.getState()).toMatchObject({
      phase: "importing",
      file: "ridge_0908.mcap",
      share: 0.42,
    });
  });
});
