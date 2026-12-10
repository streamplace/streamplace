import {
  Badge,
  Button,
  hexToRgba,
  Icon,
  LiveBadge,
  Text,
  Textarea,
  useTheme,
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
  AlertTriangle,
  ArrowLeft,
  Ban,
  CheckCircle2,
  Clock,
  Film,
  Flag,
  MessageSquare,
  Radio,
  RotateCcw,
  Tag,
  User,
  VolumeX,
} from "lucide-react-native";
import { useEffect, useMemo, useState } from "react";
import {
  Keyboard,
  Pressable,
  type PressableStateCallbackType,
} from "react-native";

import {
  ACTION_LABELS,
  LABEL_DEFINITIONS,
  type ModActionKind,
  type ModerationEvent,
  type ModerationSubject,
  REPORT_REASON_LABELS,
  type SubjectKind,
} from "./mock-data";
export type WebPressableState = PressableStateCallbackType & {
  hovered?: boolean;
};

export interface ActionPanelProps {
  subject: ModerationSubject;
  events: ModerationEvent[];
  hasNext: boolean;
  onBack?: () => void;
  onSubmitAction: (
    payload: {
      action: ModActionKind;
      comment: string;
      labelsToAdd?: string[];
      labelsToRemove?: string[];
      durationHours?: number | null;
    },
    advanceNext: boolean,
  ) => void;
}

const DURATION_OPTIONS: { label: string; hours: number | null }[] = [
  { label: "24 hours", hours: 24 },
  { label: "72 hours", hours: 72 },
  { label: "7 days", hours: 168 },
  { label: "Permanent", hours: null },
];

export function subjectKindLabel(kind: SubjectKind): string {
  switch (kind) {
    case "livestream":
      return "Livestream";
    case "chat":
      return "Chat";
    case "vod":
      return "VOD";
    case "account":
      return "Account";
  }
}

export function subjectKindIcon(kind: SubjectKind) {
  switch (kind) {
    case "livestream":
      return Radio;
    case "chat":
      return MessageSquare;
    case "vod":
      return Film;
    case "account":
      return User;
  }
}

export function reviewStateBadge(subject: ModerationSubject): {
  label: string;
  variant: "neutral" | "accent" | "success" | "warning" | "danger";
} {
  if (subject.reviewState === "escalated") {
    return { label: "Escalated", variant: "danger" };
  }
  if (subject.appealed) return { label: "Appealed", variant: "accent" };
  if (subject.takendown) return { label: "Taken down", variant: "danger" };
  if (subject.muted) return { label: "Muted", variant: "neutral" };
  switch (subject.reviewState) {
    case "open":
      return { label: "Unreviewed", variant: "warning" };
    case "appealed":
      return { label: "Appealed", variant: "accent" };
    case "closed":
      return { label: "Resolved", variant: "success" };
  }
}

export function eventBadgeVariant(
  action: ModerationEvent["action"],
): "neutral" | "accent" | "success" | "warning" | "danger" {
  switch (action) {
    case "takedown":
    case "escalate":
      return "danger";
    case "report":
    case "label":
      return "warning";
    case "appeal":
      return "accent";
    case "acknowledge":
    case "reverseTakedown":
    case "resolveAppeal":
      return "success";
    default:
      return "neutral";
  }
}

