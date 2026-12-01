import {
  CommonActions,
  useFocusEffect,
  useNavigation,
  useRoute,
  type RouteProp,
} from "@react-navigation/native";
import type { NativeStackNavigationProp } from "@react-navigation/native-stack";
import {
  Admonition,
  Button,
  Checkbox,
  hexToRgba,
  MenuContainer,
  MenuGroup,
  MenuLabel,
  MenuSeparator,
  SegmentedTabs,
  Select,
  Text,
  Tooltip,
  useBetaStatus,
  useTheme,
  View,
  zero,
} from "@streamplace/components";
import {
  CONTENT_WARNINGS,
  LICENSE_OPTIONS,
} from "@streamplace/components/src/lib/metadata-constants";
import type { Theme } from "@streamplace/components/src/lib/theme/theme";
import {
  fontFamilies,
  scrims,
} from "@streamplace/components/src/lib/theme/tokens";
import { usePDSAgent } from "@streamplace/components/src/streamplace-store/xrpc";
import ActivityPicker from "components/activity-picker";
import AQLink from "components/aqlink";
import { EmptyState, EmptyStateTile } from "components/empty-state";
import Loading from "components/loading/loading";
import BetaAccessGate from "components/upload/beta-access-gate";
import { getDocumentAsync } from "expo-document-picker";
import { File as ExpoFile } from "expo-file-system";
import { Image } from "expo-image";
import {
  AlertCircle,
  ArrowUp,
  CheckCircle2,
  FileVideo,
  Film,
  ImagePlus,
  LoaderCircle,
  Pencil,
  Radio,
  Sparkles,
  UploadCloud,
  Video,
  X,
} from "lucide-react-native";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Animated,
  Platform,
  Pressable,
  ScrollView,
  TextInput,
  useWindowDimensions,
  type ViewStyle,
} from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import type { HomeStackParamList } from "src/navigation-types";
import { useStore } from "store";
import { useIsReady, useUserProfile } from "store/hooks";
import { place } from "streamplace";
import * as uploadManager from "utils/upload-manager";

// ── types ────────────────────────────────────────────────────────────────────

type TrackRef = { uri: string; cid: string };

type UploadPhase =
  | { kind: "idle" }
  | { kind: "creating" }
  | { kind: "uploading"; pct: number; bytesSent: number; bytesTotal: number }
  | {
      kind: "processing";
      uploadId: string;
      serverStatus?: "pending" | "processing";
      progress?: number;
    }
  // With draft VODs the upload flow no longer polls or publishes: once the
  // bytes are uploaded the server creates a draft automatically, and the user
  // finishes from the Drafts tab. `ready`/`publishing` are retained for type
  // compatibility but are no longer reached by the upload state machine.
  | { kind: "ready"; uploadId: string; tracks: TrackRef[]; durationMs: number }
  | { kind: "publishing" }
  | { kind: "done" }
  | { kind: "error"; message: string };

// null marks an explicit removal on web; undefined keeps the stored thumbnail.
type ThumbnailSelection =
  | { kind: "web"; file: File; uri: string }
  | { kind: "native"; file: ExpoFile; mimeType: string };

type MetadataState = {
  title: string;
  description: string;
  activity: place.stream.livestream.Main["activity"];
  tags: string[];
  tagInput: string;
  thumbnail: ThumbnailSelection | null | undefined;
  storedThumbnail?: place.stream.vod.draftVideo.Main["thumb"];
  warnings: Set<string>;
  license: string;
};

const DEFAULT_METADATA: MetadataState = {
  title: "",
  description: "",
  activity: undefined,
  tags: [],
  tagInput: "",
  thumbnail: undefined,
  warnings: new Set<string>(),
  license: "place.stream.metadata.contentRights#all-rights-reserved",
};

const BETA_FEATURE = "vod";
const IS_WEB = Platform.OS === "web";

// ── helpers ───────────────────────────────────────────────────────────────────

function useHomeNavigation() {
  // These screens mount directly in HomeStack, not the typed root stack.
  return useNavigation() as unknown as NativeStackNavigationProp<HomeStackParamList>;
}

function humanBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  return `${(n / 1024 / 1024 / 1024).toFixed(2)} GB`;
}

// Returns an error string if the file doesn't look like a video, null if ok.
// Reads the first 12 bytes and matches magic signatures for common containers.
async function validateVideoFile(file: File): Promise<string | null> {
  const buf = await file.slice(0, 12).arrayBuffer();
  const b = new Uint8Array(buf);

  const eq = (offset: number, ...bytes: number[]) =>
    bytes.every((v, i) => b[offset + i] === v);
  const str = (offset: number, len: number) =>
    String.fromCharCode(...Array.from(b.slice(offset, offset + len)));

  // MP4 / MOV / M4V — "ftyp" box at offset 4
  if (str(4, 4) === "ftyp") return null;
  // WebM / MKV — EBML magic
  if (eq(0, 0x1a, 0x45, 0xdf, 0xa3)) return null;
  // AVI — "RIFF" header with "AVI " chunk
  if (str(0, 4) === "RIFF" && str(8, 4) === "AVI ") return null;
  // OGG (video: OGV, Theora)
  if (str(0, 4) === "OggS") return null;
  // FLV
  if (str(0, 3) === "FLV") return null;
  // MPEG-TS — 188-byte packets starting with sync byte 0x47
  if (b[0] === 0x47) return null;

  return "File doesn't appear to be a supported video format (MP4, WebM, MKV, MOV, AVI, OGG, FLV, MPEG-TS).";
}

// Extract the rkey (tid) from an at:// or ats:// URI. The tid is always the
// last path segment for both draft URIs and published-video URIs.
function tidFromUri(uri: string): string {
  return uri.split("/").pop() ?? "";
}

// Build the ats:// draft URI for the authenticated user + tid.
function draftUri(did: string, tid: string): string {
  return `ats://${did}/place.stream.vod.drafts/self/${did}/place.stream.vod.draftVideo/${tid}`;
}

function metadataFromRecord(
  record: place.stream.vod.draftVideo.Main | place.stream.video.Main,
): MetadataState {
  return {
    title: record.title ?? "",
    description: record.description ?? "",
    activity: record.activity,
    tags: record.tags ?? [],
    tagInput: "",
    thumbnail: undefined,
    storedThumbnail: record.thumb,
    warnings: new Set(record.contentWarnings?.warnings),
    license: record.contentRights?.license ?? DEFAULT_METADATA.license,
  };
}

function inputStyle(theme: Theme) {
  return {
    borderWidth: 1,
    borderColor: theme.colors.border,
    borderRadius: theme.borderRadius.md,
    padding: theme.spacing[2],
    color: theme.colors.foreground,
    backgroundColor: theme.colors.background,
    minHeight: IS_WEB ? undefined : theme.touchTargets.minimum,
  };
}

function errorMessage(error: unknown, fallback: string) {
  return error instanceof Error && error.message ? error.message : fallback;
}

function isRecordMissing(error: unknown) {
  const xrpc = error as { status?: number; error?: string } | null;
  return (
    xrpc?.status === 404 ||
    xrpc?.error === "NotFound" ||
    xrpc?.error === "RecordNotFound"
  );
}

function UploadError({ message }: { message: string }) {
  return (
    <View accessibilityRole="alert" accessibilityLiveRegion="polite">
      <Admonition variant="error" size="sm">
        <Text size="sm">{message}</Text>
      </Admonition>
    </View>
  );
}

function UploadContentScroll({
  children,
  fill = false,
}: {
  children: React.ReactNode;
  fill?: boolean;
}) {
  const { theme } = useTheme();
  const insets = useSafeAreaInsets();
  return (
    <ScrollView
      contentInsetAdjustmentBehavior={IS_WEB ? undefined : "automatic"}
      automaticallyAdjustKeyboardInsets={!IS_WEB}
      keyboardShouldPersistTaps={IS_WEB ? undefined : "handled"}
      contentContainerStyle={{
        flexGrow: fill ? 1 : undefined,
        paddingBottom:
          Platform.OS === "android"
            ? theme.spacing[16] + insets.bottom
            : undefined,
      }}
    >
      {children}
    </ScrollView>
  );
}

// ── login / beta gate (shared by all upload routes) ──────────────────────────

function useUploadGate() {
  const agent = usePDSAgent();
  const isReady = useIsReady();
  const userProfile = useUserProfile();
  const openLoginModal = useStore((state) => state.openLoginModal);
  const route = useRoute();
  const {
    status: betaStatus,
    loading: betaLoading,
    markRequested,
  } = useBetaStatus(BETA_FEATURE);

  if (!isReady) return { state: "loading" as const };
  if (!userProfile) {
    return {
      state: "login" as const,
      openLoginModal,
      route,
    };
  }
  if (agent?.did && betaStatus === null && betaLoading) {
    return { state: "loading" as const };
  }
  if (betaStatus === "none" || betaStatus === "requested") {
    return {
      state: "beta" as const,
      betaStatus,
      markRequested,
    };
  }
  return { state: "ok" as const, agent };
}

