import {
  buildCaptionPolicy,
  CaptionPolicySettings,
  readCaptionPolicy,
} from "@streamplace/core";
import {
  forwardRef,
  ReactNode,
  useCallback,
  useEffect,
  useRef,
  useState,
} from "react";
import { Linking, Pressable, ScrollView, View } from "react-native";
import {
  CONTENT_WARNINGS,
  LICENSE_OPTIONS,
} from "../../lib/metadata-constants";

import {
  ALL_BROADCASTERS,
  allowsEveryoneToDistribute,
  DEFAULT_CONTENT_METADATA,
  INDEFINITE_ARCHIVAL,
} from "@streamplace/core";
import { ExternalLink } from "lucide-react-native";
import { place } from "streamplace";
import {
  useGetBroadcasterDID,
  useGetContentMetadata,
  useSaveContentMetadata,
} from "../../streamplace-store/content-metadata-actions";
import {
  useDID,
  useStreamplaceStore,
} from "../../streamplace-store/streamplace-store";
import { usePDSAgent } from "../../streamplace-store/xrpc";
import * as zero from "../../ui";
import { Admonition, SegmentedTabs } from "../ui";
import { Button } from "../ui/button";
import { Checkbox } from "../ui/checkbox";
import { Input } from "../ui/input";
import { Select } from "../ui/select";
import { Text } from "../ui/text";
import { Textarea } from "../ui/textarea";
import { useToast } from "../ui/toast";
import { Tooltip } from "../ui/tooltip";
import { CaptionPolicyFields } from "./caption-policy-fields";

const { p, r, bg, borders, w, text, layout, gap, flex } = zero;

export interface ContentMetadataFormProps {
  showUpdateButton?: boolean;
  onMetadataChange?: (
    metadata: place.stream.metadata.configuration.Main,
  ) => void;
  initialMetadata?: place.stream.metadata.configuration.Main;
  style?: any;
  /** The host app's language picker, for the captions spoken-language hint. */
  renderLanguagePicker?: (
    language: string | null,
    onLanguageChange: (language: string | null) => void,
  ) => ReactNode;
}

type MetadataConfiguration = place.stream.metadata.configuration.Main;

// Fields of the stored record this form doesn't edit, kept as-is on save.
function otherFields(record: MetadataConfiguration | undefined | null) {
  if (!record) return {};
  const {
    contentWarnings: _warnings,
    contentRights: _rights,
    distributionPolicy: _distribution,
    captionPolicy: _captions,
    ...rest
  } = record;
  return rest;
}

