import { Directory, File, Paths } from "expo-file-system";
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

function isUserCanceledError(err: unknown): boolean {
  const msg = err instanceof Error ? err.message : String(err);
  return /cancel/i.test(msg);
}

export async function exportClipMp4(
  bytes: Uint8Array,
  filename: string,
): Promise<boolean> {
  if (Platform.OS === "ios") {
    const file = new File(Paths.cache, filename);
    file.create({ overwrite: true });
    await file.write(bytes);
    try {
      const res = await Share.share({ url: file.uri });
      return res.action !== Share.dismissedAction;
    } catch (shareErr) {
      if (isUserCanceledError(shareErr)) {
        return false;
      }
      if (await file.canPreview({ mimeType: "video/mp4" })) {
        await file.preview({ mimeType: "video/mp4" });
        return true;
      }
      throw shareErr;
    }
  }

  try {
    const dir = await Directory.pickDirectoryAsync();
    const outFile = dir.createFile(filename, "video/mp4");
    await outFile.write(bytes);
    return true;
  } catch (pickerErr) {
    if (isUserCanceledError(pickerErr)) {
      return false;
    }
    const file = new File(Paths.cache, filename);
    file.create({ overwrite: true });
    await file.write(bytes);
    if (await file.canPreview({ mimeType: "video/mp4" })) {
      await file.preview({ mimeType: "video/mp4" });
      return true;
    }
    throw new Error("Unable to save or open MP4 file on this device.");
  }
}
