import { useCallback } from "react";

import type { FilePickerOpts, PickedFile } from "./use-file-picker";

export function useFilePicker() {
  return useCallback((opts: FilePickerOpts = {}): Promise<PickedFile[]> => {
    return new Promise((resolve) => {
      const input = document.createElement("input");
      input.type = "file";
      if (opts.accept) input.accept = opts.accept;
      input.multiple = !!opts.multiple;
      input.style.display = "none";

      const cleanup = () => {
        input.remove();
      };

      input.onchange = () => {
        const files = [...(input.files ?? [])];
        cleanup();
        resolve(files.map((file) => ({ kind: "web", file })));
      };
      input.oncancel = () => {
        cleanup();
        resolve([]);
      };

      document.body.appendChild(input);
      input.click();
    });
  }, []);
}