export function ModerationActionPanel({
  subject,
  events,
  hasNext,
  onBack,
  onSubmitAction,
}: ActionPanelProps) {
  const { theme } = useTheme();
  const c = theme.colors;

  const availableActions = useMemo<
    { key: ModActionKind; label: string; icon: typeof CheckCircle2 }[]
  >(() => {
    const base: {
      key: ModActionKind;
      label: string;
      icon: typeof CheckCircle2;
    }[] = [
      { key: "acknowledge", label: "Acknowledge", icon: CheckCircle2 },
      { key: "label", label: "Label", icon: Tag },
      { key: "escalate", label: "Escalate", icon: AlertTriangle },
      { key: "mute", label: "Mute", icon: VolumeX },
      subject.takendown
        ? {
            key: "reverseTakedown",
            label: "Reverse Takedown",
            icon: RotateCcw,
          }
        : { key: "takedown", label: "Takedown", icon: Ban },
      { key: "comment", label: "Comment", icon: MessageSquare },
    ];
    if (subject.appealed) {
      base.splice(1, 0, {
        key: "resolveAppeal",
        label: "Resolve Appeal",
        icon: Flag,
      });
    }
    return base;
  }, [subject.takendown, subject.appealed]);

  const [selectedAction, setSelectedAction] =
    useState<ModActionKind>("acknowledge");
  const [selectedLabels, setSelectedLabels] = useState<string[]>(
    subject.labels,
  );
  const [durationHours, setDurationHours] = useState<number | null>(72);
  const [note, setNote] = useState("");

  useEffect(() => {
    setSelectedAction(subject.appealed ? "resolveAppeal" : "acknowledge");
    setSelectedLabels(subject.labels);
    setDurationHours(72);
    setNote("");
  }, [subject.id, subject.appealed, subject.labels]);

  const toggleLabel = (labelId: string) => {
    setSelectedLabels((prev) =>
      prev.includes(labelId)
        ? prev.filter((l) => l !== labelId)
        : [...prev, labelId],
    );
  };

  const handleSubmit = (advanceNext: boolean) => {
    const labelsToAdd =
      selectedAction === "label"
        ? selectedLabels.filter((l) => !subject.labels.includes(l))
        : undefined;
    const labelsToRemove =
      selectedAction === "label"
        ? subject.labels.filter((l) => !selectedLabels.includes(l))
        : undefined;

    onSubmitAction(
      {
        action: selectedAction,
        comment: note,
        labelsToAdd,
        labelsToRemove,
        durationHours:
          selectedAction === "takedown" || selectedAction === "mute"
            ? durationHours
            : undefined,
      },
      advanceNext,
    );
    setNote("");
  };

  const status = reviewStateBadge(subject);
  const KindIcon = subjectKindIcon(subject.kind);

  return (
    <View
      testID="moderation-action-panel"
      style={{
        backgroundColor: c.surface1,
        borderWidth: 1,
        borderColor: c.borderSubtle,
        borderRadius: borderRadius.lg,
        padding: spacing[4],
        gap: spacing[4],
      }}
    >
      {onBack && (
        <Pressable
          testID="moderation-back-to-queue"
          onPress={onBack}
          style={({ pressed, hovered }: WebPressableState) => ({
            flexDirection: "row",
            alignItems: "center",
            alignSelf: "flex-start",
            gap: spacing[2],
            paddingVertical: spacing[2],
            paddingHorizontal: spacing[3],
            minHeight: touchTargets.minimum,
            borderRadius: borderRadius.md,
            backgroundColor: pressed || hovered ? c.surface2 : c.surface0,
            borderWidth: 1,
            borderColor: c.borderSubtle,
          })}
        >
          <Icon icon={ArrowLeft} size={16} color={c.text1} />
          <Text size="sm" weight="medium">
            Back to queue
          </Text>
        </Pressable>
      )}

      {/* Subject overview card */}
      <View
        style={{
          backgroundColor: c.surface0,
          borderWidth: 1,
          borderColor: c.borderSubtle,
          borderRadius: borderRadius.md,
          padding: spacing[4],
          gap: spacing[3],
        }}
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
            {subject.isLive ? (
              <LiveBadge count={subject.viewerCount} />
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
                    {subjectKindLabel(subject.kind)}
                  </Text>
                </View>
              </Badge>
            )}
            <Badge variant={status.variant}>{status.label}</Badge>
          </View>

          <View
            style={{
              flexDirection: "row",
              alignItems: "center",
              gap: spacing[3],
            }}
          >
            <Text
              size="xs"
              color="muted"
              style={tabularNums}
            >{`Priority ${subject.priorityScore}`}</Text>
            <Text size="xs" color="muted" style={tabularNums}>
              {`${subject.reportCount} ${subject.reportCount === 1 ? "report" : "reports"}`}
            </Text>
            <Text size="xs" color="muted" style={tabularNums}>
              {`${subject.strikeCount} ${subject.strikeCount === 1 ? "strike" : "strikes"}`}
            </Text>
          </View>
        </View>

        <View style={{ gap: spacing[1] }}>
          <Text
            testID="moderation-selected-handle"
            style={{
              fontSize: typeScale.md.fontSize,
              lineHeight: typeScale.md.lineHeight,
              fontFamily: fontFamilies.semiBold,
              fontWeight: fontWeights.semibold,
              color: c.text1,
            }}
          >
            {`@${subject.handle}`}
          </Text>
          <Text
            numberOfLines={1}
            style={{
              fontFamily: typography.mono.sm.fontFamily,
              fontSize: typeScale.xs.fontSize,
              lineHeight: typeScale.xs.lineHeight,
              color: c.text3,
            }}
          >
            {subject.uri}
          </Text>
        </View>

        <View
          style={{
            backgroundColor: c.surface1,
            borderWidth: 1,
            borderColor: c.borderSubtle,
            borderRadius: borderRadius.md,
            padding: spacing[3],
            gap: spacing[1],
          }}
        >
          <Text size="sm" weight="medium">
            {subject.title}
          </Text>
          {subject.excerpt ? (
            <Text size="xs" color="muted">
              {subject.excerpt}
            </Text>
          ) : null}
        </View>

        <View
          style={{
            flexDirection: "row",
            flexWrap: "wrap",
            alignItems: "center",
            gap: spacing[2],
          }}
        >
          {subject.reasons.map((reason) => (
            <Badge key={reason} variant="warning">
              {REPORT_REASON_LABELS[reason]}
            </Badge>
          ))}
          {subject.labels.length > 0 ? (
            subject.labels.map((label) => (
              <Badge key={label} variant="accent">
                {`label:${label}`}
              </Badge>
            ))
          ) : (
            <Text size="xs" color="muted">
              No active labels
            </Text>
          )}
          {subject.tags.map((tag) => (
            <Badge key={tag} variant="neutral">
              {`#${tag}`}
            </Badge>
          ))}
        </View>
      </View>

      {/* Take moderation action form */}
      <View
        style={{
          gap: spacing[3],
          borderTopWidth: 1,
          borderTopColor: c.borderSubtle,
          paddingTop: spacing[4],
        }}
      >
        <Pressable onPress={() => Keyboard.dismiss()}>
          <Text
            style={{
              fontSize: typeScale.base.fontSize,
              lineHeight: typeScale.base.lineHeight,
              fontFamily: fontFamilies.semiBold,
              fontWeight: fontWeights.semibold,
              color: c.text1,
            }}
          >
            Take moderation action
          </Text>
        </Pressable>

        <View
          style={{
            flexDirection: "row",
            flexWrap: "wrap",
            gap: spacing[2],
          }}
        >
          {availableActions.map((item) => {
            const active = selectedAction === item.key;
            const isDanger = item.key === "takedown" || item.key === "escalate";
            const activeColor = isDanger ? c.danger : c.primary;
            return (
              <Pressable
                key={item.key}
                testID={`moderation-action-${item.key}`}
                onPress={() => setSelectedAction(item.key)}
                style={({ pressed, hovered }: WebPressableState) => ({
                  flexDirection: "row",
                  alignItems: "center",
                  gap: spacing[2],
                  paddingHorizontal: spacing[3],
                  paddingVertical: spacing[2],
                  minHeight: touchTargets.minimum,
                  borderRadius: borderRadius.md,
                  borderWidth: 1,
                  borderColor: active
                    ? activeColor
                    : pressed || hovered
                      ? c.borderStrong
                      : c.border,
                  backgroundColor: active
                    ? hexToRgba(activeColor, 0.14)
                    : pressed || hovered
                      ? c.surface2
                      : c.surface0,
                })}
              >
                <Icon
                  icon={item.icon}
                  size={15}
                  color={active ? activeColor : c.text2}
                />
                <Text
                  size="sm"
                  weight={active ? "semibold" : "normal"}
                  style={{ color: active ? activeColor : c.text1 }}
                >
                  {item.label}
                </Text>
              </Pressable>
            );
          })}
        </View>

        {selectedAction === "label" && (
          <View style={{ gap: spacing[2] }}>
            <Text size="xs" color="muted">
              Select labels to apply on this subject:
            </Text>
            <View
              style={{
                flexDirection: "row",
                flexWrap: "wrap",
                gap: spacing[2],
              }}
            >
              {LABEL_DEFINITIONS.map((def) => {
                const on = selectedLabels.includes(def.id);
                return (
                  <Pressable
                    key={def.id}
                    testID={`moderation-label-${def.id}`}
                    onPress={() => toggleLabel(def.id)}
                    style={({ pressed, hovered }: WebPressableState) => ({
                      paddingHorizontal: spacing[3],
                      paddingVertical: spacing[2],
                      minHeight: touchTargets.minimum,
                      justifyContent: "center",
                      borderRadius: borderRadius.full,
                      borderWidth: 1,
                      borderColor: on ? c.primary : c.border,
                      backgroundColor: on
                        ? hexToRgba(c.primary, 0.16)
                        : pressed || hovered
                          ? c.surface2
                          : c.surface0,
                    })}
                  >
                    <Text
                      size="xs"
                      weight={on ? "semibold" : "normal"}
                      style={{ color: on ? c.primary : c.text2 }}
                    >
                      {def.name}
                    </Text>
                  </Pressable>
                );
              })}
            </View>
          </View>
        )}

        {(selectedAction === "takedown" || selectedAction === "mute") && (
          <View style={{ gap: spacing[2] }}>
            <Text size="xs" color="muted">
              Duration
            </Text>
            <View
              style={{
                flexDirection: "row",
                flexWrap: "wrap",
                gap: spacing[2],
              }}
            >
              {DURATION_OPTIONS.map((opt) => {
                const active = durationHours === opt.hours;
                return (
                  <Pressable
                    key={opt.label}
                    onPress={() => setDurationHours(opt.hours)}
                    style={({ pressed, hovered }: WebPressableState) => ({
                      paddingHorizontal: spacing[3],
                      paddingVertical: spacing[2],
                      minHeight: touchTargets.minimum,
                      justifyContent: "center",
                      borderRadius: borderRadius.md,
                      borderWidth: 1,
                      borderColor: active ? c.primary : c.border,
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
                      {opt.label}
                    </Text>
                  </Pressable>
                );
              })}
            </View>
          </View>
        )}

        <View style={{ gap: spacing[1] }}>
          <Text size="xs" color="muted">
            Reason / internal moderator note (optional)
          </Text>
          <Textarea
            testID="moderation-action-note"
            value={note}
            onChangeText={setNote}
            placeholder="Record policy context or handoff notes for the team…"
            numberOfLines={3}
            style={{ minHeight: 80 }}
          />
        </View>

        <View
          style={{
            flexDirection: "row",
            flexWrap: "wrap",
            justifyContent: "flex-end",
            gap: spacing[2],
          }}
        >
          <Button
            testID="moderation-action-submit"
            variant={selectedAction === "takedown" ? "danger" : "primary"}
            size="md"
            width="min"
            onPress={() => handleSubmit(false)}
          >
            {`Submit ${ACTION_LABELS[selectedAction]}`}
          </Button>
          {hasNext && (
            <Button
              testID="moderation-action-submit-next"
              variant="secondary"
              size="md"
              width="min"
              onPress={() => handleSubmit(true)}
            >
              Submit & Next
            </Button>
          )}
        </View>
      </View>

      {/* Subject moderation history timeline */}
      <View
        style={{
          gap: spacing[3],
          borderTopWidth: 1,
          borderTopColor: c.borderSubtle,
          paddingTop: spacing[4],
        }}
      >
        <View
          style={{
            flexDirection: "row",
            alignItems: "center",
            justifyContent: "space-between",
          }}
        >
          <Text
            style={{
              fontSize: typeScale.base.fontSize,
              lineHeight: typeScale.base.lineHeight,
              fontFamily: fontFamilies.semiBold,
              fontWeight: fontWeights.semibold,
              color: c.text1,
            }}
          >
            Subject history
          </Text>
          <Text size="xs" color="muted" style={tabularNums}>
            {`${events.length} ${events.length === 1 ? "event" : "events"}`}
          </Text>
        </View>

        {events.length === 0 ? (
          <Text size="sm" color="muted">
            No recorded events for this subject yet.
          </Text>
        ) : (
          <View style={{ gap: spacing[2] }}>
            {events.map((evt) => (
              <View
                key={evt.id}
                testID={`moderation-history-event-${evt.action}`}
                style={{
                  backgroundColor: c.surface0,
                  borderWidth: 1,
                  borderColor: c.borderSubtle,
                  borderRadius: borderRadius.md,
                  padding: spacing[3],
                  gap: spacing[1],
                }}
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
                      alignItems: "center",
                      gap: spacing[2],
                    }}
                  >
                    <Badge variant={eventBadgeVariant(evt.action)}>
                      {ACTION_LABELS[evt.action]}
                    </Badge>
                    {evt.reason ? (
                      <Badge variant="neutral">
                        {REPORT_REASON_LABELS[evt.reason]}
                      </Badge>
                    ) : null}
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
                  {`By @${evt.actorHandle}`}
                </Text>

                {evt.addedLabels?.length ? (
                  <Text size="xs" style={{ color: c.primary }}>
                    {`Added labels: ${evt.addedLabels.join(", ")}`}
                  </Text>
                ) : null}
                {evt.removedLabels?.length ? (
                  <Text size="xs" color="muted">
                    {`Removed labels: ${evt.removedLabels.join(", ")}`}
                  </Text>
                ) : null}
                {evt.comment ? <Text size="sm">{evt.comment}</Text> : null}
              </View>
            ))}
          </View>
        )}
      </View>
    </View>
  );
}