function UploadGate({ children }: { children: React.ReactNode }) {
  const gate = useUploadGate();
  const { theme } = useTheme();
  if (gate.state === "loading") return <Loading />;
  if (gate.state === "login") {
    return (
      <View
        style={[
          zero.flex.values[1],
          zero.layout.flex.align.center,
          zero.layout.flex.justify.center,
          zero.px[6],
          zero.py[12],
        ]}
      >
        <View
          style={{
            maxWidth: 440,
            width: "100%",
            alignItems: "center",
            gap: 16,
          }}
        >
          <Text size="2xl" weight="semibold" style={{ textAlign: "center" }}>
            Log in to upload videos
          </Text>
          <Text color="muted" center>
            You need to be logged in to upload and manage your videos.
          </Text>
          <Button
            onPress={() =>
              gate.openLoginModal({
                name: gate.route.name,
                params: gate.route.params,
              })
            }
          >
            <Text
              style={{
                color: theme.colors.primaryForeground,
                fontWeight: "600",
              }}
            >
              Log in
            </Text>
          </Button>
        </View>
      </View>
    );
  }
  if (gate.state === "beta") {
    return (
      <BetaAccessGate
        feature={BETA_FEATURE}
        status={gate.betaStatus}
        onRequested={gate.markRequested}
      />
    );
  }
  return <>{children}</>;
}

// ── tab nav row ──────────────────────────────────────────────────────────────

// Segmented control for the upload section. Rendered inside a fixed maxWidth-960
// column (self-contained) so its left edge stays put across every tab screen —
// the previous version inherited each screen's content width and appeared to
// jump when switching tabs.
function UploadTabNav({ activeScreen }: { activeScreen?: string } = {}) {
  const navigation = useHomeNavigation();
  const { theme } = useTheme();
  const route = useRoute();
  // Sub-routes (e.g. the Edit Video editor) aren't tabs themselves, so they pass
  // the tab they belong under to keep one segment lit.
  const current = activeScreen ?? route.name;

  // Views of your content — not actions. "Upload" is a verb, so it lives as the
  // CTA on the right, not as a peer tab.
  const tabs = [
    { label: "My Videos", screen: "UploadVideos" },
    { label: "Livestreams", screen: "UploadLivestreams" },
    { label: "Drafts", screen: "UploadDrafts" },
  ] as const;

  return (
    <View
      style={{
        maxWidth: 960,
        width: "100%",
        marginBottom: IS_WEB ? theme.spacing[5] : theme.spacing[4],
      }}
    >
      <View
        style={{
          flexDirection: "row",
          alignItems: "center",
          justifyContent: "space-between",
          gap: theme.spacing[3],
        }}
      >
        <SegmentedTabs
          options={tabs
            .filter((tab) => IS_WEB || tab.screen !== "UploadLivestreams")
            .map((tab) => ({ label: tab.label, value: tab.screen }))}
          fullWidth={!IS_WEB}
          style={IS_WEB ? undefined : { flex: 1 }}
          value={current}
          onChange={(screen) => {
            const tab = tabs.find((tab) => tab.screen === screen);
            if (tab) navigation.navigate(tab.screen);
          }}
        />
        {IS_WEB && (
          <Button
            size="md"
            width="min"
            leftIcon={<UploadCloud size={18} />}
            onPress={() => navigation.navigate("Upload")}
            style={{ alignSelf: "center" }}
          >
            Upload video
          </Button>
        )}
      </View>
    </View>
  );
}

// ── shared metadata editor ───────────────────────────────────────────────────

