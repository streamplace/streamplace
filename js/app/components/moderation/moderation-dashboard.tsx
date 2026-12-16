import {
  Admonition,
  Badge,
  Button,
  hexToRgba,
  Icon,
  Input,
  LiveBadge,
  SegmentedTabs,
  Text,
  useDID,
  useIsAdmin,
  useStreamplaceStore,
  useTheme,
  useToast,
  View,
} from "@streamplace/components";
import {
  borderRadius,
  fontFamilies,
  fontWeights,
  spacing,
  tabularNums,
  touchTargets,
  typeScale,
  typography,
} from "@streamplace/components/src/lib/theme/tokens";
import {
  CheckCircle2,
  Clock,
  Lock,
  RotateCcw,
  Search,
  ShieldAlert,
  Users,
} from "lucide-react-native";
import { useMemo, useState } from "react";
import { Pressable, ScrollView, useWindowDimensions } from "react-native";
import { useStore } from "store";
import { useUserProfile } from "store/hooks";
import {
  eventBadgeVariant,
  ModerationActionPanel,
  reviewStateBadge,
  subjectKindIcon,
  subjectKindLabel,
  type WebPressableState,
} from "./action-panel";
import {
  ACTION_LABELS,
  applyMockModerationAction,
  INITIAL_EVENTS,
  INITIAL_SUBJECTS,
  LABEL_DEFINITIONS,
  type ModActionKind,
  type ModerationEvent,
  type ModerationSubject,
  REPORT_REASON_LABELS,
  type ReviewState,
  type SubjectKind,
} from "./mock-data";

type DashboardSection = "queue" | "events" | "accounts" | "policy";
type QueueTab = ReviewState | "all";
type SubjectFilter = SubjectKind | "all";
type EventFilter =
  "all" | "report" | "takedown" | "label" | "escalate" | "comment";

const SECTION_OPTIONS: { label: string; value: DashboardSection }[] = [
  { label: "Queue", value: "queue" },
  { label: "Events", value: "events" },
  { label: "Accounts", value: "accounts" },
  { label: "Policy", value: "policy" },
];

const QUEUE_TABS: { key: QueueTab; label: string }[] = [
  { key: "open", label: "Unreviewed" },
  { key: "escalated", label: "Escalated" },
  { key: "appealed", label: "Appealed" },
  { key: "closed", label: "Resolved" },
  { key: "all", label: "All" },
];

const SUBJECT_TYPE_FILTERS: { key: SubjectFilter; label: string }[] = [
  { key: "all", label: "All types" },
  { key: "livestream", label: "Livestream" },
  { key: "chat", label: "Chat" },
  { key: "vod", label: "VOD" },
  { key: "account", label: "Account" },
];

const EVENT_FILTERS: { key: EventFilter; label: string }[] = [
  { key: "all", label: "All" },
  { key: "report", label: "Reports" },
  { key: "takedown", label: "Takedowns" },
  { key: "label", label: "Labels" },
  { key: "escalate", label: "Escalations" },
  { key: "comment", label: "Notes" },
];

const SEVERITY_VARIANT: Record<
  "inform" | "alert" | "takedown",
  "neutral" | "warning" | "danger"
> = {
  inform: "neutral",
  alert: "warning",
  takedown: "danger",
};

