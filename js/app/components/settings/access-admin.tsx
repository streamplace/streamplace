import {
  Button,
  Input,
  MenuContainer,
  MenuGroup,
  MenuItem,
  MenuLabel,
  MenuSeparator,
  SegmentedTabs,
  Text,
  useAccessStatus,
  useAvatars,
  useDID,
  useFetchAccessStatus,
  useIsAdmin,
  useTheme,
  useToast,
  useTranslation,
  View,
  zero,
} from "@streamplace/components";
import { usePDSAgent } from "@streamplace/components/src/streamplace-store/xrpc";
import { Lock } from "lucide-react-native";
import { useCallback, useEffect, useMemo, useState } from "react";
import { ActivityIndicator, Platform, ScrollView } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import { place } from "streamplace";
import { SettingsRowItem } from "./components/settings-navigation-item";

type GrantView = place.stream.access.defs.GrantView;
type AccessRole = place.stream.access.defs.Role;
type AccessMode = place.stream.access.defs.Mode;

// admin is always allowlist-only and rejected by updatePolicy.
const POLICY_ROLES = ["streamer", "syndicate", "vod"] as const;
const GRANT_ROLES = ["admin", ...POLICY_ROLES] as const;
const MODES = ["open", "allowlist", "off"] as const;

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof Error && err.message) return err.message;
  if (err && typeof err === "object" && "message" in err) {
    if (typeof err.message === "string" && err.message) return err.message;
  }
  return fallback;
}

