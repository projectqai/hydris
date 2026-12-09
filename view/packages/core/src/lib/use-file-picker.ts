export type FilePickerOpts = {
  accept?: string;
  multiple?: boolean;
};

export type PickedFile =
  | { kind: "web"; file: File }
  /** native: the file where it is (a content:// URI), not a copy; size in
   * bytes when the picker says */
  | { kind: "native"; uri: string; name: string; size?: number };

export function useFilePicker() {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  return (opts: FilePickerOpts = {}): Promise<PickedFile[]> => {
    throw new Error("useFilePicker is not implemented on this platform");
  };
}