export function ModerationDashboard() {
  const { theme } = useTheme();
  const c = theme.colors;
  const did = useDID();
  const isAdmin = useIsAdmin();
  const adminDIDs = useStreamplaceStore((s) => s.adminDIDs);
  const openLoginModal = useStore((s) => s.openLoginModal);
  const userProfile = useUserProfile();
  const toast = useToast();
  const { width } = useWindowDimensions();

  const isWide = width >= 960;

  const [section, setSection] = useState<DashboardSection>("queue");
  const [subjects, setSubjects] =
    useState<ModerationSubject[]>(INITIAL_SUBJECTS);
  const [events, setEvents] = useState<ModerationEvent[]>(INITIAL_EVENTS);
  const [dirty, setDirty] = useState(false);

  const [queueTab, setQueueTab] = useState<QueueTab>("open");
  const [kindFilter, setKindFilter] = useState<SubjectFilter>("all");
  const [takedownsOnly, setTakedownsOnly] = useState(false);
  const [searchQuery, setSearchQuery] = useState("");
  const [selectedId, setSelectedId] = useState<string>(INITIAL_SUBJECTS[0].id);
  const [pinnedSubjectId, setPinnedSubjectId] = useState<string | null>(null);
  const [mobileDetailOpen, setMobileDetailOpen] = useState(false);

  const [eventFilter, setEventFilter] = useState<EventFilter>("all");
  const [accountQuery, setAccountQuery] = useState("");

  const queueCounts = useMemo(() => {
    const counts: Record<QueueTab, number> = {
      open: 0,
      escalated: 0,
      appealed: 0,
      closed: 0,
      all: subjects.length,
    };
    for (const s of subjects) {
      counts[s.reviewState] += 1;
    }
    return counts;
  }, [subjects]);

  const actionsTakenCount = useMemo(
    () =>
      events.filter((e) => e.action !== "report" && e.action !== "appeal")
        .length,
    [events],
  );

  const filteredSubjects = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return subjects
      .filter((s) => {
        if (queueTab !== "all" && s.reviewState !== queueTab) return false;
        if (kindFilter !== "all" && s.kind !== kindFilter) return false;
        if (takedownsOnly && !s.takendown) return false;
        if (!q) return true;
        return (
          s.handle.toLowerCase().includes(q) ||
          s.did.toLowerCase().includes(q) ||
          s.title.toLowerCase().includes(q) ||
          (s.excerpt?.toLowerCase().includes(q) ?? false) ||
          s.labels.some((l) => l.toLowerCase().includes(q)) ||
          s.tags.some((t) => t.toLowerCase().includes(q))
        );
      })
      .sort((a, b) => b.priorityScore - a.priorityScore);
  }, [subjects, queueTab, kindFilter, takedownsOnly, searchQuery]);

  const activeSubject = useMemo(
    () =>
      filteredSubjects.find((s) => s.id === selectedId) ??
      (pinnedSubjectId
        ? subjects.find((s) => s.id === pinnedSubjectId)
        : undefined) ??
      filteredSubjects[0],
    [subjects, selectedId, pinnedSubjectId, filteredSubjects],
  );

  const activeSubjectEvents = useMemo(
    () =>
      activeSubject
        ? events.filter((e) => e.subjectId === activeSubject.id)
        : [],
    [events, activeSubject],
  );

  const filteredEvents = useMemo(() => {
    if (eventFilter === "all") return events;
    return events.filter((e) => e.action === eventFilter);
  }, [events, eventFilter]);

  const filteredAccounts = useMemo(() => {
    const q = accountQuery.trim().toLowerCase();
    return subjects.filter((s) => {
      if (!q) return true;
      return (
        s.handle.toLowerCase().includes(q) ||
        s.did.toLowerCase().includes(q) ||
        s.displayName.toLowerCase().includes(q)
      );
    });
  }, [subjects, accountQuery]);

  if (!did || !isAdmin) {
    return (
      <ScrollView contentInsetAdjustmentBehavior="automatic">
        <View
          testID="moderation-access-denied"
          style={{
            flex: 1,
            alignItems: "center",
            justifyContent: "center",
            paddingHorizontal: spacing[4],
            paddingVertical: spacing[12],
          }}
        >
          <View
            style={{
              maxWidth: 440,
              width: "100%",
              backgroundColor: c.surface1,
              borderWidth: 1,
              borderColor: c.borderSubtle,
              borderRadius: borderRadius.lg,
              padding: spacing[6],
              alignItems: "center",
              gap: spacing[3],
            }}
          >
            <View
              style={{
                width: 48,
                height: 48,
                borderRadius: borderRadius.full,
                backgroundColor: hexToRgba(c.danger, 0.14),
                alignItems: "center",
                justifyContent: "center",
              }}
            >
              <Icon icon={Lock} size={22} color={c.danger} />
            </View>
            <Text
              style={{
                fontSize: typeScale.lg.fontSize,
                lineHeight: typeScale.lg.lineHeight,
                fontFamily: fontFamilies.semiBold,
                fontWeight: fontWeights.semibold,
                color: c.text1,
                textAlign: "center",
              }}
            >
              Admin access required
            </Text>
            <Text size="sm" color="muted" style={{ textAlign: "center" }}>
              {!did
                ? "Sign in with a Streamplace node administrator account to view the moderation dashboard."
                : "Your account is not listed as an administrator on this Streamplace node."}
            </Text>
            {!did && (
              <Button
                testID="moderation-sign-in"
                variant="primary"
                width="min"
                onPress={() => openLoginModal()}
              >
                Sign in
              </Button>
            )}
          </View>
        </View>
      </ScrollView>
    );
  }

  const actorHandle = userProfile?.handle || did;

  const handleSubmitAction = (
    payload: {
      action: ModActionKind;
      comment: string;
      labelsToAdd?: string[];
      labelsToRemove?: string[];
      durationHours?: number | null;
    },
    advanceNext: boolean,
  ) => {
    if (!activeSubject) return;
    const currentIndex = filteredSubjects.findIndex(
      (s) => s.id === activeSubject.id,
    );
    const nextCandidate =
      filteredSubjects[currentIndex + 1] ?? filteredSubjects[0];

    const result = applyMockModerationAction(subjects, events, {
      subjectId: activeSubject.id,
      actorHandle,
      ...payload,
    });
    setSubjects(result.subjects);
    setEvents(result.events);
    setDirty(true);

    toast.show(
      `${ACTION_LABELS[payload.action]} (mockup)`,
      `Updated @${activeSubject.handle} locally`,
      { variant: "success" },
    );

    if (advanceNext && nextCandidate && nextCandidate.id !== activeSubject.id) {
      setPinnedSubjectId(null);
      setSelectedId(nextCandidate.id);
    } else {
      setPinnedSubjectId(activeSubject.id);
    }
  };

  const resetDemo = () => {
    setSubjects(INITIAL_SUBJECTS);
    setEvents(INITIAL_EVENTS);
    setSelectedId(INITIAL_SUBJECTS[0].id);
    setPinnedSubjectId(null);
    setQueueTab("open");
    setKindFilter("all");
    setTakedownsOnly(false);
    setSearchQuery("");
    setDirty(false);
  };

  const inspectSubject = (subjectId: string) => {
    setSelectedId(subjectId);
    setPinnedSubjectId(null);
    setQueueTab("all");
    setKindFilter("all");
    setTakedownsOnly(false);
    setSearchQuery("");
    setSection("queue");
    if (!isWide) setMobileDetailOpen(true);
  };

  const renderStatCard = (
    label: string,
    value: number,
    caption: string,
    accentColor?: string,
    testID?: string,
  ) => (
    <View
      testID={testID}
      style={{
        flex: 1,
        minWidth: 140,
        backgroundColor: c.surface1,
        borderWidth: 1,
        borderColor: c.borderSubtle,
        borderRadius: borderRadius.md,
        padding: spacing[4],
        gap: spacing[1],
      }}
    >
      <Text size="xs" color="muted">
        {label}
      </Text>
      <Text
        style={[
          tabularNums,
          {
            fontSize: typeScale.xl.fontSize,
            lineHeight: typeScale.xl.lineHeight,
            letterSpacing: typeScale.xl.letterSpacing,
            fontFamily: fontFamilies.semiBold,
            fontWeight: fontWeights.semibold,
            color: accentColor ?? c.text1,
          },
        ]}
      >
        {String(value)}
      </Text>
      <Text size="xs" color="muted">
        {caption}
      </Text>
    </View>
  );

  const renderQueueItem = (item: ModerationSubject) => {
    const selected = activeSubject?.id === item.id;
    const status = reviewStateBadge(item);
    const KindIcon = subjectKindIcon(item.kind);

    return (
      <Pressable
        key={item.id}
        testID={`moderation-queue-item-${item.id}`}
        onPress={() => {
          setSelectedId(item.id);
          setPinnedSubjectId(null);
          if (!isWide) setMobileDetailOpen(true);
        }}
        style={({ pressed, hovered }: WebPressableState) => ({
          backgroundColor: selected
            ? c.surface2
            : pressed || hovered
              ? c.surfaceHover
              : c.surface1,
          borderWidth: 1,
          borderColor: selected
            ? c.primary
            : hovered
              ? c.borderStrong
              : c.borderSubtle,
          borderRadius: borderRadius.md,
          padding: spacing[3],
          gap: spacing[2],
        })}
      >
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            justifyContent: "space-between",
            gap: spacing[2],
          }}
        >
          <View
            style={{
              flexDirection: "row",
              flexWrap: "wrap",
              alignItems: "center",
              gap: spacing[2],
              flex: 1,
            }}
          >
            {item.isLive ? (
              <LiveBadge count={item.viewerCount} />
            ) : (
              <Badge variant="neutral">
                <View
                  style={{
                    flexDirection: "row",
                    alignItems: "center",
                    gap: spacing[1],
                  }}
                >
                  <Icon icon={KindIcon} size={12} color={c.text2} />
                  <Text
                    style={{
                      fontSize: typeScale.xs.fontSize,
                      lineHeight: typeScale.xs.lineHeight,
                      color: c.text2,
                    }}
                  >
                    {subjectKindLabel(item.kind)}
                  </Text>
                </View>
              </Badge>
            )}
            <Badge variant={status.variant}>{status.label}</Badge>
          </View>
          <Text size="xs" color="muted" style={tabularNums}>
            {item.lastReportedAt}
          </Text>
        </View>

        <View style={{ gap: spacing[1] }}>
          <Text
            numberOfLines={1}
            style={{
              fontSize: typeScale.sm.fontSize,
              lineHeight: typeScale.sm.lineHeight,
              fontFamily: fontFamilies.semiBold,
              fontWeight: fontWeights.semibold,
              color: c.text1,
            }}
          >
            {`@${item.handle}`}
          </Text>
          <Text size="xs" color="muted" numberOfLines={2}>
            {item.title}
          </Text>
        </View>

        <View
          style={{
            flexDirection: "row",
            flexWrap: "wrap",
            alignItems: "center",
            justifyContent: "space-between",
            gap: spacing[2],
          }}
        >
          <View
            style={{
              flexDirection: "row",
              flexWrap: "wrap",
              gap: spacing[1],
              flex: 1,
            }}
          >
            {item.reasons.map((r) => (
              <Badge key={r} variant="warning">
                {REPORT_REASON_LABELS[r]}
              </Badge>
            ))}
            {item.labels.map((l) => (
              <Badge key={l} variant="accent">
                {l}
              </Badge>
            ))}
          </View>
          <Text size="xs" color="muted" style={tabularNums}>
            {`P${item.priorityScore} · ${item.reportCount}r`}
          </Text>
        </View>
      </Pressable>
    );
  };

  return (
    <ScrollView
      contentInsetAdjustmentBehavior="automatic"
      keyboardShouldPersistTaps="handled"
      style={{ flex: 1, backgroundColor: c.surface0 }}
    >
      <View
        testID="moderation-dashboard"
        style={{
          alignSelf: "center",
          width: "100%",
          maxWidth: 1280,
          paddingHorizontal: spacing[4],
          paddingVertical: spacing[6],
          gap: spacing[4],
        }}
      >
        {/* Header */}
        <View
          style={{
            flexDirection: "row",
            flexWrap: "wrap",
            alignItems: "center",
            justifyContent: "space-between",
            gap: spacing[3],
          }}
        >
          <View style={{ gap: spacing[1], flex: 1, minWidth: 220 }}>
            <View
              style={{
                flexDirection: "row",
                alignItems: "center",
                gap: spacing[2],
              }}
            >
              <Icon icon={ShieldAlert} size={22} color={c.primary} />
              <Text
                style={{
                  fontSize: typeScale.xl.fontSize,
                  lineHeight: typeScale.xl.lineHeight,
                  letterSpacing: typeScale.xl.letterSpacing,
                  fontFamily: fontFamilies.semiBold,
                  fontWeight: fontWeights.semibold,
                  color: c.text1,
                }}
              >
                Moderation
              </Text>
              <Badge variant="accent">Mockup</Badge>
            </View>
            <Text size="sm" color="muted">
              In-house triage queue, event audit log, and policy controls for
              node admins.
            </Text>
          </View>

          {dirty && (
            <Button
              testID="moderation-reset-demo"
              variant="secondary"
              size="sm"
              width="min"
              leftIcon={<Icon icon={RotateCcw} size={14} color={c.text1} />}
              onPress={resetDemo}
            >
              Reset demo data
            </Button>
          )}
        </View>

        <Admonition variant="info" size="sm" title="Mockup preview">
          Sample data only — actions update local state in your browser and are
          not wired to a moderation backend yet.
        </Admonition>

        {/* Overview KPI strip */}
        <View
          style={{
            flexDirection: "row",
            flexWrap: "wrap",
            gap: spacing[3],
          }}
        >
          {renderStatCard(
            "Unreviewed",
            queueCounts.open,
            "Awaiting triage",
            queueCounts.open > 0 ? c.warning : c.success,
            "moderation-stat-unreviewed",
          )}
          {renderStatCard(
            "Escalated",
            queueCounts.escalated,
            "Needs admin review",
            queueCounts.escalated > 0 ? c.danger : c.text1,
            "moderation-stat-escalated",
          )}
          {renderStatCard(
            "Appeals",
            queueCounts.appealed,
            "Pending decision",
            queueCounts.appealed > 0 ? c.primary : c.text1,
            "moderation-stat-appeals",
          )}
          {renderStatCard(
            "Actions today",
            actionsTakenCount,
            `${queueCounts.closed} resolved subjects`,
            c.success,
            "moderation-stat-actions",
          )}
        </View>

        {/* Primary section switcher */}
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            justifyContent: "space-between",
          }}
        >
          <SegmentedTabs
            options={SECTION_OPTIONS}
            value={section}
            onChange={(val) => {
              setSection(val as DashboardSection);
              setMobileDetailOpen(false);
            }}
            size={isWide ? "md" : "sm"}
          />
        </View>

        {/* Queue view */}
        {section === "queue" && (
          <View style={{ gap: spacing[4] }}>
            {/* Queue review-state tabs + search & filters */}
            {(isWide || !mobileDetailOpen) && (
              <View
                style={{
                  backgroundColor: c.surface1,
                  borderWidth: 1,
                  borderColor: c.borderSubtle,
                  borderRadius: borderRadius.lg,
                  padding: spacing[3],
                  gap: spacing[3],
                }}
              >
                <View
                  style={{
                    flexDirection: "row",
                    flexWrap: "wrap",
                    gap: spacing[2],
                  }}
                >
                  {QUEUE_TABS.map((tab) => {
                    const active = queueTab === tab.key;
                    return (
                      <Pressable
                        key={tab.key}
                        testID={`moderation-queue-tab-${tab.key}`}
                        onPress={() => {
                          setQueueTab(tab.key);
                          setPinnedSubjectId(null);
                          setMobileDetailOpen(false);
                        }}
                        style={({ pressed, hovered }: WebPressableState) => ({
                          flexDirection: "row",
                          alignItems: "center",
                          gap: spacing[2],
                          paddingHorizontal: spacing[3],
                          paddingVertical: spacing[2],
                          minHeight: touchTargets.minimum,
                          borderRadius: borderRadius.md,
                          borderWidth: 1,
                          borderColor: active ? c.primary : c.borderSubtle,
                          backgroundColor: active
                            ? hexToRgba(c.primary, 0.14)
                            : pressed || hovered
                              ? c.surface2
                              : c.surface0,
                        })}
                      >
                        <Text
                          size="sm"
                          weight={active ? "semibold" : "normal"}
                          style={{ color: active ? c.primary : c.text1 }}
                        >
                          {tab.label}
                        </Text>
                        <Text
                          size="xs"
                          style={[
                            tabularNums,
                            { color: active ? c.primary : c.text3 },
                          ]}
                        >
                          {String(queueCounts[tab.key])}
                        </Text>
                      </Pressable>
                    );
                  })}
                </View>

                <View
                  style={{
                    flexDirection: isWide ? "row" : "column",
                    alignItems: isWide ? "center" : "stretch",
                    gap: spacing[3],
                  }}
                >
                  <View style={{ flex: 1, minWidth: 220 }}>
                    <Input
                      testID="moderation-search"
                      value={searchQuery}
                      onChangeText={(value) => {
                        setSearchQuery(value);
                        setPinnedSubjectId(null);
                      }}
                      placeholder="Filter by @handle, DID, stream title, or tag…"
                      leftAddon={
                        <Icon icon={Search} size={16} color={c.text3} />
                      }
                      inputStyle={{
                        borderWidth: 0,
                        backgroundColor: "transparent",
                        flex: 1,
                      }}
                      size="sm"
                    />
                  </View>

                  <View
                    style={{
                      flexDirection: "row",
                      flexWrap: "wrap",
                      alignItems: "center",
                      gap: spacing[2],
                    }}
                  >
                    {SUBJECT_TYPE_FILTERS.map((f) => {
                      const active = kindFilter === f.key;
                      return (
                        <Pressable
                          key={f.key}
                          testID={`moderation-kind-filter-${f.key}`}
                          onPress={() => {
                            setKindFilter(f.key);
                            setPinnedSubjectId(null);
                          }}
                          style={({ pressed, hovered }: WebPressableState) => ({
                            paddingHorizontal: spacing[3],
                            paddingVertical: spacing[2],
                            minHeight: touchTargets.minimum,
                            justifyContent: "center",
                            borderRadius: borderRadius.full,
                            borderWidth: 1,
                            borderColor: active ? c.primary : c.borderSubtle,
                            backgroundColor: active
                              ? hexToRgba(c.primary, 0.14)
                              : pressed || hovered
                                ? c.surface2
                                : c.surface0,
                          })}
                        >
                          <Text
                            size="xs"
                            weight={active ? "semibold" : "normal"}
                            style={{ color: active ? c.primary : c.text2 }}
                          >
                            {f.label}
                          </Text>
                        </Pressable>
                      );
                    })}

                    <Pressable
                      testID="moderation-filter-takedowns"
                      onPress={() => {
                        setTakedownsOnly((v) => !v);
                        setPinnedSubjectId(null);
                      }}
                      style={({ pressed, hovered }: WebPressableState) => ({
                        paddingHorizontal: spacing[3],
                        paddingVertical: spacing[2],
                        minHeight: touchTargets.minimum,
                        justifyContent: "center",
                        borderRadius: borderRadius.full,
                        borderWidth: 1,
                        borderColor: takedownsOnly ? c.danger : c.borderSubtle,
                        backgroundColor: takedownsOnly
                          ? hexToRgba(c.danger, 0.14)
                          : pressed || hovered
                            ? c.surface2
                            : c.surface0,
                      })}
                    >
                      <Text
                        size="xs"
                        weight={takedownsOnly ? "semibold" : "normal"}
                        style={{ color: takedownsOnly ? c.danger : c.text2 }}
                      >
                        Taken down only
                      </Text>
                    </Pressable>
                  </View>
                </View>
              </View>
            )}

            {/* Master-detail queue & action panel */}
            {isWide ? (
              <View
                style={{
                  flexDirection: "row",
                  alignItems: "flex-start",
                  gap: spacing[4],
                }}
              >
                <View style={{ flex: 5, gap: spacing[2] }}>
                  {filteredSubjects.length === 0 ? (
                    <View
                      style={{
                        backgroundColor: c.surface1,
                        borderWidth: 1,
                        borderColor: c.borderSubtle,
                        borderRadius: borderRadius.lg,
                        padding: spacing[8],
                        alignItems: "center",
                        gap: spacing[2],
                      }}
                    >
                      <Icon icon={CheckCircle2} size={28} color={c.success} />
                      <Text size="base" weight="medium">
                        Queue clear
                      </Text>
                      <Text size="xs" color="muted">
                        No subjects match the current filter.
                      </Text>
                    </View>
                  ) : (
                    filteredSubjects.map(renderQueueItem)
                  )}
                </View>

                <View style={{ flex: 7 }}>
                  {activeSubject ? (
                    <ModerationActionPanel
                      subject={activeSubject}
                      events={activeSubjectEvents}
                      hasNext={filteredSubjects.length > 1}
                      onSubmitAction={handleSubmitAction}
                    />
                  ) : (
                    <View
                      testID="moderation-empty-panel"
                      style={{
                        backgroundColor: c.surface1,
                        borderWidth: 1,
                        borderColor: c.borderSubtle,
                        borderRadius: borderRadius.lg,
                        padding: spacing[8],
                        alignItems: "center",
                        gap: spacing[2],
                      }}
                    >
                      <Icon icon={CheckCircle2} size={28} color={c.text3} />
                      <Text size="base" weight="medium">
                        No subject selected
                      </Text>
                      <Text size="xs" color="muted">
                        Adjust your filters or choose a subject from the queue.
                      </Text>
                    </View>
                  )}
                </View>
              </View>
            ) : mobileDetailOpen && activeSubject ? (
              <ModerationActionPanel
                subject={activeSubject}
                events={activeSubjectEvents}
                hasNext={filteredSubjects.length > 1}
                onBack={() => setMobileDetailOpen(false)}
                onSubmitAction={handleSubmitAction}
              />
            ) : (
              <View style={{ gap: spacing[2] }}>
                {filteredSubjects.length === 0 ? (
                  <View
                    style={{
                      backgroundColor: c.surface1,
                      borderWidth: 1,
                      borderColor: c.borderSubtle,
                      borderRadius: borderRadius.lg,
                      padding: spacing[8],
                      alignItems: "center",
                      gap: spacing[2],
                    }}
                  >
                    <Icon icon={CheckCircle2} size={28} color={c.success} />
                    <Text size="base" weight="medium">
                      Queue clear
                    </Text>
                    <Text size="xs" color="muted">
                      No subjects match the current filter.
                    </Text>
                  </View>
                ) : (
                  filteredSubjects.map(renderQueueItem)
                )}
              </View>
            )}
          </View>
        )}

        {/* Global Event Audit Log view */}
        {section === "events" && (
          <View testID="moderation-events-view" style={{ gap: spacing[3] }}>
            <View
              style={{
                flexDirection: "row",
                flexWrap: "wrap",
                gap: spacing[2],
              }}
            >
              {EVENT_FILTERS.map((f) => {
                const active = eventFilter === f.key;
                return (
                  <Pressable
                    key={f.key}
                    onPress={() => setEventFilter(f.key)}
                    style={({ pressed, hovered }: WebPressableState) => ({
                      paddingHorizontal: spacing[3],
                      paddingVertical: spacing[2],
                      minHeight: touchTargets.minimum,
                      justifyContent: "center",
                      borderRadius: borderRadius.full,
                      borderWidth: 1,
                      borderColor: active ? c.primary : c.borderSubtle,
                      backgroundColor: active
                        ? hexToRgba(c.primary, 0.14)
                        : pressed || hovered
                          ? c.surface2
                          : c.surface1,
                    })}
                  >
                    <Text
                      size="xs"
                      weight={active ? "semibold" : "normal"}
                      style={{ color: active ? c.primary : c.text2 }}
                    >
                      {f.label}
                    </Text>
                  </Pressable>
                );
              })}
            </View>

            <View style={{ gap: spacing[2] }}>
              {filteredEvents.map((evt) => (
                <Pressable
                  key={evt.id}
                  onPress={() => inspectSubject(evt.subjectId)}
                  style={({ pressed, hovered }: WebPressableState) => ({
                    backgroundColor:
                      pressed || hovered ? c.surfaceHover : c.surface1,
                    borderWidth: 1,
                    borderColor: hovered ? c.borderStrong : c.borderSubtle,
                    borderRadius: borderRadius.md,
                    padding: spacing[3],
                    gap: spacing[2],
                  })}
                >
                  <View
                    style={{
                      flexDirection: "row",
                      flexWrap: "wrap",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: spacing[2],
                    }}
                  >
                    <View
                      style={{
                        flexDirection: "row",
                        flexWrap: "wrap",
                        alignItems: "center",
                        gap: spacing[2],
                      }}
                    >
                      <Badge variant={eventBadgeVariant(evt.action)}>
                        {ACTION_LABELS[evt.action]}
                      </Badge>
                      <Badge variant="neutral">
                        {subjectKindLabel(evt.subjectKind)}
                      </Badge>
                      <Text size="sm" weight="semibold">
                        {`@${evt.subjectHandle}`}
                      </Text>
                    </View>
                    <View
                      style={{
                        flexDirection: "row",
                        alignItems: "center",
                        gap: spacing[1],
                      }}
                    >
                      <Icon icon={Clock} size={12} color={c.text3} />
                      <Text size="xs" color="muted" style={tabularNums}>
                        {evt.createdAt}
                      </Text>
                    </View>
                  </View>

                  <Text size="xs" color="muted">
                    {`Actor: @${evt.actorHandle}`}
                    {evt.reason ? ` · ${REPORT_REASON_LABELS[evt.reason]}` : ""}
                  </Text>
                  {evt.comment ? <Text size="sm">{evt.comment}</Text> : null}
                </Pressable>
              ))}
            </View>
          </View>
        )}

        {/* Accounts & Channels lookup view */}
        {section === "accounts" && (
          <View testID="moderation-accounts-view" style={{ gap: spacing[3] }}>
            <Input
              value={accountQuery}
              onChangeText={setAccountQuery}
              placeholder="Search accounts by @handle or did:plc:…"
              leftAddon={<Icon icon={Search} size={16} color={c.text3} />}
              inputStyle={{
                borderWidth: 0,
                backgroundColor: "transparent",
                flex: 1,
              }}
              size="md"
            />
            <View style={{ gap: spacing[2] }}>
              {filteredAccounts.map((acc) => {
                const status = reviewStateBadge(acc);
                return (
                  <View
                    key={acc.id}
                    style={{
                      backgroundColor: c.surface1,
                      borderWidth: 1,
                      borderColor: c.borderSubtle,
                      borderRadius: borderRadius.md,
                      padding: spacing[4],
                      flexDirection: isWide ? "row" : "column",
                      alignItems: isWide ? "center" : "stretch",
                      justifyContent: "space-between",
                      gap: spacing[3],
                    }}
                  >
                    <View style={{ flex: 1, gap: spacing[1] }}>
                      <View
                        style={{
                          flexDirection: "row",
                          flexWrap: "wrap",
                          alignItems: "center",
                          gap: spacing[2],
                        }}
                      >
                        <Text size="base" weight="semibold">
                          {`@${acc.handle}`}
                        </Text>
                        {acc.isLive && <LiveBadge count={acc.viewerCount} />}
                        <Badge variant={status.variant}>{status.label}</Badge>
                      </View>
                      <Text
                        numberOfLines={1}
                        style={{
                          fontFamily: typography.mono.sm.fontFamily,
                          fontSize: typeScale.xs.fontSize,
                          lineHeight: typeScale.xs.lineHeight,
                          color: c.text3,
                        }}
                      >
                        {acc.did}
                      </Text>
                      <View
                        style={{
                          flexDirection: "row",
                          flexWrap: "wrap",
                          gap: spacing[3],
                        }}
                      >
                        <Text size="xs" color="muted" style={tabularNums}>
                          {`${acc.reportCount} ${acc.reportCount === 1 ? "report" : "reports"}`}
                        </Text>
                        <Text size="xs" color="muted" style={tabularNums}>
                          {`${acc.strikeCount} ${acc.strikeCount === 1 ? "strike" : "strikes"}`}
                        </Text>
                        {acc.labels.length > 0 && (
                          <Text size="xs" style={{ color: c.primary }}>
                            {`Labels: ${acc.labels.join(", ")}`}
                          </Text>
                        )}
                      </View>
                    </View>

                    <Button
                      variant="secondary"
                      size="sm"
                      width="min"
                      onPress={() => inspectSubject(acc.id)}
                    >
                      Inspect
                    </Button>
                  </View>
                );
              })}
            </View>
          </View>
        )}

        {/* Policy / Label definitions & Node admins */}
        {section === "policy" && (
          <View testID="moderation-policy-view" style={{ gap: spacing[4] }}>
            <View
              style={{
                backgroundColor: c.surface1,
                borderWidth: 1,
                borderColor: c.borderSubtle,
                borderRadius: borderRadius.lg,
                padding: spacing[4],
                gap: spacing[3],
              }}
            >
              <View style={{ gap: spacing[1] }}>
                <Text
                  style={{
                    fontSize: typeScale.lg.fontSize,
                    lineHeight: typeScale.lg.lineHeight,
                    fontFamily: fontFamilies.semiBold,
                    fontWeight: fontWeights.semibold,
                    color: c.text1,
                  }}
                >
                  Label definitions
                </Text>
                <Text size="xs" color="muted">
                  Proposed in-house Streamplace label vocabulary (mirrors Ozone
                  labeler definitions).
                </Text>
              </View>

              <View style={{ gap: spacing[2] }}>
                {LABEL_DEFINITIONS.map((def) => (
                  <View
                    key={def.id}
                    style={{
                      backgroundColor: c.surface0,
                      borderWidth: 1,
                      borderColor: c.borderSubtle,
                      borderRadius: borderRadius.md,
                      padding: spacing[3],
                      flexDirection: isWide ? "row" : "column",
                      alignItems: isWide ? "center" : "flex-start",
                      justifyContent: "space-between",
                      gap: spacing[2],
                    }}
                  >
                    <View style={{ flex: 1, gap: spacing[1] }}>
                      <View
                        style={{
                          flexDirection: "row",
                          alignItems: "center",
                          gap: spacing[2],
                        }}
                      >
                        <Text size="sm" weight="semibold">
                          {def.name}
                        </Text>
                        <Text
                          style={{
                            fontFamily: typography.mono.sm.fontFamily,
                            fontSize: typeScale.xs.fontSize,
                            lineHeight: typeScale.xs.lineHeight,
                            color: c.text3,
                          }}
                        >
                          {def.id}
                        </Text>
                      </View>
                      <Text size="xs" color="muted">
                        {def.description}
                      </Text>
                    </View>
                    <View
                      style={{
                        flexDirection: "row",
                        alignItems: "center",
                        gap: spacing[2],
                      }}
                    >
                      <Badge variant={SEVERITY_VARIANT[def.severity]}>
                        {def.severity}
                      </Badge>
                      <Badge variant="neutral">
                        {`default: ${def.defaultSetting}`}
                      </Badge>
                    </View>
                  </View>
                ))}
              </View>
            </View>

            <View
              style={{
                backgroundColor: c.surface1,
                borderWidth: 1,
                borderColor: c.borderSubtle,
                borderRadius: borderRadius.lg,
                padding: spacing[4],
                gap: spacing[3],
              }}
            >
              <View
                style={{
                  flexDirection: "row",
                  alignItems: "center",
                  gap: spacing[2],
                }}
              >
                <Icon icon={Users} size={18} color={c.text2} />
                <Text
                  style={{
                    fontSize: typeScale.lg.fontSize,
                    lineHeight: typeScale.lg.lineHeight,
                    fontFamily: fontFamilies.semiBold,
                    fontWeight: fontWeights.semibold,
                    color: c.text1,
                  }}
                >
                  Node administrators
                </Text>
              </View>
              <Text size="xs" color="muted">
                DIDs authorized via this node&apos;s admin configuration
                (SP_ADMIN_DIDS).
              </Text>
              <View style={{ gap: spacing[2] }}>
                {adminDIDs.map((adminDid) => (
                  <View
                    key={adminDid}
                    style={{
                      backgroundColor: c.surface0,
                      borderWidth: 1,
                      borderColor: c.borderSubtle,
                      borderRadius: borderRadius.md,
                      padding: spacing[3],
                      flexDirection: "row",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: spacing[2],
                    }}
                  >
                    <Text
                      numberOfLines={1}
                      style={{
                        flex: 1,
                        fontFamily: typography.mono.sm.fontFamily,
                        fontSize: typeScale.xs.fontSize,
                        lineHeight: typeScale.xs.lineHeight,
                        color: c.text1,
                      }}
                    >
                      {adminDid}
                    </Text>
                    {adminDid === did && <Badge variant="accent">You</Badge>}
                  </View>
                ))}
              </View>
            </View>
          </View>
        )}
      </View>
    </ScrollView>
  );
}