export const ContentMetadataForm = forwardRef<any, ContentMetadataFormProps>(
  (
    {
      showUpdateButton = false,
      onMetadataChange,
      initialMetadata,
      style,
      renderLanguagePicker,
    },
    ref,
  ) => {
    const pdsAgent = usePDSAgent();
    const did = useDID();
    const getContentMetadata = useGetContentMetadata();
    const saveContentMetadata = useSaveContentMetadata();
    const toast = useToast();
    const th = zero.useTheme();

    // Local state for metadata
    const [contentWarnings, setContentWarnings] = useState<string[]>(() => [
      ...DEFAULT_CONTENT_METADATA.contentWarnings,
    ]);
    const [distributionPolicy, setDistributionPolicy] =
      useState<place.stream.metadata.distributionPolicy.Main>({});
    const [contentRights, setContentRights] =
      useState<place.stream.metadata.contentRights.Main>(
        DEFAULT_CONTENT_METADATA.contentRights,
      );
    const [selectedLicense, setSelectedLicense] = useState<string>("");
    const [customLicenseText, setCustomLicenseText] = useState<string>("");
    const [loading, setLoading] = useState(false);
    const [hasMetadata, setHasMetadata] = useState(false);
    const [captionPolicy, setCaptionPolicy] = useState<CaptionPolicySettings>(
      () => readCaptionPolicy(undefined),
    );
    const storedFields = useRef<Partial<MetadataConfiguration>>({});
    const [loadAttempt, setLoadAttempt] = useState(0);
    const [metadataLoad, setMetadataLoad] = useState<{
      did: string | undefined;
      initialMetadata: ContentMetadataFormProps["initialMetadata"];
      status: "loading" | "ready" | "error";
    }>({ did: undefined, initialMetadata: undefined, status: "loading" });
    const metadataReady =
      metadataLoad.status === "ready" &&
      metadataLoad.did === did &&
      metadataLoad.initialMetadata === initialMetadata;

    // State for section toggles
    const [activeSection, setActiveSection] =
      useState<string>("contentWarnings");

    const currentYear = new Date().getFullYear();

    const getBroadcasterDID = useGetBroadcasterDID();
    useEffect(() => {
      getBroadcasterDID();
    }, [getBroadcasterDID]);

    const broadcasterDID = useStreamplaceStore((state) => state.broadcasterDID);

    useEffect(() => {
      let cancelled = false;
      setMetadataLoad({ did, initialMetadata, status: "loading" });
      if (initialMetadata) {
        setContentWarnings(
          initialMetadata.contentWarnings?.warnings ?? [
            ...DEFAULT_CONTENT_METADATA.contentWarnings,
          ],
        );
        setDistributionPolicy(initialMetadata.distributionPolicy ?? {});
        setContentRights(
          initialMetadata.contentRights ??
            DEFAULT_CONTENT_METADATA.contentRights,
        );
        setSelectedLicense(initialMetadata.contentRights?.license || "");
        setCaptionPolicy(readCaptionPolicy(initialMetadata.captionPolicy));
        storedFields.current = otherFields(initialMetadata);
        setMetadataLoad({ did, initialMetadata, status: "ready" });
        return;
      }

      const loadMetadata = async () => {
        if (!pdsAgent || !did) return;

        try {
          const metadata = await getContentMetadata();
          if (cancelled) return;
          const record = metadata?.record;
          setHasMetadata(!!record);
          setContentWarnings(
            record?.contentWarnings?.warnings ?? [
              ...DEFAULT_CONTENT_METADATA.contentWarnings,
            ],
          );
          setDistributionPolicy(record?.distributionPolicy ?? {});
          setContentRights(
            record?.contentRights ?? DEFAULT_CONTENT_METADATA.contentRights,
          );
          setSelectedLicense(record?.contentRights?.license || "");
          setCaptionPolicy(readCaptionPolicy(record?.captionPolicy));
          storedFields.current = otherFields(record);
          setMetadataLoad({ did, initialMetadata, status: "ready" });
        } catch (error) {
          if (!cancelled)
            setMetadataLoad({ did, initialMetadata, status: "error" });
        }
      };

      void loadMetadata();
      return () => {
        cancelled = true;
      };
    }, [pdsAgent, did, initialMetadata, loadAttempt]);

    const handleContentWarningChange = useCallback(
      (warning: string, checked: boolean) => {
        const newWarnings = checked
          ? [...contentWarnings, warning]
          : contentWarnings.filter((w) => w !== warning);

        setContentWarnings(newWarnings);
      },
      [contentWarnings],
    );

    // Notify parent component when metadata changes
    useEffect(() => {
      if (metadataReady && onMetadataChange) {
        onMetadataChange({
          $type: "place.stream.metadata.configuration",
          contentWarnings: { warnings: contentWarnings },
          distributionPolicy,
          contentRights,
          captionPolicy: buildCaptionPolicy(captionPolicy),
        });
      }
    }, [
      contentWarnings,
      distributionPolicy,
      contentRights,
      captionPolicy,
      onMetadataChange,
      metadataReady,
    ]);

    // Handle distribution policy changes
    const handleDistributionPolicyChange = useCallback(
      ({
        deleteAfter,
        allowedBroadcasters,
        allowGenAiTraining,
        clippingPolicy,
        dvrEnabled,
        dvrWindowSeconds,
      }: {
        deleteAfter?: string;
        allowedBroadcasters?: string;
        allowGenAiTraining?: boolean;
        clippingPolicy?: "everyone" | "mods" | "off";
        dvrEnabled?: boolean;
        dvrWindowSeconds?: number;
      }) => {
        let newDistributionPolicy: place.stream.metadata.distributionPolicy.Main =
          {
            ...distributionPolicy,
          };
        if (typeof allowGenAiTraining === "boolean") {
          newDistributionPolicy.allowGenAiTraining = allowGenAiTraining;
        }
        if (typeof dvrEnabled === "boolean") {
          newDistributionPolicy.dvrEnabled = dvrEnabled;
        }
        if (typeof dvrWindowSeconds === "number") {
          newDistributionPolicy.dvrWindowSeconds = dvrWindowSeconds;
        }
        if (clippingPolicy) {
          newDistributionPolicy.clippingPolicy = clippingPolicy;
        }
        if (typeof deleteAfter === "string") {
          let duration = parseInt(deleteAfter, 10);
          if (isNaN(duration)) {
            newDistributionPolicy.deleteAfter = undefined;
          } else {
            if (isNaN(duration) || duration < 0) {
              duration = INDEFINITE_ARCHIVAL;
            }
            newDistributionPolicy.deleteAfter =
              duration === 0 ? undefined : duration;
          }
        }
        if (typeof allowedBroadcasters === "string") {
          newDistributionPolicy.allowedBroadcasters =
            allowedBroadcasters.split("\n");
        }
        setDistributionPolicy(newDistributionPolicy);
      },
      [distributionPolicy],
    );

    // Handle content rights changes
    const handleContentRightsChange = useCallback(
      (field: string, value: any) => {
        const newRights = { ...contentRights, [field]: value };
        setContentRights(newRights);
      },
      [contentRights],
    );

    const handleSave = useCallback(async () => {
      if (!metadataReady) return;
      const broadcasters = distributionPolicy.allowedBroadcasters
        ?.map((broadcaster) => broadcaster.trim())
        .filter(Boolean);
      if (
        !allowsEveryoneToDistribute(distributionPolicy.allowedBroadcasters) &&
        !broadcasters?.length
      ) {
        toast.show("Broadcaster required", "Enter an allowed broadcaster.");
        return;
      }
      setLoading(true);
      try {
        // Build the metadata object, only including non-empty fields
        const metadata: place.stream.metadata.configuration.Main = {
          ...storedFields.current,
          $type: "place.stream.metadata.configuration",
          captionPolicy: buildCaptionPolicy(captionPolicy),
        };

        // Only include contentWarnings if it has values
        if (contentWarnings && contentWarnings.length > 0) {
          metadata.contentWarnings = { warnings: contentWarnings };
        }

        // Only include contentRights if it has actual values
        const rightsWithLicense = {
          ...contentRights,
          license:
            selectedLicense === "custom"
              ? customLicenseText
              : selectedLicense || undefined,
        };

        // Filter out empty values from contentRights and convert copyrightYear to number
        const filteredRights = Object.fromEntries(
          Object.entries(rightsWithLicense)
            .filter(
              ([_, value]) =>
                value !== undefined && value !== null && value !== "",
            )
            .map(([key, value]) => {
              // Convert copyrightYear to integer as per lexicon
              if (key === "copyrightYear" && typeof value === "string") {
                const year = parseInt(value, 10);
                return [key, isNaN(year) ? undefined : year];
              }
              return [key, value];
            })
            .filter(([_, value]) => value !== undefined),
        );

        if (Object.keys(filteredRights).length > 0) {
          metadata.contentRights = filteredRights;
        }

        // AI training is opt-in: absent an explicit choice, save the record
        // with training disallowed.
        metadata.distributionPolicy = {
          allowGenAiTraining:
            DEFAULT_CONTENT_METADATA.distributionPolicy.allowGenAiTraining,
          clippingPolicy:
            DEFAULT_CONTENT_METADATA.distributionPolicy.clippingPolicy,
          dvrEnabled: DEFAULT_CONTENT_METADATA.distributionPolicy.dvrEnabled,
          dvrWindowSeconds:
            DEFAULT_CONTENT_METADATA.distributionPolicy.dvrWindowSeconds,
          ...distributionPolicy,
        };

        if (distributionPolicy?.allowedBroadcasters) {
          const filteredBs = broadcasters ?? [];
          metadata.distributionPolicy.allowedBroadcasters = filteredBs;
          setDistributionPolicy({
            ...distributionPolicy,
            allowedBroadcasters: filteredBs,
          });
        }

        await saveContentMetadata(metadata);
        setHasMetadata(true);
        // Show success toast
        toast.show(
          hasMetadata ? "Content metadata updated" : "Content metadata created",
          "Your settings have been saved successfully",
        );
      } catch (error) {
        console.error("Failed to save metadata:", error);
        // Show error toast
        toast.show("Failed to save metadata", "Please try again later");
      } finally {
        setLoading(false);
      }
    }, [
      contentWarnings,
      metadataReady,
      contentRights,
      distributionPolicy,
      captionPolicy,
      selectedLicense,
      customLicenseText,
      hasMetadata,
      saveContentMetadata,
    ]);

    if (!metadataReady) {
      return (
        <View style={[gap.all[3], style]}>
          {metadataLoad.did === did && metadataLoad.status === "error" ? (
            <>
              <Text>Couldn't load metadata</Text>
              <Button onPress={() => setLoadAttempt((attempt) => attempt + 1)}>
                <Text>Retry</Text>
              </Button>
            </>
          ) : (
            <Text>Loading metadata...</Text>
          )}
        </View>
      );
    }

    return (
      <>
        <ScrollView
          ref={ref}
          style={[{ flex: 1 }, style]}
          showsVerticalScrollIndicator={false}
          contentContainerStyle={{ flexGrow: 1 }}
        >
          <View style={[gap.all[8], w.percent[100], { alignItems: "stretch" }]}>
            {/* Section Selector */}
            <View style={[gap.all[4], w.percent[100]]}>
              <SegmentedTabs
                options={[
                  { label: "Warnings", value: "contentWarnings" },
                  { label: "Rights", value: "contentRights" },
                  { label: "Distribution", value: "distribution" },
                ]}
                value={activeSection}
                onChange={setActiveSection}
              />
            </View>

            {/* Content Warnings Section */}
            {activeSection === "contentWarnings" && (
              <View style={[gap.all[3], w.percent[100]]}>
                <View
                  style={[
                    layout.flex.row,
                    layout.flex.alignCenter,
                    w.percent[100],
                    gap.all[2],
                  ]}
                >
                  <Text size="lg">Content Warnings</Text>
                </View>
                <View style={[gap.all[2], w.percent[100]]}>
                  {CONTENT_WARNINGS.map((warning) => (
                    <View key={warning.value} style={[w.percent[100]]}>
                      <Tooltip content={warning.description} position="top">
                        <Checkbox
                          checked={contentWarnings.includes(warning.value)}
                          onCheckedChange={(checked) =>
                            handleContentWarningChange(warning.value, checked)
                          }
                          label={warning.label}
                          style={[{ fontSize: 12 }]}
                        />
                      </Tooltip>
                    </View>
                  ))}
                </View>
                <Admonition variant="info" size="sm">
                  <Text size="sm">
                    You are required to disclose if your content is not suitable
                    for certain viewers.
                  </Text>
                </Admonition>
                <Admonition variant="warning" size="sm">
                  <Text size="sm">
                    Your node may prohibit some of this content. Read their
                    community guidelines to make sure.{" "}
                    <Pressable
                      onPress={() =>
                        Linking.openURL(
                          "https://blog.stream.place/3mcqwibo4ks2w",
                        )
                      }
                    >
                      <Text size="sm" color={th.theme.colors.primary}>
                        Learn more{" "}
                        <ExternalLink
                          size="14"
                          style={{ marginVertical: -2 }}
                        />
                      </Text>
                    </Pressable>
                  </Text>
                </Admonition>
              </View>
            )}

            {/* Content Rights Section */}
            {activeSection === "contentRights" && (
              <View style={[gap.all[3], w.percent[100]]}>
                <View
                  style={[
                    layout.flex.row,
                    layout.flex.alignCenter,
                    w.percent[100],
                    gap.all[2],
                  ]}
                >
                  <Text>Content Rights</Text>
                  <Text muted>(optional)</Text>
                </View>

                <View style={[gap.all[3], w.percent[100]]}>
                  <View
                    style={[
                      layout.flex.row,
                      layout.flex.alignCenter,
                      w.percent[100],
                    ]}
                  >
                    <Text
                      style={[
                        text.neutral[300],
                        {
                          minWidth: 100,
                          textAlign: "left",
                          paddingBottom: 8,
                          fontSize: 14,
                        },
                      ]}
                    >
                      Copyright Year
                    </Text>
                    <View style={[flex.values[1]]}>
                      <Input
                        value={contentRights.copyrightYear?.toString() || ""}
                        onChange={(value) =>
                          handleContentRightsChange("copyrightYear", value)
                        }
                        placeholder={currentYear.toString()}
                        variant="filled"
                        inputStyle={[
                          p[3],
                          r.md,
                          bg.neutral[800],
                          text.white,
                          borders.width.thin,
                          borders.color.neutral[600],
                          w.percent[100],
                        ]}
                      />
                    </View>
                  </View>

                  <View
                    style={[
                      layout.flex.row,
                      layout.flex.alignCenter,
                      w.percent[100],
                    ]}
                  >
                    <Text
                      style={[
                        text.neutral[300],
                        {
                          minWidth: 100,
                          textAlign: "left",
                          paddingBottom: 8,
                          fontSize: 14,
                        },
                      ]}
                    >
                      License
                    </Text>
                    <View style={[flex.values[1]]}>
                      <Select
                        value={selectedLicense}
                        onValueChange={(value) => {
                          setSelectedLicense(value);
                          handleContentRightsChange(
                            "license",
                            value === "custom" ? customLicenseText : value,
                          );
                        }}
                        placeholder="Select a license"
                        items={LICENSE_OPTIONS.map((opt) => ({
                          label: opt.label,
                          value: opt.value,
                          description: opt.description,
                        }))}
                        style={[
                          p[3],
                          r.md,
                          bg.neutral[800],
                          text.white,
                          borders.width.thin,
                          borders.color.neutral[600],
                          w.percent[100],
                        ]}
                      />
                    </View>
                  </View>

                  {/* Custom License Text Input */}
                  {selectedLicense === "custom" && (
                    <View
                      style={[
                        layout.flex.row,
                        layout.flex.alignCenter,
                        w.percent[100],
                      ]}
                    >
                      <Text
                        style={[
                          text.neutral[300],
                          {
                            minWidth: 100,
                            textAlign: "left",
                            paddingBottom: 8,
                            fontSize: 14,
                          },
                        ]}
                      >
                        Custom License
                      </Text>
                      <View style={[flex.values[1]]}>
                        <Textarea
                          value={customLicenseText}
                          onChangeText={(value) => {
                            setCustomLicenseText(value);
                            if (selectedLicense === "custom") {
                              handleContentRightsChange("license", value);
                            }
                          }}
                          placeholder="Enter your custom license terms..."
                          style={[
                            p[3],
                            r.md,
                            bg.neutral[800],
                            text.white,
                            borders.width.thin,
                            borders.color.neutral[600],
                            w.percent[100],
                          ]}
                        />
                      </View>
                    </View>
                  )}

                  <View
                    style={[
                      layout.flex.row,
                      layout.flex.alignCenter,
                      w.percent[100],
                    ]}
                  >
                    <Text
                      style={[
                        text.neutral[300],
                        {
                          minWidth: 100,
                          textAlign: "left",
                          paddingBottom: 8,
                          fontSize: 14,
                        },
                      ]}
                    >
                      Copyright Notice
                    </Text>
                    <View style={[flex.values[1]]}>
                      <Textarea
                        value={contentRights.copyrightNotice || ""}
                        onChangeText={(value: string) =>
                          handleContentRightsChange("copyrightNotice", value)
                        }
                        placeholder="Enter your copyright notice..."
                        style={[
                          p[3],
                          r.md,
                          bg.neutral[800],
                          text.white,
                          borders.width.thin,
                          borders.color.neutral[600],
                          w.percent[100],
                        ]}
                      />
                    </View>
                  </View>

                  <View
                    style={[
                      layout.flex.row,
                      layout.flex.alignCenter,
                      w.percent[100],
                    ]}
                  >
                    <Text
                      style={[
                        text.neutral[300],
                        {
                          minWidth: 100,
                          textAlign: "left",
                          paddingBottom: 8,
                          fontSize: 14,
                        },
                      ]}
                    >
                      Credit Line
                    </Text>
                    <View style={[flex.values[1]]}>
                      <Textarea
                        value={contentRights.creditLine || ""}
                        onChangeText={(value: string) =>
                          handleContentRightsChange("creditLine", value)
                        }
                        placeholder="Enter your credit line..."
                        style={[
                          p[3],
                          r.md,
                          bg.neutral[800],
                          text.white,
                          borders.width.thin,
                          borders.color.neutral[600],
                          w.percent[100],
                        ]}
                      />
                    </View>
                  </View>
                </View>
              </View>
            )}

            {/* Distribution Section */}
            {activeSection === "distribution" && (
              <View style={[gap.all[3], w.percent[100]]}>
                <View
                  style={[
                    layout.flex.row,
                    layout.flex.alignCenter,
                    w.percent[100],
                    gap.all[2],
                  ]}
                >
                  <Text>Distribution</Text>
                  <Text muted>(optional)</Text>
                </View>

                {/* Live DVR & Rewind */}
                <View
                  testID="content-metadata-dvr-enabled"
                  style={[gap.all[2], w.percent[100]]}
                >
                  <Checkbox
                    checked={distributionPolicy.dvrEnabled === true}
                    onCheckedChange={(checked) =>
                      handleDistributionPolicyChange({ dvrEnabled: checked })
                    }
                    label="Allow live DVR & rewind"
                    style={[{ fontSize: 12 }]}
                  />
                  <Text size="xs" color="muted">
                    Lets viewers rewind your running livestream. With the full
                    stream kept, its recording and transcript are published to
                    your account while you're live.
                  </Text>
                </View>

                {distributionPolicy.dvrEnabled === true && (
                  <View
                    testID="content-metadata-dvr-window"
                    style={[gap.all[2], w.percent[100]]}
                  >
                    <Text size="sm" weight="medium">
                      DVR Rewind Window
                    </Text>
                    <Text size="xs" color="muted">
                      Viewers can always rewind up to 24 hours. With a shorter
                      window, older footage is deleted and nothing is published
                      to your account.
                    </Text>
                    <SegmentedTabs
                      options={[
                        { label: "Full stream", value: "-1" },
                        { label: "5m", value: "300" },
                        { label: "15m", value: "900" },
                        { label: "30m", value: "1800" },
                        { label: "1h", value: "3600" },
                      ]}
                      value={String(
                        distributionPolicy.dvrWindowSeconds &&
                          distributionPolicy.dvrWindowSeconds > 0
                          ? distributionPolicy.dvrWindowSeconds
                          : -1,
                      )}
                      onChange={(val) =>
                        handleDistributionPolicyChange({
                          dvrWindowSeconds: parseInt(val, 10),
                        })
                      }
                    />
                  </View>
                )}

                {/* Clipping Policy */}
                <View
                  testID="content-metadata-clipping-policy"
                  style={[gap.all[2], w.percent[100]]}
                >
                  <Text size="sm" weight="medium">
                    Clipping
                  </Text>
                  <Text size="xs" color="muted">
                    Controls who can create clips from your livestreams and
                    VODs. A clip publishes just that part of your stream to your
                    account.
                  </Text>
                  <SegmentedTabs
                    options={[
                      { label: "Everyone", value: "everyone" },
                      { label: "Mods only", value: "mods" },
                      { label: "Off", value: "off" },
                    ]}
                    value={
                      (distributionPolicy.clippingPolicy as
                        "everyone" | "mods" | "off" | undefined) ??
                      DEFAULT_CONTENT_METADATA.distributionPolicy.clippingPolicy
                    }
                    onChange={(val) =>
                      handleDistributionPolicyChange({
                        clippingPolicy: val as "everyone" | "mods" | "off",
                      })
                    }
                  />
                </View>

                {/* allow everyone to distribute your content */}
                <Tooltip
                  content="Distribution of your content is unlimited, but they still have to respect the deleteAfter policy below."
                  position="top"
                >
                  <Checkbox
                    checked={allowsEveryoneToDistribute(
                      distributionPolicy.allowedBroadcasters,
                    )}
                    onCheckedChange={(checked) =>
                      handleDistributionPolicyChange({
                        allowedBroadcasters: checked
                          ? ALL_BROADCASTERS
                          : broadcasterDID || "",
                      })
                    }
                    label={"Allow everyone to distribute your content"}
                    style={[{ fontSize: 12 }]}
                  />
                </Tooltip>

                {/* allowedBroadcasters */}
                {!allowsEveryoneToDistribute(
                  distributionPolicy.allowedBroadcasters,
                ) && (
                  <View style={[gap.all[3], w.percent[100]]}>
                    <View
                      style={[
                        layout.flex.row,
                        layout.flex.alignCenter,
                        w.percent[100],
                      ]}
                    >
                      <Text
                        leading="tight"
                        style={[
                          text.neutral[300],
                          {
                            minWidth: 100,
                            maxWidth: 100,
                            textAlign: "left",
                            paddingBottom: 8,
                            fontSize: 14,
                          },
                        ]}
                      >
                        Allowed Broadcasters
                      </Text>
                      <View style={[flex.values[1]]}>
                        <Text
                          style={[
                            text.gray[500],
                            { fontSize: 12, paddingBottom: 4 },
                          ]}
                        >
                          Enter the did:webs of the broadcasters you want to
                          allow to distribute your content, one per line.
                        </Text>
                        <Input
                          multiline={true}
                          numberOfLines={4}
                          value={
                            distributionPolicy.allowedBroadcasters?.join(
                              "\n",
                            ) || ""
                          }
                          onChange={(value) => {
                            handleDistributionPolicyChange({
                              allowedBroadcasters: value,
                            });
                          }}
                          variant="filled"
                          inputStyle={[
                            p[3],
                            r.md,
                            bg.neutral[800],
                            text.white,
                            borders.width.thin,
                            borders.color.neutral[600],
                            w.percent[100],
                          ]}
                        />
                      </View>
                    </View>
                  </View>
                )}

                <Tooltip
                  content="Off by default: every segment you stream is marked as not available for generative AI training unless you turn this on."
                  position="top"
                >
                  <Checkbox
                    checked={
                      distributionPolicy.allowGenAiTraining ??
                      DEFAULT_CONTENT_METADATA.distributionPolicy
                        .allowGenAiTraining
                    }
                    onCheckedChange={(checked) =>
                      handleDistributionPolicyChange({
                        allowGenAiTraining: checked,
                      })
                    }
                    label={
                      "Allow your content to be used for generative AI training"
                    }
                    style={[{ fontSize: 12 }]}
                  />
                </Tooltip>

                <Tooltip
                  content="Explicitly allow indefinite archiving. Without a deadline, your preference is unspecified."
                  position="top"
                >
                  <Checkbox
                    checked={
                      distributionPolicy.deleteAfter === INDEFINITE_ARCHIVAL
                    }
                    onCheckedChange={(checked) => {
                      if (checked) {
                        handleDistributionPolicyChange({
                          deleteAfter: String(INDEFINITE_ARCHIVAL),
                        });
                      } else {
                        handleDistributionPolicyChange({
                          deleteAfter: String(
                            DEFAULT_CONTENT_METADATA.distributionPolicy
                              .deleteAfter ?? "",
                          ),
                        });
                      }
                    }}
                    label={"Explicitly allow indefinite archiving"}
                    style={[{ fontSize: 12 }]}
                  />
                </Tooltip>

                {/* deleteAfter */}
                {distributionPolicy.deleteAfter !== INDEFINITE_ARCHIVAL && (
                  <View style={[gap.all[3], w.percent[100]]}>
                    <View
                      style={[
                        layout.flex.row,
                        layout.flex.alignCenter,
                        w.percent[100],
                      ]}
                    >
                      <Text
                        style={[
                          text.neutral[300],
                          {
                            minWidth: 100,
                            textAlign: "left",
                            paddingBottom: 8,
                            fontSize: 14,
                          },
                        ]}
                      >
                        Delete After
                      </Text>
                      <View style={[flex.values[1]]}>
                        <Text
                          style={[
                            text.gray[500],
                            { fontSize: 12, paddingBottom: 4 },
                          ]}
                        >
                          Duration in seconds. Leave blank for no specified
                          deadline.
                        </Text>
                        <Input
                          placeholder="No deletion deadline specified"
                          value={
                            distributionPolicy.deleteAfter?.toString() || ""
                          }
                          onChange={(value) => {
                            handleDistributionPolicyChange({
                              deleteAfter: value,
                            });
                          }}
                          keyboardType="numeric"
                          variant="filled"
                          inputStyle={[
                            p[3],
                            r.md,
                            bg.neutral[800],
                            text.white,
                            borders.width.thin,
                            borders.color.neutral[600],
                            w.percent[100],
                          ]}
                        />
                      </View>
                    </View>
                  </View>
                )}
              </View>
            )}

            <CaptionPolicyFields
              value={captionPolicy}
              onChange={setCaptionPolicy}
              renderLanguagePicker={renderLanguagePicker}
            />

            {/* Save Button - Always visible */}
            <View style={[layout.flex.center, w.percent[100]]}>
              <Button
                onPress={handleSave}
                testID="dashboard-metadata-save"
                loading={loading}
                disabled={loading}
                style={[
                  bg.primary[500],
                  r.md,
                  gap.all[3],
                  { minWidth: 200 },
                  layout.flex.center,
                  { opacity: loading ? 0.5 : 1 },
                ]}
              >
                <Text
                  style={[
                    text.white,
                    w.percent[100],
                    { fontSize: 16, fontWeight: "bold" },
                  ]}
                >
                  {hasMetadata ? "Update Metadata" : "Save Metadata"}
                </Text>
              </Button>
            </View>
          </View>
        </ScrollView>
      </>
    );
  },
);

ContentMetadataForm.displayName = "ContentMetadataForm";