export function AccessAdmin() {
  const { t } = useTranslation("settings");
  const { theme } = useTheme();
  const safeAreaInsets = useSafeAreaInsets();
  const agent = usePDSAgent();
  const did = useDID();
  const isAdmin = useIsAdmin();
  const accessStatus = useAccessStatus();
  const fetchAccessStatus = useFetchAccessStatus();
  const toast = useToast();

  const [busy, setBusy] = useState(false);
  const [grants, setGrants] = useState<GrantView[] | null>(null);
  const [grantsLoading, setGrantsLoading] = useState(false);
  const [roleFilter, setRoleFilter] = useState<string>("all");
  const [subject, setSubject] = useState("");
  const [note, setNote] = useState("");
  const [newRole, setNewRole] = useState<string>("streamer");
  const [pendingDelete, setPendingDelete] = useState<string | null>(null);

  const grantRoleOptions = useMemo(
    () =>
      GRANT_ROLES.map((r) => ({
        label: t(`access-role-${r}`),
        value: r,
        testID: `access-grant-role-${r}`,
      })),
    [t],
  );
  const filterOptions = useMemo(
    () => [
      {
        label: t("access-filter-all"),
        value: "all",
        testID: "access-filter-all",
      },
      ...GRANT_ROLES.map((r) => ({
        label: t(`access-role-${r}`),
        value: r,
        testID: `access-filter-${r}`,
      })),
    ],
    [t],
  );

  const canManage = !!agent && !!did && isAdmin;

  const loadGrants = useCallback(async () => {
    if (!canManage || !agent) return;
    setGrantsLoading(true);
    try {
      const res = await agent.client.call(place.stream.access.listGrants, {});
      setGrants(res.grants);
    } catch (e: unknown) {
      console.error("failed to list grants", e);
      toast.show(
        t("access-grants-load-failed"),
        errorMessage(e, t("access-grants-load-failed")),
        { variant: "error" },
      );
    } finally {
      setGrantsLoading(false);
    }
  }, [agent, canManage, t, toast.show]);

  useEffect(() => {
    loadGrants();
  }, [loadGrants]);

  const subjectDids = useMemo(
    () => Array.from(new Set((grants ?? []).map((g) => g.subject as string))),
    [grants],
  );
  const profiles = useAvatars(subjectDids);

  const setMode = async (role: AccessRole, mode: AccessMode) => {
    if (!agent || accessStatus?.policy[role] === mode) return;
    setBusy(true);
    try {
      await agent.client.call(place.stream.access.updatePolicy, {
        roles: [{ role, mode }],
      });
      toast.show(t("access-policy-updated"), t("access-policy-updated"), {
        variant: "success",
      });
      await fetchAccessStatus();
    } catch (e: unknown) {
      console.error("failed to update policy", e);
      toast.show(
        t("access-policy-update-failed"),
        errorMessage(e, t("access-policy-update-failed")),
        { variant: "error" },
      );
    } finally {
      setBusy(false);
    }
  };

  const addGrant = async () => {
    const trimmed = subject.trim().replace(/^@/, "");
    if (!agent || !trimmed) return;
    setBusy(true);
    try {
      await agent.client.call(place.stream.access.createGrant, {
        subject: trimmed,
        role: newRole as AccessRole,
        note: note.trim() || undefined,
      });
      toast.show(
        t("access-grant-created", { subject: trimmed }),
        t("access-grant-created", { subject: trimmed }),
        { variant: "success" },
      );
      setSubject("");
      setNote("");
      await Promise.all([loadGrants(), fetchAccessStatus()]);
    } catch (e: unknown) {
      console.error("failed to create grant", e);
      toast.show(
        t("access-grant-create-failed"),
        errorMessage(e, t("access-grant-create-failed")),
        { variant: "error" },
      );
    } finally {
      setBusy(false);
    }
  };

  const deleteGrant = async (uri: string) => {
    if (!agent) return;
    setBusy(true);
    try {
      await agent.client.call(place.stream.access.deleteGrant, {
        uri,
      });
      toast.show(t("access-grant-deleted"), t("access-grant-deleted"), {
        variant: "success",
      });
      setPendingDelete(null);
      await Promise.all([loadGrants(), fetchAccessStatus()]);
    } catch (e: unknown) {
      console.error("failed to delete grant", e);
      toast.show(
        t("access-grant-delete-failed"),
        errorMessage(e, t("access-grant-delete-failed")),
        { variant: "error" },
      );
    } finally {
      setBusy(false);
    }
  };

  if (!canManage) {
    return (
      <View style={[zero.layout.flex.align.center, zero.px[4], zero.py[6]]}>
        <Text>{t("access-admin-required")}</Text>
      </View>
    );
  }

  const visibleGrants = (grants ?? []).filter(
    (g) => roleFilter === "all" || g.role === roleFilter,
  );

  return (
    <ScrollView
      contentInsetAdjustmentBehavior="automatic"
      keyboardShouldPersistTaps="handled"
      contentContainerStyle={{
        paddingBottom:
          Platform.OS === "ios"
            ? theme.spacing[6]
            : (Platform.OS !== "web" ? theme.spacing[16] : 0) +
              safeAreaInsets.bottom +
              theme.spacing[6],
      }}
    >
      <View style={[zero.layout.flex.align.center, zero.px[2], zero.py[2]]}>
        <View style={{ maxWidth: 500, width: "100%" }}>
          <MenuContainer>
            <View style={[zero.gap.all[2]]}>
              <Text size="2xl" weight="bold">
                {t("access-admin")}
              </Text>
              <Text color="muted">{t("access-admin-description")}</Text>
            </View>

            {busy && (
              <View style={[zero.layout.flex.align.center, zero.py[4]]}>
                <ActivityIndicator />
              </View>
            )}

            <MenuLabel>{t("access-policy")}</MenuLabel>
            <MenuGroup>
              {POLICY_ROLES.map((role, i) => (
                <View key={role} testID={`access-policy-${role}`}>
                  {i > 0 && <MenuSeparator />}
                  <MenuItem>
                    <SettingsRowItem>
                      <View style={[zero.gap.all[2], { flex: 1 }]}>
                        <Text size="sm" weight="semibold">
                          {t(`access-role-${role}`)}
                        </Text>
                        <Text size="xs" color="muted">
                          {t(`access-role-${role}-description`)}
                        </Text>
                        <SegmentedTabs
                          size="sm"
                          options={MODES.map((m) => ({
                            label: t(`access-mode-${m}`),
                            value: m,
                            testID: `access-policy-${role}-${m}`,
                          }))}
                          value={accessStatus?.policy[role] ?? "open"}
                          onChange={(mode) => setMode(role, mode)}
                        />
                      </View>
                    </SettingsRowItem>
                  </MenuItem>
                </View>
              ))}
            </MenuGroup>

            <MenuLabel>{t("access-grants")}</MenuLabel>
            <MenuGroup>
              <MenuItem>
                <SettingsRowItem>
                  <View style={[zero.gap.all[2], { flex: 1 }]}>
                    <Text size="sm" weight="semibold">
                      {t("access-add-grant")}
                    </Text>
                    <Input
                      testID="access-subject-input"
                      placeholder={t("access-subject-placeholder")}
                      value={subject}
                      onChangeText={setSubject}
                      autoCapitalize="none"
                      autoCorrect={false}
                    />
                    <Input
                      testID="access-note-input"
                      placeholder={t("access-note-placeholder")}
                      value={note}
                      onChangeText={setNote}
                    />
                    <View testID="access-grant-role-picker">
                      <SegmentedTabs
                        size="sm"
                        options={grantRoleOptions}
                        value={newRole}
                        onChange={setNewRole}
                      />
                    </View>
                    <Button
                      testID="access-add-grant-button"
                      onPress={addGrant}
                      disabled={busy || !subject.trim()}
                      width="min"
                    >
                      {t("add")}
                    </Button>
                  </View>
                </SettingsRowItem>
              </MenuItem>
              <MenuSeparator />
              <MenuItem>
                <SettingsRowItem>
                  <View style={[zero.gap.all[2], { flex: 1 }]}>
                    <Text size="sm" weight="semibold">
                      {t("access-filter")}
                    </Text>
                    <SegmentedTabs
                      size="sm"
                      options={filterOptions}
                      value={roleFilter}
                      onChange={setRoleFilter}
                    />
                  </View>
                </SettingsRowItem>
              </MenuItem>
              <MenuSeparator />
              {grantsLoading && grants === null ? (
                <View style={[zero.layout.flex.align.center, zero.py[4]]}>
                  <ActivityIndicator />
                </View>
              ) : visibleGrants.length === 0 ? (
                <MenuItem>
                  <SettingsRowItem>
                    <Text size="sm" color="muted">
                      {t("access-no-grants")}
                    </Text>
                  </SettingsRowItem>
                </MenuItem>
              ) : (
                visibleGrants.map((grant, i) => {
                  const key = grant.uri ?? `env:${grant.subject}:${grant.role}`;
                  const handle = profiles[grant.subject]?.handle;
                  const fromEnv = grant.source === "environment";
                  const confirming = !!grant.uri && pendingDelete === grant.uri;
                  return (
                    <View
                      key={key}
                      testID={`access-grant-${grant.role}-${grant.subject}`}
                    >
                      {i > 0 && <MenuSeparator />}
                      <MenuItem>
                        <SettingsRowItem>
                          <View style={[zero.gap.all[2], { flex: 1 }]}>
                            <View
                              style={[
                                zero.layout.flex.direction.row,
                                zero.layout.flex.align.center,
                                zero.gap.all[2],
                                { flexWrap: "wrap" },
                              ]}
                            >
                              <Text size="sm" weight="semibold">
                                {handle ? `@${handle}` : grant.subject}
                              </Text>
                              <RoleBadge
                                label={t(`access-role-${grant.role}`)}
                                color={theme.colors.primary}
                              />
                              {fromEnv && (
                                <RoleBadge
                                  label={t("access-source-environment")}
                                  color={theme.colors.text3}
                                  icon
                                />
                              )}
                            </View>
                            {handle && (
                              <Text size="xs" color="muted">
                                {grant.subject}
                              </Text>
                            )}
                            {grant.note && (
                              <Text size="xs" color="muted">
                                {grant.note}
                              </Text>
                            )}
                            {!fromEnv && grant.uri && (
                              <View
                                style={[
                                  zero.layout.flex.direction.row,
                                  zero.gap.all[2],
                                ]}
                              >
                                {confirming ? (
                                  <>
                                    <Button
                                      testID={`access-confirm-remove-${grant.role}-${grant.subject}`}
                                      variant="danger"
                                      onPress={() => deleteGrant(grant.uri!)}
                                      disabled={busy}
                                      width="min"
                                      size="sm"
                                    >
                                      {t("access-confirm-remove")}
                                    </Button>
                                    <Button
                                      variant="secondary"
                                      onPress={() => setPendingDelete(null)}
                                      disabled={busy}
                                      width="min"
                                      size="sm"
                                    >
                                      {t("cancel")}
                                    </Button>
                                  </>
                                ) : (
                                  <Button
                                    testID={`access-remove-${grant.role}-${grant.subject}`}
                                    variant="danger"
                                    onPress={() => setPendingDelete(grant.uri!)}
                                    disabled={busy}
                                    width="min"
                                    size="sm"
                                  >
                                    {t("access-remove")}
                                  </Button>
                                )}
                              </View>
                            )}
                          </View>
                        </SettingsRowItem>
                      </MenuItem>
                    </View>
                  );
                })
              )}
            </MenuGroup>
          </MenuContainer>
        </View>
      </View>
    </ScrollView>
  );
}

function RoleBadge({
  label,
  color,
  icon,
}: {
  label: string;
  color: string;
  icon?: boolean;
}) {
  const { theme } = useTheme();
  return (
    <View
      style={{
        flexDirection: "row",
        alignItems: "center",
        gap: theme.spacing[1],
        paddingHorizontal: theme.spacing[2],
        paddingVertical: theme.spacing[1],
        borderRadius: theme.borderRadius.full,
        borderWidth: 1,
        borderColor: color,
      }}
    >
      {icon && <Lock size={11} color={color} />}
      <Text size="xs" style={{ color }}>
        {label}
      </Text>
    </View>
  );
}
