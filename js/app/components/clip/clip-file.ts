export interface TempPlayableFile {
  uri: string;
  cleanup: () => void;
}

export async function bytesToPlayableUri(
  bytes: Uint8Array,
  _filename: string,
): Promise<TempPlayableFile> {
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  const blob = new Blob([copy], { type: "video/mp4" });
  const uri = URL.createObjectURL(blob);
  return {
    uri,
    cleanup: () => {
      try {
        URL.revokeObjectURL(uri);
      } catch {
        // Ignore revoke failures on unmount.
      }
    },
  };
}

export async function exportClipMp4(
  bytes: Uint8Array,
  filename: string,
): Promise<boolean> {
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  const blob = new Blob([copy], { type: "video/mp4" });
  const url = URL.createObjectURL(blob);
  try {
    const a = document.createElement("a");
    a.href = url;
    a.download = filename;
    a.style.display = "none";
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    return true;
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 5000);
  }
}