// The metadata form (title/description/tags/activity/content-warnings/license/
// thumbnail). Shared by the draft editor and the published-video editor.
function MetadataEditor({
  meta,
  setMeta,
  privateDraft,
  wide,
}: {
  meta: MetadataState;
  setMeta: (
    updater: (prev: MetadataState) => MetadataState | Partial<MetadataState>,
  ) => void;
  privateDraft: boolean;
  wide: boolean;
}) {
  const { theme } = useTheme();
  const thumbnailInputRef = useRef<HTMLInputElement | null>(null);
  const [pickerError, setPickerError] = useState<string>();
  const [picking, setPicking] = useState(false);
  const thumbnail = meta.thumbnail;
  const stored = meta.storedThumbnail;
  const webPreview = thumbnail?.kind === "web" ? thumbnail.uri : undefined;
  const storedCid =
    stored && ("ref" in stored ? String(stored.ref) : stored.cid);
  const thumbnailUrl =
    webPreview ??
    (thumbnail?.kind === "native" ? thumbnail.file.uri : undefined) ??
    (thumbnail !== null && storedCid && (IS_WEB || !privateDraft)
      ? `https://cdn.stream.place/thumb/${storedCid}`
      : undefined);

  const toggleWarning = useCallback(
    (value: string) => {
      setMeta((prev) => {
        const next = new Set(prev.warnings);
        next.has(value) ? next.delete(value) : next.add(value);
        return { warnings: next };
      });
    },
    [setMeta],
  );

  const handleThumbnailSelect = useCallback(async () => {
    if (IS_WEB) {
      thumbnailInputRef.current?.click();
      return;
    }
    setPicking(true);
    setPickerError(undefined);
    try {
      const result = await getDocumentAsync({
        type: ["image/jpeg", "image/png"],
        copyToCacheDirectory: true,
      });
      if (result.canceled) return;
      const asset = result.assets[0];
      const file = new ExpoFile(asset.uri);
      const mimeType = asset.mimeType || file.type;
      if (mimeType !== "image/jpeg" && mimeType !== "image/png") {
        throw new Error("Choose a JPG or PNG image.");
      }
      if ((asset.size ?? file.size) > 975000) {
        throw new Error("Choose an image no larger than 975 KB.");
      }
      setMeta(() => ({ thumbnail: { kind: "native", file, mimeType } }));
    } catch (error) {
      setPickerError(errorMessage(error, "Could not open the image."));
    } finally {
      setPicking(false);
    }
  }, [setMeta]);

  const handleThumbnailChange = useCallback(
    (e: React.ChangeEvent<HTMLInputElement>) => {
      const file = e.target.files?.[0];
      if (file) {
        const uri = URL.createObjectURL(file);
        setMeta(() => ({ thumbnail: { kind: "web", file, uri } }));
      }
      e.target.value = "";
    },
    [setMeta],
  );

  useEffect(() => {
    if (IS_WEB && webPreview) {
      return () => URL.revokeObjectURL(webPreview);
    }
  }, [webPreview]);

  const setField = useCallback(
    <K extends keyof MetadataState>(key: K, value: MetadataState[K]) => {
      setMeta((prev) => ({ ...prev, [key]: value }));
    },
    [setMeta],
  );

  return (
    <View
      style={{
        flex: wide ? 3 : undefined,
        width: "100%",
        gap: theme.spacing[3],
      }}
    >
      <MenuContainer>
        {/* title + description */}
        <View style={{ gap: 6 }}>
          <MenuLabel>Details</MenuLabel>
          <MenuGroup>
            <View style={[zero.px[3], zero.py[1], { gap: 4 }]}>
              <Text size="sm" color="muted">
                Title
              </Text>
              <TextInput
                testID="vod-editor-title"
                accessibilityLabel="Title"
                value={meta.title}
                onChangeText={(v) => setField("title", v)}
                maxLength={140}
                placeholder="Give your video a title"
                placeholderTextColor={theme.colors.mutedForeground}
                style={inputStyle(theme)}
              />
            </View>
            <MenuSeparator />
            <View style={[zero.px[3], zero.py[1], { gap: 4 }]}>
              <Text size="sm" color="muted">
                Description
              </Text>
              <TextInput
                accessibilityLabel="Description"
                value={meta.description}
                onChangeText={(v) => setField("description", v)}
                maxLength={5000}
                multiline
                numberOfLines={4}
                placeholder="Describe your video…"
                placeholderTextColor={theme.colors.mutedForeground}
                textAlignVertical="top"
                style={[inputStyle(theme), { minHeight: theme.spacing[20] }]}
              />
            </View>
          </MenuGroup>
        </View>

        {/* activity */}
        <View style={{ gap: 6 }}>
          <MenuLabel>Activity</MenuLabel>
          <MenuGroup>
            <View style={[zero.px[3], zero.py[2]]}>
              <ActivityPicker
                value={meta.activity}
                onChange={(v) => setField("activity", v)}
              />
            </View>
          </MenuGroup>
        </View>

        {/* tags */}
        <View style={{ gap: 6 }}>
          <MenuLabel>Tags</MenuLabel>
          <MenuGroup>
            <View style={[zero.px[3], zero.py[2], { gap: 8 }]}>
              {meta.tags.length > 0 && (
                <View
                  style={{
                    flexDirection: "row",
                    flexWrap: "wrap",
                    gap: 6,
                  }}
                >
                  {meta.tags.map((tag) => (
                    <Pressable
                      key={tag}
                      accessibilityRole="button"
                      accessibilityLabel={`Remove tag ${tag}`}
                      onPress={() =>
                        setMeta((prev) => ({
                          ...prev,
                          tags: prev.tags.filter((t) => t !== tag),
                        }))
                      }
                      style={{
                        flexDirection: "row",
                        alignItems: "center",
                        backgroundColor: theme.colors.primary + "22",
                        minHeight: IS_WEB
                          ? undefined
                          : theme.touchTargets.minimum,
                        borderRadius: theme.borderRadius.lg,
                        paddingHorizontal: IS_WEB
                          ? theme.spacing[2] + theme.spacing[1] / 2
                          : theme.spacing[3],
                        paddingVertical: 3,
                      }}
                    >
                      <Text size="sm" style={{ color: theme.colors.primary }}>
                        {tag}
                      </Text>
                      <Text
                        size="sm"
                        style={{
                          color: theme.colors.primary,
                          marginLeft: 4,
                        }}
                      >
                        ×
                      </Text>
                    </Pressable>
                  ))}
                </View>
              )}
              {meta.tags.length < 10 && (
                <TextInput
                  accessibilityLabel="Add tag"
                  value={meta.tagInput}
                  onChangeText={(v) =>
                    setField("tagInput", v.replace(/[^a-zA-Z0-9:]/g, ""))
                  }
                  placeholder={
                    IS_WEB ? "Add tag, press Enter" : "Add tag, tap Done"
                  }
                  placeholderTextColor={theme.colors.mutedForeground}
                  returnKeyType="done"
                  onSubmitEditing={() => {
                    const t = meta.tagInput.trim();
                    if (t && !meta.tags.includes(t))
                      setMeta((prev) => ({
                        ...prev,
                        tags: [...prev.tags, t],
                        tagInput: "",
                      }));
                    else setMeta((prev) => ({ ...prev, tagInput: "" }));
                  }}
                  style={inputStyle(theme)}
                />
              )}
            </View>
          </MenuGroup>
        </View>

        {/* content warnings */}
        <View style={{ gap: 6 }}>
          <MenuLabel>Content Warnings</MenuLabel>
          <MenuGroup>
            <View style={[zero.px[3], zero.py[2], { gap: 8 }]}>
              {CONTENT_WARNINGS.map((cw) => {
                const checkbox = (
                  <Checkbox
                    key={cw.value}
                    checked={meta.warnings.has(cw.value)}
                    onCheckedChange={() => toggleWarning(cw.value)}
                    label={cw.label}
                    size={IS_WEB ? "sm" : "md"}
                    description={IS_WEB ? undefined : cw.description}
                    style={
                      IS_WEB
                        ? undefined
                        : { minHeight: theme.touchTargets.minimum }
                    }
                  />
                );
                return IS_WEB ? (
                  <Tooltip
                    key={cw.value}
                    content={cw.description}
                    position="top"
                  >
                    {checkbox}
                  </Tooltip>
                ) : (
                  checkbox
                );
              })}
            </View>
          </MenuGroup>
        </View>

        {/* license */}
        <View style={{ gap: 6 }}>
          <MenuLabel>License</MenuLabel>
          <MenuGroup>
            <View style={[zero.px[3], zero.py[2]]}>
              <Select
                value={meta.license}
                onValueChange={(v) => setField("license", v)}
                placeholder="All rights reserved"
                items={LICENSE_OPTIONS.map((opt) => ({
                  label: opt.label,
                  value: opt.value,
                  description: opt.description,
                }))}
                style={[
                  zero.p[3],
                  zero.r.md,
                  { borderColor: theme.colors.border },
                  zero.borders.width.thin,
                  { backgroundColor: theme.colors.background },
                ]}
              />
            </View>
          </MenuGroup>
        </View>

        {/* thumbnail */}
        <View style={{ gap: 6 }}>
          <MenuLabel>Thumbnail</MenuLabel>
          <MenuGroup>
            <View style={[zero.px[3], zero.py[2], { gap: 8 }]}>
              {thumbnailUrl ? (
                <View style={{ position: "relative" }}>
                  <Image
                    source={{ uri: thumbnailUrl }}
                    style={{
                      width: "100%",
                      height: 200,
                      borderRadius: theme.borderRadius.md,
                    }}
                    contentFit="cover"
                  />
                  {IS_WEB && (
                    <Pressable
                      accessibilityRole="button"
                      accessibilityLabel="Remove thumbnail"
                      onPress={() => setMeta(() => ({ thumbnail: null }))}
                      style={{
                        position: "absolute",
                        top: 8,
                        right: 8,
                        backgroundColor: scrims.dark,
                        borderRadius: 12,
                        width: 24,
                        height: 24,
                        alignItems: "center",
                        justifyContent: "center",
                      }}
                    >
                      <X size={16} color="white" />
                    </Pressable>
                  )}
                </View>
              ) : IS_WEB ? (
                <Pressable
                  accessibilityRole="button"
                  onPress={handleThumbnailSelect}
                  style={[
                    zero.borders.width.medium,
                    { borderColor: theme.colors.border },
                    zero.r.md,
                    {
                      height: 120,
                      borderStyle: "dashed",
                      alignItems: "center",
                      justifyContent: "center",
                      gap: 4,
                      backgroundColor: theme.colors.background,
                    },
                  ]}
                >
                  <ImagePlus size={32} color={theme.colors.mutedForeground} />
                  <Text size="sm" color="muted">
                    Add thumbnail image
                  </Text>
                  <Text size="xs" color="muted">
                    Optional · JPG, PNG up to 975KB
                  </Text>
                </Pressable>
              ) : null}
              {!IS_WEB && (
                <>
                  {stored && !thumbnailUrl && (
                    <Text size="sm" color="muted">
                      This draft already has a thumbnail. It is kept unless you
                      replace it.
                    </Text>
                  )}
                  <Button
                    variant="secondary"
                    onPress={handleThumbnailSelect}
                    disabled={picking}
                  >
                    {stored || thumbnail
                      ? "Choose replacement thumbnail"
                      : "Choose thumbnail image"}
                  </Button>
                  {thumbnail?.kind === "native" && (
                    <Button
                      variant="ghost"
                      onPress={() => setMeta(() => ({ thumbnail: undefined }))}
                    >
                      Discard selected image
                    </Button>
                  )}
                  {pickerError && <UploadError message={pickerError} />}
                </>
              )}
              {thumbnail?.kind === "web" && thumbnail.file.size > 975000 && (
                <Admonition variant="warning" size="sm">
                  <Text size="sm">
                    Heads up: this image is larger than 975KB. Upload might
                    fail.
                  </Text>
                </Admonition>
              )}
              {IS_WEB && (
                <input
                  type="file"
                  accept="image/*"
                  ref={thumbnailInputRef}
                  onChange={handleThumbnailChange}
                  style={{ display: "none" }}
                />
              )}
            </View>
          </MenuGroup>
        </View>
      </MenuContainer>
    </View>
  );
}

// ── 1. /upload — bare upload box ─────────────────────────────────────────────

