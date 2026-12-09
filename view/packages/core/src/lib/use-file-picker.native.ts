import { getDocumentAsync } from "expo-document-picker";
import { useCallback } from "react";

import type { FilePickerOpts, PickedFile } from "./use-file-picker";

export function useFilePicker() {
  return useCallback(async (opts: FilePickerOpts = {}): Promise<PickedFile[]> => {
    // The file is read in place. Copying it to the cache first would read and write a recording
    // of gigabytes whole before anything else happens.
    const result = await getDocumentAsync({
      type: "*/*",
      copyToCacheDirectory: false,
      multiple: !!opts.multiple,
    });

    if (result.canceled) return [];

    return result.assets.map((a) => ({
      kind: "native",
      uri: a.uri,
      name: a.name,
      // Android sends null when the provider has no size, despite the declared type.
      size: a.size ?? undefined,
    }));
  }, []);
}
