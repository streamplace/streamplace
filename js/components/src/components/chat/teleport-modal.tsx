import {
  createTeleport,
  formatHandle,
  formatHandleWithAt,
} from "@streamplace/core";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Platform, ScrollView, useWindowDimensions, View } from "react-native";
import { useLivestreamStore } from "../../livestream-store";
import {
  useDID,
  usePDSAgent,
  useStreamplaceStore,
} from "../../streamplace-store";
import { Button, Input, ResponsiveDialog, Text, useTheme } from "../ui";

// Mount only while open so each invocation starts with a fresh search.
export function TeleportModal({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation("common");
  const { theme } = useTheme();
  const { height } = useWindowDimensions();
  const agent = usePDSAgent();
  const did = useDID();
  const livestream = useLivestreamStore((state) => state.livestream);
  const setActiveTeleportUri = useLivestreamStore(
    (state) => state.setActiveTeleportUri,
  );
  const liveUsers = useStreamplaceStore((state) => state.liveUsers);
  const loading = useStreamplaceStore((state) => state.liveUsersLoading);
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);

  const candidates = liveUsers?.filter((stream) => stream.author.did !== did);
  const target = candidates?.find((stream) => stream.uri === selected);
  const filter = query.trim().replace(/^@/, "").toLowerCase();
  const matches = candidates?.filter(
    (stream) =>
      formatHandle(stream.author).toLowerCase().includes(filter) ||
      String(stream.record.title ?? "")
        .toLowerCase()
        .includes(filter),
  );
  const canTeleport =
    agent &&
    did &&
    livestream?.author.did === did &&
    !livestream.record.endedAt;

  const submit = async () => {
    if (!target || !canTeleport || submitting) return;
    setSubmitting(true);
    setError(null);
    const result = await createTeleport(
      agent,
      did,
      target.author.did,
      10,
      livestream,
      setActiveTeleportUri,
    );
    if (result.success) {
      onClose();
    } else {
      setError(t("teleport-error-create"));
      setSubmitting(false);
    }
  };

  return (
    <ResponsiveDialog
      open
      onOpenChange={(open) => !open && !submitting && onClose()}
      dismissible={!submitting}
      showCloseButton={false}
      title={t("teleport-dialog-title")}
      description={t("teleport-dialog-description")}
      size="md"
    >
      <View style={{ gap: theme.spacing[3], paddingTop: theme.spacing[3] }}>
        <Input
          testID="teleport-search"
          accessibilityLabel={t("teleport-search-label")}
          placeholder={t("teleport-search-placeholder")}
          autoFocus={Platform.OS === "web"}
          autoCapitalize="none"
          autoCorrect={false}
          value={query}
          onChangeText={setQuery}
        />
        {matches?.length ? (
          <ScrollView
            keyboardShouldPersistTaps="handled"
            style={{ maxHeight: height * 0.35 }}
            contentContainerStyle={{ gap: theme.spacing[1] }}
          >
            {matches.map((stream) => (
              <Button
                key={stream.uri}
                variant={stream.uri === selected ? "primary" : "secondary"}
                accessibilityState={{ selected: stream.uri === selected }}
                onPress={() => {
                  setSelected(stream.uri);
                  setError(null);
                }}
              >
                <View style={{ flex: 1 }}>
                  <Text numberOfLines={1}>
                    {formatHandleWithAt(stream.author)}
                  </Text>
                  {stream.record.title && (
                    <Text numberOfLines={1} size="sm">
                      {String(stream.record.title)}
                    </Text>
                  )}
                </View>
              </Button>
            ))}
          </ScrollView>
        ) : (
          <Text color="muted">
            {t(
              loading && !liveUsers
                ? "teleport-loading-streamers"
                : candidates?.length
                  ? "teleport-no-matching-streamers"
                  : "teleport-empty-streamers",
            )}
          </Text>
        )}
        {(error || (selected && !target)) && (
          <Text
            accessibilityRole="alert"
            style={{ color: theme.colors.danger }}
          >
            {error ?? t("teleport-selection-expired")}
          </Text>
        )}
        <View
          style={{
            flexDirection: "row",
            justifyContent: "flex-end",
            gap: theme.spacing[2],
          }}
        >
          <Button
            width="min"
            variant="secondary"
            onPress={onClose}
            disabled={submitting}
          >
            {t("cancel")}
          </Button>
          <Button
            width="min"
            testID="teleport-submit"
            onPress={submit}
            disabled={!target || !canTeleport || submitting}
          >
            {t(submitting ? "teleport-starting" : "teleport-start")}
          </Button>
        </View>
      </View>
    </ResponsiveDialog>
  );
}