export default function UploadScreen() {
  const gate = useUploadGate();
  const { theme, zero: zt } = useTheme();
  const { width } = useWindowDimensions();
  const navigation = useNavigation();

  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const processingAnim = useRef(new Animated.Value(0)).current;
  const [file, setFile] = useState<File | null>(null);
  const [phase, setPhase] = useState<UploadPhase>({ kind: "idle" });
  const [dragActive, setDragActive] = useState(false);
  const dragDepthRef = useRef(0);
  const c = theme.colors;
  const track = {
    height: 6,
    borderRadius: 3,
    backgroundColor: c.surface3,
    overflow: "hidden" as const,
    width: "100%" as const,
  };

  const acceptFile = useCallback((f: File | null | undefined) => {
    if (!f) return;
    if (!f.type.startsWith("video/")) {
      setPhase({
        kind: "error",
        message: "That doesn't look like a video. Try MP4, MOV, or WebM.",
      });
      return;
    }
    setFile(f);
    setPhase({ kind: "idle" });
  }, []);

  const dropzoneVisible =
    !file && (phase.kind === "idle" || phase.kind === "error");
  const selectedVisible =
    !!file && (phase.kind === "idle" || phase.kind === "error");
  const progressVisible =
    phase.kind === "creating" ||
    phase.kind === "uploading" ||
    phase.kind === "processing" ||
    phase.kind === "publishing";
  const doneVisible = phase.kind === "done" || phase.kind === "ready";

  const NEXT_STEPS: { icon: any; title: string; body: string }[] = [
    {
      icon: Film,
      title: "We process it",
      body: "Transcoded for smooth, adaptive playback.",
    },
    {
      icon: Pencil,
      title: "Add details",
      body: "Title, thumbnail, tags, and more.",
    },
    {
      icon: Sparkles,
      title: "Publish",
      body: "Share it to your channel when ready.",
    },
  ];

  // indeterminate progress bar animation
  useEffect(() => {
    if (
      phase.kind === "creating" ||
      phase.kind === "processing" ||
      phase.kind === "publishing"
    ) {
      const anim = Animated.loop(
        Animated.sequence([
          Animated.timing(processingAnim, {
            toValue: 1,
            duration: 1200,
            useNativeDriver: false,
          }),
          Animated.timing(processingAnim, {
            toValue: 0,
            duration: 1200,
            useNativeDriver: false,
          }),
        ]),
      );
      anim.start();
      return () => anim.stop();
    } else {
      processingAnim.setValue(0);
    }
  }, [phase.kind, processingAnim]);

  const pickFile = useCallback(() => fileInputRef.current?.click(), []);

  const handleFileChange = useCallback(
    (e: React.ChangeEvent<HTMLInputElement>) => {
      acceptFile(e.target.files?.[0] ?? null);
      e.target.value = "";
    },
    [acceptFile],
  );

  const agent = gate.state === "ok" ? gate.agent : null;

  const startUpload = useCallback(async () => {
    if (!agent || !file) return;
    if (!agent.did) {
      setPhase({ kind: "error", message: "Not logged in" });
      return;
    }
    const validationError = await validateVideoFile(file);
    if (validationError) {
      setPhase({ kind: "error", message: validationError });
      return;
    }
    const mimeType = file.type.startsWith("video/") ? file.type : "video/mp4";
    setPhase({ kind: "creating" });
    try {
      // Create the empty draft first — it's the durable anchor for this
      // upload. The user lands on the draft editor immediately and can edit
      // metadata while the upload runs; a failed upload leaves the draft
      // intact so they can re-upload against the same draft.
      const draftRes = await agent.client.call(
        place.stream.vod.createDraft,
        {},
      );
      const draftUri = draftRes.uri;
      const tid = tidFromUri(draftUri);

      const res = await agent.client.call(place.stream.media.createUpload, {
        size: file.size,
        mimeType,
        filename: file.name,
        draftUri,
      });
      const { uploadUrl, uploadToken } = res;

      // Hand the TUS upload to the module-level upload manager — it survives
      // this screen unmounting, and the floating indicator in the app shell
      // shows progress until the bytes are all up. The draft (navigated to
      // below) flips to 'ready' server-side when processing finishes.
      uploadManager.startUpload({ file, uploadUrl, uploadToken, tid });

      // Navigate to the draft editor now — the upload continues in the
      // background and fills this draft when it finishes processing.
      navigation.navigate("UploadVideo" as any, { tid });
    } catch (err) {
      setPhase({
        kind: "error",
        message: err instanceof Error ? err.message : String(err),
      });
    }
  }, [agent, file, navigation]);

  const cancelUpload = useCallback(() => {
    setPhase({ kind: "idle" });
  }, []);

  const isUploading =
    phase.kind === "creating" ||
    phase.kind === "uploading" ||
    phase.kind === "processing";
  const canUpload = !!file && (phase.kind === "idle" || phase.kind === "error");

  if (gate.state !== "ok") {
    return <UploadGate>{null}</UploadGate>;
  }

  return (
    <ScrollView>
      <View style={[zero.layout.flex.align.center, zero.px[2], zero.py[6]]}>
        <View style={{ width: "100%", maxWidth: 960 }}>
          <View style={{ width: "100%", maxWidth: 680, gap: 20 }}>
            <Text style={{ color: c.text3, fontSize: 14, lineHeight: 20 }}>
              Upload a recorded video. It processes into a draft you can title,
              thumbnail, and publish whenever you are ready.
            </Text>

            {dropzoneVisible && (
              <>
                <div
                  onClick={pickFile}
                  onDragEnter={(e) => {
                    e.preventDefault();
                    dragDepthRef.current += 1;
                    setDragActive(true);
                  }}
                  onDragOver={(e) => e.preventDefault()}
                  onDragLeave={(e) => {
                    e.preventDefault();
                    dragDepthRef.current -= 1;
                    if (dragDepthRef.current <= 0) setDragActive(false);
                  }}
                  onDrop={(e) => {
                    e.preventDefault();
                    dragDepthRef.current = 0;
                    setDragActive(false);
                    acceptFile(e.dataTransfer.files?.[0]);
                  }}
                  style={{
                    position: "relative",
                    cursor: "pointer",
                    borderRadius: 20,
                    border: `1.5px dashed ${dragActive ? c.primary : c.borderStrong}`,
                    background: dragActive
                      ? `radial-gradient(130% 130% at 50% -10%, ${hexToRgba(c.primary, 0.2)} 0%, ${c.surface1} 58%)`
                      : `radial-gradient(130% 130% at 50% -10%, ${hexToRgba(c.primary, 0.07)} 0%, ${c.surface1} 52%)`,
                    transition:
                      "border-color 160ms ease, background 220ms ease, transform 160ms ease, box-shadow 220ms ease",
                    transform: dragActive ? "scale(1.006)" : "scale(1)",
                    boxShadow: dragActive
                      ? `0 0 0 4px ${hexToRgba(c.primary, 0.12)}`
                      : "none",
                    padding: "60px 24px",
                  }}
                >
                  <View
                    style={{
                      alignItems: "center",
                      gap: 16,
                      pointerEvents: "none",
                    }}
                  >
                    <View
                      style={{
                        width: 78,
                        height: 78,
                        borderRadius: 22,
                        alignItems: "center",
                        justifyContent: "center",
                        backgroundColor: hexToRgba(
                          c.primary,
                          dragActive ? 0.24 : 0.12,
                        ),
                        borderWidth: 1,
                        borderColor: hexToRgba(c.primary, 0.35),
                      }}
                    >
                      <UploadCloud size={34} color={c.primary} />
                    </View>
                    <View style={{ alignItems: "center", gap: 5 }}>
                      <Text
                        style={{
                          color: c.text1,
                          fontSize: 18,
                          fontWeight: "600",
                        }}
                      >
                        {dragActive
                          ? "Drop to upload"
                          : "Drag and drop your video"}
                      </Text>
                      <Text style={{ color: c.text3, fontSize: 14 }}>
                        or{" "}
                        <Text style={{ color: c.primary, fontWeight: "600" }}>
                          browse your files
                        </Text>
                      </Text>
                    </View>
                    <View
                      style={{
                        marginTop: 2,
                        paddingHorizontal: 12,
                        paddingVertical: 6,
                        borderRadius: 999,
                        backgroundColor: c.surface2,
                        borderWidth: 1,
                        borderColor: c.borderSubtle,
                      }}
                    >
                      <Text
                        style={{
                          color: c.text4,
                          fontSize: 12,
                          fontFamily: fontFamilies.monoMedium,
                          letterSpacing: 0.4,
                        }}
                      >
                        MP4 · MOV · WEBM
                      </Text>
                    </View>
                  </View>
                </div>

                {phase.kind === "error" && (
                  <View
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 8,
                    }}
                  >
                    <AlertCircle size={16} color={c.destructive} />
                    <Text size="sm" color="destructive">
                      {phase.message}
                    </Text>
                  </View>
                )}

                <View style={{ flexDirection: "row", gap: 10 }}>
                  {NEXT_STEPS.map((step, i) => (
                    <View
                      key={step.title}
                      style={{
                        flex: 1,
                        gap: 8,
                        padding: 14,
                        borderRadius: 14,
                        backgroundColor: c.surface1,
                        borderWidth: 1,
                        borderColor: c.borderSubtle,
                      }}
                    >
                      <View
                        style={{
                          flexDirection: "row",
                          alignItems: "center",
                          gap: 8,
                        }}
                      >
                        <View
                          style={{
                            width: 26,
                            height: 26,
                            borderRadius: 999,
                            alignItems: "center",
                            justifyContent: "center",
                            backgroundColor: c.surface3,
                          }}
                        >
                          <Text
                            style={{
                              color: c.text3,
                              fontSize: 11,
                              fontWeight: "700",
                            }}
                          >
                            {i + 1}
                          </Text>
                        </View>
                        <step.icon size={16} color={c.text2} />
                      </View>
                      <View style={{ gap: 2 }}>
                        <Text
                          style={{
                            color: c.text1,
                            fontSize: 13,
                            fontWeight: "600",
                          }}
                        >
                          {step.title}
                        </Text>
                        <Text
                          style={{
                            color: c.text4,
                            fontSize: 12,
                            lineHeight: 16,
                          }}
                        >
                          {step.body}
                        </Text>
                      </View>
                    </View>
                  ))}
                </View>
              </>
            )}

            {selectedVisible && file && (
              <View style={{ gap: 14 }}>
                <View
                  style={{
                    flexDirection: "row",
                    alignItems: "center",
                    gap: 14,
                    backgroundColor: c.surface1,
                    borderWidth: 1,
                    borderColor: c.borderStrong,
                    borderRadius: 16,
                    padding: 14,
                  }}
                >
                  <View
                    style={{
                      width: 52,
                      height: 52,
                      borderRadius: 12,
                      alignItems: "center",
                      justifyContent: "center",
                      backgroundColor: hexToRgba(c.primary, 0.12),
                      borderWidth: 1,
                      borderColor: hexToRgba(c.primary, 0.3),
                    }}
                  >
                    <FileVideo size={24} color={c.primary} />
                  </View>
                  <View style={{ flex: 1, minWidth: 0, gap: 3 }}>
                    <Text
                      numberOfLines={1}
                      style={{
                        color: c.text1,
                        fontSize: 15,
                        fontWeight: "600",
                      }}
                    >
                      {file.name}
                    </Text>
                    <Text
                      style={{
                        color: c.text3,
                        fontSize: 13,
                        fontFamily: fontFamilies.monoRegular,
                      }}
                    >
                      {humanBytes(file.size)} ·{" "}
                      {(file.type || "video")
                        .replace("video/", "")
                        .toUpperCase() || "VIDEO"}
                    </Text>
                  </View>
                  <Pressable
                    onPress={() => {
                      setFile(null);
                      setPhase({ kind: "idle" });
                    }}
                    style={{
                      width: 32,
                      height: 32,
                      borderRadius: 8,
                      alignItems: "center",
                      justifyContent: "center",
                      backgroundColor: c.surface2,
                    }}
                  >
                    <X size={16} color={c.text3} />
                  </Pressable>
                </View>

                {phase.kind === "error" && (
                  <View
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 8,
                    }}
                  >
                    <AlertCircle size={16} color={c.destructive} />
                    <Text size="sm" color="destructive">
                      {phase.message}
                    </Text>
                  </View>
                )}

                <View style={{ gap: 8 }}>
                  <Button onPress={startUpload}>Upload video</Button>
                  <Button variant="secondary" onPress={pickFile}>
                    Choose a different file
                  </Button>
                </View>
              </View>
            )}

            {progressVisible && (
              <View
                style={{
                  gap: 14,
                  backgroundColor: c.surface1,
                  borderWidth: 1,
                  borderColor: c.borderStrong,
                  borderRadius: 16,
                  padding: 18,
                }}
              >
                {file && (
                  <View
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 10,
                    }}
                  >
                    <FileVideo size={18} color={c.text3} />
                    <Text
                      numberOfLines={1}
                      style={{ color: c.text2, fontSize: 14, flex: 1 }}
                    >
                      {file.name}
                    </Text>
                  </View>
                )}
                <View style={{ gap: 8 }}>
                  <View
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 10,
                    }}
                  >
                    {phase.kind === "uploading" ? (
                      <ArrowUp size={16} color={c.primary} />
                    ) : (
                      <LoaderCircle size={16} color={c.primary} />
                    )}
                    <Text size="sm" color="muted">
                      {phase.kind === "creating"
                        ? "Preparing your upload…"
                        : phase.kind === "uploading"
                          ? `Uploading — ${phase.pct.toFixed(0)}% · ${humanBytes(phase.bytesSent)} / ${humanBytes(phase.bytesTotal)}`
                          : phase.kind === "processing"
                            ? phase.serverStatus === "processing"
                              ? `Processing${phase.progress != null ? ` (${phase.progress}%)` : "…"}`
                              : "Waiting to process…"
                            : "Publishing…"}
                    </Text>
                  </View>
                  {phase.kind === "uploading" ? (
                    <View style={track}>
                      <View
                        style={{
                          height: 6,
                          width: `${phase.pct}%`,
                          backgroundColor: c.primary,
                          borderRadius: 3,
                        }}
                      />
                    </View>
                  ) : phase.kind === "processing" && phase.progress != null ? (
                    <View style={track}>
                      <View
                        style={{
                          height: 6,
                          width: `${phase.progress}%`,
                          backgroundColor: c.primary,
                          borderRadius: 3,
                        }}
                      />
                    </View>
                  ) : (
                    <Animated.View style={track}>
                      <Animated.View
                        style={{
                          height: 6,
                          borderRadius: 3,
                          backgroundColor: c.primary,
                          width: processingAnim.interpolate({
                            inputRange: [0, 1],
                            outputRange: ["0%", "100%"],
                          }),
                          opacity: processingAnim.interpolate({
                            inputRange: [0, 0.5, 1],
                            outputRange: [0.4, 1, 0.4],
                          }),
                        }}
                      />
                    </Animated.View>
                  )}
                </View>
                {isUploading && phase.kind !== "processing" && (
                  <Button variant="danger" onPress={cancelUpload}>
                    Cancel
                  </Button>
                )}
              </View>
            )}

            {doneVisible && (
              <View
                style={{
                  gap: 12,
                  backgroundColor: c.surface1,
                  borderWidth: 1,
                  borderColor: c.borderStrong,
                  borderRadius: 16,
                  padding: 20,
                  alignItems: "flex-start",
                }}
              >
                <View
                  style={{
                    flexDirection: "row",
                    alignItems: "center",
                    gap: 10,
                  }}
                >
                  <CheckCircle2 size={22} color={c.success} />
                  <Text
                    style={{ color: c.text1, fontSize: 16, fontWeight: "600" }}
                  >
                    {phase.kind === "ready"
                      ? "Ready to publish"
                      : "Upload complete"}
                  </Text>
                </View>
                <Text style={{ color: c.text3, fontSize: 14, lineHeight: 20 }}>
                  Your video is processing into a draft. Add the finishing
                  touches and publish it from your Drafts.
                </Text>
                <View style={{ flexDirection: "row", gap: 8 }}>
                  <Button
                    onPress={() => navigation.navigate("UploadDrafts" as any)}
                  >
                    Go to drafts
                  </Button>
                  <Button
                    variant="secondary"
                    onPress={() => {
                      setFile(null);
                      setPhase({ kind: "idle" });
                    }}
                  >
                    Upload another
                  </Button>
                </View>
              </View>
            )}
          </View>
        </View>
      </View>

      <input
        type="file"
        accept="video/*"
        ref={fileInputRef}
        onChange={handleFileChange}
        style={{ display: "none" }}
      />
    </ScrollView>
  );
}

