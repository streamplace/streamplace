import { File, Paths } from "expo-file-system";
import { Platform, Share } from "react-native";

export interface TempPlayableFile {
  uri: string;
  cleanup: () => void;
}

export async function bytesToPlayableUri(
  bytes: Uint8Array,
  filename: string,
): Promise<TempPlayableFile> {
  const file = new File(Paths.cache, filename);
  file.create({ overwrite: true });
  await file.write(bytes);
  return {
    uri: file.uri,
    cleanup: () => {
      try {
        if (file.exists) {
          file.delete();
        }
      } catch {
        // Best-effort cache cleanup.
      }
    },
  };
}

export async function exportClipMp4(
  bytes: Uint8Array,
  filename: string,
): Promise<void> {
  const file = new File(Paths.cache, filename);
  file.create({ overwrite: true });
  await file.write(bytes);
  if (Platform.OS === "ios") {
    try {
      await Share.share({ url: file.uri });
      return;
    } catch {
      // Fall through to Quick Look preview if share sheet is dismissed.
    }
  }
  try {
    if (await file.canPreview()) {
      await file.preview({ mimeType: "video/mp4" });
    }
  } catch {
    // Headless emulators without a video viewer still keep the exported file in cache.
  }
}
