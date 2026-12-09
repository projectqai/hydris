// decimal SI (base 1000): units are kB/MB, not 1024-based KiB/MiB
export function formatBytes(bytes: number): string {
  if (bytes < 1000) return `${bytes} B`;
  const units = ["kB", "MB", "GB", "TB"];
  let size = bytes / 1000;
  let i = 0;

  while (size >= 1000 && i < units.length - 1) {
    size /= 1000;
    i++;
  }

  return `${size.toFixed(1)} ${units[i]}`;
}