// ── 2. /upload/video/:tid — unified draft/published editor ──────────────────

export function UploadVideoScreen() {
  const gate = useUploadGate();
  const { theme } = useTheme();
  const { width } = useWindowDimensions();
  const isWide = IS_WEB && width > 800;
  const navigation = useHomeNavigation();
  const { params } = useRoute() as RouteProp<HomeStackParamList, "UploadVideo">;
  const { tid } = params;

  const [loading, setLoading] = useState(true);
  // "draft" | "video" | null until loaded
  const [mode, setMode] = useState<"draft" | "video" | null>(null);
  const [draftUri_, setDraftUri] = useState<string | undefined>(undefined);
  const [draftStatus, setDraftStatus] = useState<
    place.stream.vod.draftVideo.Main["status"] | undefined
  >(undefined);
  const [meta, setMetaState] = useState<MetadataState>(DEFAULT_METADATA);
  const [updating, setUpdating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [publishing, setPublishing] = useState(false);
  const [error, setError] = useState<string | undefined>(undefined);
  const busy = updating || deleting || publishing;

  const setMeta = useCallback(
    (updater: (prev: MetadataState) => Partial<MetadataState>) => {
      setMetaState((prev) => ({ ...prev, ...updater(prev) }));
    },
    [],
  );

  const agent = gate.state === "ok" ? gate.agent : null;

  // Load the record: try draft first (getDraft), fall back to published video
  // (getRecord). Drafts and published videos share the same tid.
  useEffect(() => {
    if (!agent || !agent.did) return;
    let cancelled = false;
    setLoading(true);
    setMode(null);
    setError(undefined);
    (async () => {
      const did = agent.did!;
      const duri = draftUri(did, tid);
      try {
        const res = await agent.client.call(place.stream.vod.getDraft, {
          uri: duri,
        });
        if (cancelled) return;
        const rec = res.draft.record as place.stream.vod.draftVideo.Main;
        setMode("draft");
        setDraftUri(duri);
        setDraftStatus(rec.status);
        setMetaState(metadataFromRecord(rec));
        setLoading(false);
      } catch (err) {
        if (cancelled) return;
        if (!isRecordMissing(err)) {
          setError(errorMessage(err, "Could not load the draft."));
          setLoading(false);
          return;
        }
        try {
          const existing = await agent.client.get(place.stream.video, {
            rkey: tid,
          });
          if (cancelled) return;
          setMode("video");
          setDraftUri(undefined);
          setDraftStatus(undefined);
          setMetaState(metadataFromRecord(existing.value));
          setLoading(false);
        } catch (err2) {
          if (cancelled) return;
          console.error("Failed to load video or draft", err2);
          setError(
            isRecordMissing(err2)
              ? "Could not load this video. It may not exist."
              : errorMessage(err2, "Could not load the video."),
          );
          setLoading(false);
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [agent, tid]);

  // Poll only processing status; never overwrite metadata being edited.
  useEffect(() => {
    if (
      mode !== "draft" ||
      draftStatus !== "processing" ||
      !agent ||
      !agent.did
    ) {
      return;
    }
    let cancelled = false;
    const poll = async () => {
      try {
        const res = await agent.client.call(place.stream.vod.getDraft, {
          uri: draftUri(agent.did!, tid),
        });
        if (cancelled) return;
        const rec = res.draft.record as place.stream.vod.draftVideo.Main;
        setDraftStatus(rec.status);
      } catch {
        // Transient fetch failures are fine; the next tick retries.
      }
    };
    const interval = setInterval(poll, 3000);
    return () => {
      cancelled = true;
      clearInterval(interval);
    };
  }, [mode, draftStatus, agent, tid]);

  const handleSave = useCallback(async () => {
    if (!agent || !agent.did) return;
    setUpdating(true);
    setError(undefined);
    try {
      const thumbnail = meta.thumbnail;
      let thumb: MetadataState["storedThumbnail"];
      if (thumbnail) {
        const body =
          thumbnail.kind === "web"
            ? thumbnail.file
            : await thumbnail.file.bytes();
        const mimeType =
          thumbnail.kind === "web" ? thumbnail.file.type : thumbnail.mimeType;
        const encoding = mimeType.includes("/")
          ? (mimeType as `${string}/${string}`)
          : "image/jpeg";
        const uploaded = await agent.client.uploadBlob(body, { encoding });
        thumb = uploaded.body.blob;
      }
      const { title, description, activity, tags, warnings, license } = meta;
      const fields = {
        title: title.trim(),
        description: description.trim() || undefined,
        activity,
        tags: tags.length ? tags : undefined,
        contentWarnings: warnings.size
          ? {
              $type: "place.stream.metadata.contentWarnings" as const,
              warnings: [...warnings],
            }
          : undefined,
        contentRights:
          license && license !== DEFAULT_METADATA.license
            ? { $type: "place.stream.metadata.contentRights" as const, license }
            : undefined,
      };
      if (mode === "draft" && draftUri_) {
        await agent.client.call(place.stream.vod.updateDraft, {
          uri: draftUri_,
          ...fields,
          description: description.trim(),
          // Omitting thumb preserves the existing private-space reference.
          thumb,
        });
      } else if (mode === "video") {
        const { value } = await agent.client.get(place.stream.video, {
          rkey: tid,
        });
        const { $type: _videoType, ...record } = value;
        await agent.client.put(
          place.stream.video,
          {
            ...record,
            ...fields,
            descriptionFacets:
              fields.description === record.description
                ? record.descriptionFacets
                : undefined,
            thumb: thumb ?? (thumbnail === null ? undefined : record.thumb),
          },
          { rkey: tid },
        );
      }
      if (thumbnail?.kind === "native" && thumb) {
        setMeta((prev) => ({
          storedThumbnail: thumb,
          thumbnail: prev.thumbnail === thumbnail ? undefined : prev.thumbnail,
        }));
      }
    } catch (err) {
      console.error("Failed to save", err);
      setError(errorMessage(err, "Failed to save changes."));
    } finally {
      setUpdating(false);
    }
  }, [agent, mode, draftUri_, tid, meta, setMeta]);

  const handlePublish = useCallback(async () => {
    if (!agent || !draftUri_) return;
    setPublishing(true);
    setError(undefined);
    try {
      const res = await agent.client.call(place.stream.vod.publishDraft, {
        uri: draftUri_,
      });
      // Navigate to the player route for the published video.
      const publishedTid = tidFromUri(res.videoUri);
      navigation.dispatch(
        CommonActions.navigate("Video", {
          user: agent.did ?? "",
          tid: publishedTid,
        }),
      );
    } catch (err) {
      console.error("Failed to publish draft", err);
      setError(errorMessage(err, "Failed to publish."));
    } finally {
      setPublishing(false);
    }
  }, [agent, draftUri_, navigation]);

  const handleDelete = useCallback(async () => {
    if (!agent || !agent.did) return;
    setDeleting(true);
    setError(undefined);
    try {
      if (mode === "draft" && draftUri_) {
        await agent.client.call(place.stream.vod.deleteDraft, {
          uri: draftUri_,
        });
      } else if (mode === "video") {
        await agent.client.delete(place.stream.video, { rkey: tid });
      }
      navigation.navigate("UploadVideos");
    } catch (err) {
      console.error("Failed to delete", err);
      setError(errorMessage(err, "Failed to delete."));
    } finally {
      setDeleting(false);
    }
  }, [agent, mode, draftUri_, tid, navigation]);

  if (gate.state !== "ok") {
    return <UploadGate>{null}</UploadGate>;
  }
  if (loading) return <Loading />;
  if (error && !mode) {
    return (
      <UploadContentScroll>
        <View
          style={[
            zero.layout.flex.align.center,
            zero.px[2],
            zero.pt[8],
            zero.pb[6],
          ]}
        >
          <UploadTabNav activeScreen="UploadDrafts" />
          <View style={{ maxWidth: 960, width: "100%" }}>
            <UploadError message={error} />
          </View>
        </View>
      </UploadContentScroll>
    );
  }

  return (
    <UploadContentScroll>
      <View style={[zero.layout.flex.align.center, zero.px[2], zero.py[2]]}>
        <UploadTabNav
          activeScreen={mode === "video" ? "UploadVideos" : "UploadDrafts"}
        />

        {/* Editor header */}
        <View
          style={{
            maxWidth: 960,
            width: "100%",
            flexDirection: "row",
            justifyContent: "space-between",
            alignItems: "center",
            marginBottom: 12,
          }}
        >
          <Text size="sm" color="muted">
            {mode === "draft" ? "Editing draft" : "Editing video"}
            {draftStatus
              ? ` · ${draftStatus === "processing" ? "Processing" : draftStatus === "error" ? "Error" : "Ready"}`
              : ""}
          </Text>
        </View>

        {IS_WEB && error && (
          <View style={{ maxWidth: 960, width: "100%", marginBottom: 12 }}>
            <UploadError message={error} />
          </View>
        )}

        <View
          style={{
            maxWidth: 960,
            width: "100%",
            flexDirection: isWide ? "row" : "column",
            alignItems: "flex-start",
            gap: 12,
          }}
        >
          <MetadataEditor
            meta={meta}
            setMeta={setMeta}
            privateDraft={mode === "draft"}
            wide={isWide}
          />

          {/* The web sidebar stays visible while the form scrolls. */}
          <View
            style={[
              { flex: isWide ? 2 : undefined, width: "100%", gap: 12 },
              isWide
                ? { position: "sticky" as ViewStyle["position"], top: 16 }
                : {},
            ]}
          >
            <MenuContainer>
              <View style={{ gap: 6 }}>
                <MenuLabel>Actions</MenuLabel>
                <MenuGroup>
                  <View style={[zero.px[3], zero.py[2], { gap: 8 }]}>
                    {!IS_WEB && error && <UploadError message={error} />}
                    {/* Publish is the primary action (pink); Save Draft is a
                        quieter secondary so the hierarchy reads at a glance. */}
                    <Button
                      variant={
                        mode === "draft" && draftStatus === "ready"
                          ? "secondary"
                          : "primary"
                      }
                      onPress={handleSave}
                      disabled={!meta.title.trim() || busy}
                    >
                      {updating
                        ? "Saving…"
                        : mode === "draft"
                          ? "Save Draft"
                          : "Update Video"}
                    </Button>
                    {mode === "draft" && draftStatus === "ready" && (
                      <Button
                        variant="primary"
                        onPress={handlePublish}
                        disabled={busy}
                      >
                        {publishing ? "Publishing…" : "Publish"}
                      </Button>
                    )}
                    {mode === "draft" && draftStatus === "processing" && (
                      <View
                        style={{
                          flexDirection: "row",
                          alignItems: "center",
                          gap: 6,
                        }}
                      >
                        <LoaderCircle
                          size={16}
                          color={theme.colors.mutedForeground}
                        />
                        <Text size="xs" color="muted">
                          Processing — publish will be available when ready.
                        </Text>
                      </View>
                    )}
                    {mode === "draft" && draftStatus === "error" && (
                      <Admonition variant="error" size="sm">
                        <Text size="sm">
                          Processing failed. You can discard this draft.
                        </Text>
                      </Admonition>
                    )}

                    {/* Destructive action, set apart below a hairline. */}
                    <View
                      style={{
                        height: 1,
                        backgroundColor: theme.colors.borderSubtle,
                        marginVertical: 2,
                      }}
                    />
                    <Button
                      variant="danger"
                      onPress={handleDelete}
                      disabled={busy}
                    >
                      {deleting
                        ? "Deleting…"
                        : mode === "draft"
                          ? "Delete draft"
                          : "Delete video"}
                    </Button>
                  </View>
                </MenuGroup>
              </View>
            </MenuContainer>
          </View>
        </View>
      </View>
    </UploadContentScroll>
  );
}

// ── 3. /upload/drafts — drafts list ──────────────────────────────────────────

export function UploadDraftsScreen() {
  const gate = useUploadGate();
  const { theme } = useTheme();
  const navigation = useHomeNavigation();

  const [drafts, setDrafts] = useState<place.stream.vod.draftDefs.DraftView[]>(
    [],
  );
  const [draftsLoading, setDraftsLoading] = useState(true);
  const [listError, setListError] = useState<string>();
  const [draftAction, setDraftAction] = useState<
    Record<string, "publishing" | "deleting" | { error: string }>
  >({});
  // Optimistically-recorded published video URIs: publishDraft returns the new
  // place.stream.video URI, which we surface as a "View VOD" link before the
  // drafts list refresh removes the row server-side.
  const [publishedFromDrafts, setPublishedFromDrafts] = useState<
    Record<string, string>
  >({});

  const agent = gate.state === "ok" ? gate.agent : null;

  useFocusEffect(
    useCallback(() => {
      if (!agent?.did) return;
      let active = true;
      setDraftsLoading(true);
      setListError(undefined);
      void (async () => {
        try {
          const res = await agent.client.call(place.stream.vod.listDrafts, {
            limit: 100,
          });
          if (active) setDrafts(res.drafts || []);
        } catch (err) {
          if (active) setListError(errorMessage(err, "Could not load drafts."));
        } finally {
          if (active) setDraftsLoading(false);
        }
      })();
      return () => {
        active = false;
      };
    }, [agent]),
  );

  const handlePublishDraft = useCallback(
    async (uri: string) => {
      if (!agent) return;
      setDraftAction((m) => ({ ...m, [uri]: "publishing" }));
      try {
        const res = await agent.client.call(place.stream.vod.publishDraft, {
          uri,
        });
        setPublishedFromDrafts((m) => ({ ...m, [uri]: res.videoUri }));
        setDrafts((prev) => prev.filter((d) => d.uri !== uri));
      } catch (err) {
        console.error("Failed to publish draft", err);
        setDraftAction((m) => ({
          ...m,
          [uri]: { error: errorMessage(err, "Failed to publish draft.") },
        }));
      }
    },
    [agent],
  );

  const handleDeleteDraft = useCallback(
    async (uri: string) => {
      if (!agent) return;
      setDraftAction((m) => ({ ...m, [uri]: "deleting" }));
      try {
        await agent.client.call(place.stream.vod.deleteDraft, { uri });
        setDrafts((prev) => prev.filter((d) => d.uri !== uri));
      } catch (err) {
        console.error("Failed to delete draft", err);
        setDraftAction((m) => ({
          ...m,
          [uri]: { error: errorMessage(err, "Failed to delete draft.") },
        }));
      }
    },
    [agent],
  );

  if (gate.state !== "ok") {
    return <UploadGate>{null}</UploadGate>;
  }

  return (
    <UploadContentScroll fill>
      <View
        style={[
          zero.layout.flex.align.center,
          zero.px[2],
          zero.pt[8],
          zero.pb[6],
          { flex: 1 },
        ]}
      >
        <UploadTabNav />

        <View style={{ maxWidth: 960, width: "100%", flex: 1, gap: 12 }}>
          {draftsLoading && drafts.length === 0 && (
            <View
              style={{
                flex: 1,
                minHeight: 320,
                alignItems: "center",
                justifyContent: "center",
              }}
            >
              <LoaderCircle size={32} color={theme.colors.mutedForeground} />
            </View>
          )}
          {listError && <UploadError message={listError} />}
          {!draftsLoading && !listError && drafts.length === 0 && (
            <EmptyState
              illustration={<EmptyStateTile icon={FileVideo} />}
              title="No drafts yet"
              subtitle={
                IS_WEB
                  ? "Uploads and finalized livestreams appear here as drafts while they process — come back to add details and publish."
                  : "Drafts you create on the web appear here. You can edit and publish them from this device."
              }
            />
          )}
          {drafts.map((draft) => {
            const rec = draft.record as place.stream.vod.draftVideo.Main;
            const status = rec.status;
            const action = draftAction[draft.uri];
            const publishedUri = publishedFromDrafts[draft.uri];
            return (
              <View
                key={draft.uri}
                style={[
                  zero.p[3],
                  zero.r.md,
                  {
                    flexDirection: IS_WEB ? "row" : "column",
                    flexWrap: "wrap",
                    gap: theme.spacing[3],
                    borderWidth: 1,
                    borderColor: theme.colors.border,
                    backgroundColor: theme.colors.background,
                    alignItems: IS_WEB ? "center" : "stretch",
                  },
                ]}
              >
                <View
                  style={{
                    flex: IS_WEB ? 1 : undefined,
                    minWidth: 0,
                    gap: IS_WEB ? 2 : theme.spacing[1],
                  }}
                >
                  <Text
                    numberOfLines={1}
                    style={{ fontWeight: "600", fontSize: 14 }}
                  >
                    {rec.title || "Untitled"}
                  </Text>
                  <Text size="xs" color="muted">
                    {rec.createdAt
                      ? new Date(rec.createdAt).toLocaleString()
                      : ""}
                    {" · "}
                    {status === "processing"
                      ? "Processing"
                      : status === "error"
                        ? `Error: ${rec.error || "unknown"}`
                        : "Ready"}
                  </Text>
                </View>
                {publishedUri ? (
                  <AQLink
                    to={{
                      screen: "Video",
                      params: {
                        user: agent?.did ?? "",
                        tid: tidFromUri(publishedUri),
                      },
                    }}
                  >
                    <View
                      style={{
                        flexDirection: "row",
                        alignItems: "center",
                        gap: 6,
                      }}
                    >
                      <CheckCircle2 size={16} color={theme.colors.primary} />
                      <Text size="sm" style={{ color: theme.colors.primary }}>
                        View VOD
                      </Text>
                    </View>
                  </AQLink>
                ) : action === "publishing" || action === "deleting" ? (
                  <View
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 6,
                    }}
                  >
                    <LoaderCircle
                      size={16}
                      color={theme.colors.mutedForeground}
                    />
                    <Text size="xs" color="muted">
                      {action === "publishing" ? "Publishing…" : "Deleting…"}
                    </Text>
                  </View>
                ) : (
                  <View
                    style={{
                      flexDirection: "row",
                      flexWrap: "wrap",
                      gap: theme.spacing[2],
                    }}
                  >
                    {(status === "ready" || !IS_WEB) && (
                      <Button
                        size="sm"
                        width="min"
                        variant="secondary"
                        onPress={() =>
                          navigation.navigate("UploadVideo", {
                            tid: tidFromUri(draft.uri),
                          })
                        }
                      >
                        Edit
                      </Button>
                    )}
                    {status === "ready" && (
                      <Button
                        size="sm"
                        width="min"
                        onPress={() => handlePublishDraft(draft.uri)}
                      >
                        Publish
                      </Button>
                    )}
                    <Button
                      size="sm"
                      width="min"
                      variant="danger"
                      accessibilityLabel={
                        status === "error" ? "Discard draft" : "Delete draft"
                      }
                      onPress={() => handleDeleteDraft(draft.uri)}
                    >
                      {status === "error" ? (
                        "Discard"
                      ) : IS_WEB ? (
                        <X
                          size={14}
                          color={theme.colors.destructiveForeground}
                        />
                      ) : (
                        "Delete draft"
                      )}
                    </Button>
                  </View>
                )}
                {typeof action === "object" && (
                  <View style={{ width: "100%" }}>
                    <UploadError message={action.error} />
                  </View>
                )}
              </View>
            );
          })}
        </View>
      </View>
    </UploadContentScroll>
  );
}

// ── 4. /upload/livestreams — livestream list + finalize ──────────────────────

export function UploadLivestreamsScreen() {
  const gate = useUploadGate();
  const { theme } = useTheme();
  const navigation = useNavigation();

  const [livestreams, setLivestreams] = useState<any[]>([]);
  const [livestreamsLoading, setLivestreamsLoading] = useState(false);
  const [userVideos, setUserVideos] = useState<any[]>([]);
  // Per-livestream finalize state. With draft VODs, finalize no longer polls
  // or publishes: it just kicks off the server task and flips the row to
  // "done" so the user knows to find the draft in the Drafts tab.
  const [finalizing, setFinalizing] = useState<
    Record<string, "finalizing" | "done" | "error">
  >({});
  // Livestream URI -> draft ats:// URI, recorded when finalizeLivestream
  // returns so the row can offer a deep-link to the draft editor.
  const [finalizedDraftUris, setFinalizedDraftUris] = useState<
    Record<string, string>
  >({});

  const agent = gate.state === "ok" ? gate.agent : null;

  const fetchVideos = useCallback(async () => {
    if (!agent || !agent.did) return;
    try {
      const res = await agent.client.call(place.stream.media.getVideoList, {
        repo: agent.did,
      });
      setUserVideos(res.videos || []);
    } catch (err) {
      console.error("Failed to fetch videos", err);
    }
  }, [agent]);

  const fetchLivestreams = useCallback(async () => {
    if (!agent || !agent.did) return;
    setLivestreamsLoading(true);
    try {
      const res = await agent.client.list(place.stream.livestream, {
        repo: agent.did as any,
        limit: 100,
      });
      const records = (res.records ?? []).slice().sort((a, b) => {
        const at = ((a.value as any)?.createdAt as string) ?? "";
        const bt = ((b.value as any)?.createdAt as string) ?? "";
        return bt.localeCompare(at); // newest first
      });
      setLivestreams(records);
    } catch (err) {
      console.error("Failed to fetch livestreams", err);
    } finally {
      setLivestreamsLoading(false);
    }
  }, [agent]);

  // Cross-reference the user's published videos against their livestreams via
  // the video record's `connections` array: a finalized livestream is one some
  // VOD links back to. media.publishVideo preserves client-supplied
  // connections, so the finalize flow below stamps the source livestream there.
  const livestreamToVideo = useMemo(() => {
    const map = new Map<string, string>();
    for (const v of userVideos) {
      const rec = (v.record?.value || v.record || {}) as any;
      for (const c of rec.connections ?? []) {
        const uri = c?.ref?.uri;
        if (
          typeof uri === "string" &&
          uri.includes("/place.stream.livestream/")
        ) {
          map.set(uri, v.uri);
        }
      }
    }
    return map;
  }, [userVideos]);

  useEffect(() => {
    if (gate.state === "ok") {
      fetchVideos();
      fetchLivestreams();
    }
  }, [gate.state, fetchVideos, fetchLivestreams]);

  // Finalize a single livestream into a draft VOD. With draft VODs the
  // client no longer polls getUploadStatus or calls publishVideo: the server
  // kicks off the remux/processing task and creates a draft record (status
  // "processing" → "ready") that the user publishes later from the Drafts tab.
  // We just call finalizeLivestream and flip the row to a "done" state that
  // points the user at the draft editor.
  const finalizeLivestreamRow = useCallback(
    async (ls: { uri: string; cid: string; value: any }) => {
      if (!agent || !agent.did) return;
      setFinalizing((m) => ({ ...m, [ls.uri]: "finalizing" }));
      try {
        const res = await agent.client.call(
          place.stream.media.finalizeLivestream,
          {
            livestream: ls.uri as any,
          },
        );
        // Record the draft URI so the row can offer a deep-link to the
        // draft editor.
        if (res.draftUri) {
          setFinalizedDraftUris((m) => ({
            ...m,
            [ls.uri]: res.draftUri as string,
          }));
        }
        setFinalizing((m) => ({ ...m, [ls.uri]: "done" }));
      } catch (err) {
        console.error("Failed to finalize livestream", err);
        setFinalizing((m) => ({ ...m, [ls.uri]: "error" }));
      }
    },
    [agent],
  );

  if (gate.state !== "ok") {
    return <UploadGate>{null}</UploadGate>;
  }

  return (
    <ScrollView contentContainerStyle={{ flexGrow: 1 }}>
      <View
        style={[
          zero.layout.flex.align.center,
          zero.px[2],
          zero.pt[8],
          zero.pb[6],
          { flex: 1 },
        ]}
      >
        <UploadTabNav />

        <View style={{ maxWidth: 960, width: "100%", flex: 1, gap: 12 }}>
          {livestreamsLoading && livestreams.length === 0 && (
            <View
              style={{
                flex: 1,
                minHeight: 320,
                alignItems: "center",
                justifyContent: "center",
              }}
            >
              <LoaderCircle size={32} color={theme.colors.mutedForeground} />
            </View>
          )}
          {!livestreamsLoading && livestreams.length === 0 && (
            <EmptyState
              illustration={<EmptyStateTile icon={Radio} />}
              title="No livestreams yet"
              subtitle="When you go live, your past streams show up here to finalize into VODs."
            />
          )}
          {livestreams.map((ls: any) => {
            const rec = ls.value || {};
            const ended = !!rec.endedAt;
            const vodUri = livestreamToVideo.get(ls.uri);
            const status = finalizing[ls.uri];
            const draftU = finalizedDraftUris[ls.uri];
            return (
              <View
                key={ls.uri}
                style={[
                  zero.p[3],
                  zero.r.md,
                  {
                    flexDirection: "row",
                    gap: 12,
                    borderWidth: 1,
                    borderColor: theme.colors.border,
                    backgroundColor: theme.colors.background,
                    alignItems: "center",
                  },
                ]}
              >
                <View style={{ flex: 1, gap: 2 }}>
                  <Text
                    numberOfLines={1}
                    style={{ fontWeight: "600", fontSize: 14 }}
                  >
                    {rec.title || "Untitled livestream"}
                  </Text>
                  <Text size="xs" color="muted">
                    {rec.createdAt
                      ? new Date(rec.createdAt).toLocaleString()
                      : ""}
                    {ended ? " · Ended" : " · Live"}
                  </Text>
                </View>
                {vodUri ? (
                  <AQLink
                    to={{
                      screen: "Video",
                      params: {
                        user: agent?.did ?? "",
                        tid: tidFromUri(vodUri),
                      },
                    }}
                  >
                    <View
                      style={{
                        flexDirection: "row",
                        alignItems: "center",
                        gap: 6,
                      }}
                    >
                      <CheckCircle2 size={16} color={theme.colors.primary} />
                      <Text size="sm" style={{ color: theme.colors.primary }}>
                        View VOD
                      </Text>
                    </View>
                  </AQLink>
                ) : status === "finalizing" ? (
                  <View
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 6,
                    }}
                  >
                    <LoaderCircle
                      size={16}
                      color={theme.colors.mutedForeground}
                    />
                    <Text size="xs" color="muted">
                      Finalizing…
                    </Text>
                  </View>
                ) : status === "done" ? (
                  <Pressable
                    onPress={() => {
                      if (draftU) {
                        navigation.navigate("UploadVideo" as any, {
                          tid: tidFromUri(draftU),
                        });
                      } else {
                        navigation.navigate("UploadDrafts" as any);
                      }
                    }}
                    style={{
                      flexDirection: "row",
                      alignItems: "center",
                      gap: 6,
                    }}
                  >
                    <CheckCircle2 size={16} color={theme.colors.success} />
                    <Text size="sm" style={{ color: theme.colors.success }}>
                      Edit draft →
                    </Text>
                  </Pressable>
                ) : !ended ? (
                  <Tooltip content="This stream is still live. Finalize once it has ended.">
                    <Button size="sm" disabled onPress={() => {}}>
                      Finalize
                    </Button>
                  </Tooltip>
                ) : (
                  <Button
                    size="sm"
                    onPress={() => finalizeLivestreamRow(ls)}
                    style={{ width: "auto" }}
                  >
                    {status === "error" ? "Retry" : "Finalize"}
                  </Button>
                )}
              </View>
            );
          })}
        </View>
      </View>
    </ScrollView>
  );
}

// ── 5. /upload/videos — My Videos list ───────────────────────────────────────

export function UploadVideosScreen() {
  const gate = useUploadGate();
  const { theme } = useTheme();
  const navigation = useHomeNavigation();

  const [userVideos, setUserVideos] = useState<
    place.stream.media.getVideo.VideoView[]
  >([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string>();

  const agent = gate.state === "ok" ? gate.agent : null;

  useFocusEffect(
    useCallback(() => {
      if (!agent?.did) return;
      let active = true;
      setLoading(true);
      setError(undefined);
      void (async () => {
        try {
          const res = await agent.client.call(place.stream.media.getVideoList, {
            repo: agent.did!,
          });
          if (active) setUserVideos(res.videos || []);
        } catch (err) {
          if (active)
            setError(errorMessage(err, "Could not load your videos."));
        } finally {
          if (active) setLoading(false);
        }
      })();
      return () => {
        active = false;
      };
    }, [agent]),
  );

  if (gate.state !== "ok") {
    return <UploadGate>{null}</UploadGate>;
  }

  return (
    <UploadContentScroll fill>
      <View
        style={[
          zero.layout.flex.align.center,
          zero.px[2],
          zero.pt[8],
          zero.pb[6],
          { flex: 1 },
        ]}
      >
        <UploadTabNav />

        <View style={{ maxWidth: 960, width: "100%", flex: 1, gap: 12 }}>
          {loading && userVideos.length === 0 && <Loading />}
          {error && <UploadError message={error} />}
          {!loading && !error && userVideos.length === 0 && (
            <EmptyState
              illustration={<EmptyStateTile icon={Video} />}
              title="No videos yet"
              subtitle={
                IS_WEB
                  ? "Hit “Upload video” to add your first one."
                  : "Videos you publish will appear here."
              }
            />
          )}
          {userVideos.map((video) => {
            const record = video.record.value ?? video.record;
            const rec = record as Partial<place.stream.video.Main>;
            const thumb = rec.thumb;
            const cid =
              thumb && ("ref" in thumb ? String(thumb.ref) : thumb.cid);
            const thumbUrl = cid
              ? `https://cdn.stream.place/thumb/${cid}`
              : undefined;
            return (
              <Pressable
                key={video.uri}
                accessibilityRole="button"
                accessibilityLabel={`Edit ${rec.title || "Untitled"}`}
                onPress={() =>
                  navigation.navigate("UploadVideo", {
                    tid: tidFromUri(video.uri),
                  })
                }
                style={[
                  zero.p[3],
                  zero.r.md,
                  {
                    flexDirection: "row",
                    gap: 12,
                    borderWidth: 1,
                    borderColor: theme.colors.border,
                    backgroundColor: theme.colors.background,
                    alignItems: "center",
                  },
                ]}
              >
                {thumbUrl ? (
                  <Image
                    source={{ uri: thumbUrl }}
                    style={{
                      width: 80,
                      height: 45,
                      borderRadius: 4,
                    }}
                    contentFit="cover"
                  />
                ) : (
                  <View
                    style={{
                      width: 80,
                      height: 45,
                      borderRadius: 4,
                      backgroundColor: theme.colors.muted,
                      alignItems: "center",
                      justifyContent: "center",
                    }}
                  >
                    <Video size={20} color={theme.colors.mutedForeground} />
                  </View>
                )}
                <View style={{ flex: 1, gap: 2 }}>
                  <Text
                    numberOfLines={1}
                    style={{ fontWeight: "600", fontSize: 14 }}
                  >
                    {rec.title || "Untitled"}
                  </Text>
                  <Text size="xs" color="muted">
                    {video.viewCounts?.count != null &&
                      `${video.viewCounts.count} views · `}
                    {rec.durationMs
                      ? `${Math.round(rec.durationMs / 1000)}s`
                      : ""}
                  </Text>
                </View>
              </Pressable>
            );
          })}
        </View>
      </View>
    </UploadContentScroll>
  );
}
