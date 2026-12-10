export type ReviewState = "open" | "escalated" | "appealed" | "closed";

export type SubjectKind = "livestream" | "chat" | "vod" | "account";

export type ReportReason =
  "spam" | "violation" | "misleading" | "sexual" | "rude" | "other";

export type ModActionKind =
  | "acknowledge"
  | "label"
  | "escalate"
  | "mute"
  | "takedown"
  | "reverseTakedown"
  | "resolveAppeal"
  | "comment";

export interface ModerationSubject {
  id: string;
  kind: SubjectKind;
  uri: string;
  did: string;
  handle: string;
  displayName: string;
  title: string;
  excerpt?: string;
  isLive?: boolean;
  viewerCount?: number;
  reviewState: ReviewState;
  takendown: boolean;
  muted: boolean;
  appealed: boolean;
  priorityScore: number;
  reportCount: number;
  strikeCount: number;
  lastReportedAt: string;
  lastReviewedAt?: string;
  lastNote?: string;
  labels: string[];
  tags: string[];
  reasons: ReportReason[];
}

export interface ModerationEvent {
  id: string;
  subjectId: string;
  subjectHandle: string;
  subjectKind: SubjectKind;
  action: ModActionKind | "report" | "appeal";
  actorHandle: string;
  createdAt: string;
  reason?: ReportReason;
  comment?: string;
  addedLabels?: string[];
  removedLabels?: string[];
  durationHours?: number | null;
}

export interface LabelDefinition {
  id: string;
  name: string;
  description: string;
  severity: "inform" | "alert" | "takedown";
  defaultSetting: "none" | "warn" | "hide";
}

export interface ApplyActionInput {
  subjectId: string;
  action: ModActionKind;
  actorHandle: string;
  comment: string;
  labelsToAdd?: string[];
  labelsToRemove?: string[];
  durationHours?: number | null;
}

export const REPORT_REASON_LABELS: Record<ReportReason, string> = {
  spam: "Spam",
  violation: "Rule Violation",
  misleading: "Misleading Content",
  sexual: "Sexual Content",
  rude: "Harassment",
  other: "Other",
};

export const ACTION_LABELS: Record<
  ModActionKind | "report" | "appeal",
  string
> = {
  acknowledge: "Acknowledge",
  label: "Apply Labels",
  escalate: "Escalate",
  mute: "Mute",
  takedown: "Takedown",
  reverseTakedown: "Reverse Takedown",
  resolveAppeal: "Resolve Appeal",
  comment: "Internal Note",
  report: "Reported",
  appeal: "Appealed",
};

export const LABEL_DEFINITIONS: LabelDefinition[] = [
  {
    id: "nsfw",
    name: "Adult / NSFW",
    description: "Unlabeled sexual or explicit content on stream or VOD.",
    severity: "alert",
    defaultSetting: "warn",
  },
  {
    id: "graphic-media",
    name: "Graphic Media",
    description: "Violence, gore, or disturbing imagery requiring blur.",
    severity: "alert",
    defaultSetting: "hide",
  },
  {
    id: "spam",
    name: "Spam / Scam",
    description: "Phishing streams, crypto giveaways, or automated chat spam.",
    severity: "alert",
    defaultSetting: "hide",
  },
  {
    id: "harassment",
    name: "Harassment",
    description: "Targeted abuse, brigading, or hate speech in chat or stream.",
    severity: "takedown",
    defaultSetting: "hide",
  },
  {
    id: "impersonation",
    name: "Impersonation",
    description: "Misleading channel identity posing as another creator.",
    severity: "inform",
    defaultSetting: "warn",
  },
  {
    id: "copyright",
    name: "Copyright / DMCA",
    description: "Unlicensed rebroadcast of live events or protected media.",
    severity: "takedown",
    defaultSetting: "hide",
  },
];

export const INITIAL_SUBJECTS: ModerationSubject[] = [
  {
    id: "subj-1",
    kind: "livestream",
    uri: "at://did:plc:7x9k2m4p8q1w3e5r7t9y2u4i/place.stream.livestream/3lm7a8x2k9c2a",
    did: "did:plc:7x9k2m4p8q1w3e5r7t9y2u4i",
    handle: "airdrop-live-official.bsky.social",
    displayName: "Official Token Drop LIVE",
    title: "24/7 LIVE GIVEAWAY — SCAN QR CODE TO CLAIM NOW",
    excerpt:
      "Multiple viewers reported a looped deepfake stream directing users to a wallet drainer QR code.",
    isLive: true,
    viewerCount: 412,
    reviewState: "open",
    takendown: false,
    muted: false,
    appealed: false,
    priorityScore: 95,
    reportCount: 14,
    strikeCount: 1,
    lastReportedAt: "3m ago",
    labels: ["spam"],
    tags: ["phishing", "qr-scam"],
    reasons: ["spam", "misleading"],
  },
  {
    id: "subj-2",
    kind: "chat",
    uri: "at://did:plc:4f8g2h6j1k3l5z7x9c1v3b5n/place.stream.chat.message/3lm7b1p4r8d2e",
    did: "did:plc:4f8g2h6j1k3l5z7x9c1v3b5n",
    handle: "throwaway8842.bsky.social",
    displayName: "guest8842",
    title: "Chat message in @mira.stream.place",
    excerpt:
      "Repeatedly posting home address details and threats in live chat across 3 channels.",
    reviewState: "escalated",
    takendown: false,
    muted: false,
    appealed: false,
    priorityScore: 92,
    reportCount: 6,
    strikeCount: 2,
    lastReportedAt: "11m ago",
    lastReviewedAt: "8m ago",
    lastNote: "Escalated for possible account-wide takedown (doxxing).",
    labels: ["harassment"],
    tags: ["doxxing", "multi-channel"],
    reasons: ["rude", "violation"],
  },
  {
    id: "subj-3",
    kind: "vod",
    uri: "at://did:plc:9a2s4d6f8g1h3j5k7l9z2x4c/place.stream.video/3lm6z9m1w4q2b",
    did: "did:plc:9a2s4d6f8g1h3j5k7l9z2x4c",
    handle: "midnight-arcade.bsky.social",
    displayName: "Midnight Arcade",
    title: "Late Night Horror Marathon (Uncut)",
    excerpt:
      "Reported for unlabeled graphic violence starting around 01:14:20 without content warning.",
    reviewState: "open",
    takendown: false,
    muted: false,
    appealed: false,
    priorityScore: 68,
    reportCount: 3,
    strikeCount: 0,
    lastReportedAt: "24m ago",
    labels: [],
    tags: ["needs-timestamp-check"],
    reasons: ["sexual", "other"],
  },
  {
    id: "subj-4",
    kind: "account",
    uri: "did:plc:3q5w7e9r1t3y5u7i9o1p3a5s",
    did: "did:plc:3q5w7e9r1t3y5u7i9o1p3a5s",
    handle: "indie-radio-fm.bsky.social",
    displayName: "Indie Radio FM",
    title: "24/7 Creative Commons synth & chiptune radio",
    excerpt:
      "Creator submitted appeal with CC-BY license documentation for all tracks played on stream.",
    reviewState: "appealed",
    takendown: true,
    muted: false,
    appealed: true,
    priorityScore: 76,
    reportCount: 2,
    strikeCount: 1,
    lastReportedAt: "2h ago",
    lastReviewedAt: "5h ago",
    lastNote: "Taken down pending copyright verification; appeal received.",
    labels: ["copyright"],
    tags: ["appeal-has-docs"],
    reasons: ["violation"],
  },
  {
    id: "subj-5",
    kind: "livestream",
    uri: "at://did:plc:2z4x6c8v1b3n5m7a9s2d4f6g/place.stream.livestream/3lm7c2v5n8m1q",
    did: "did:plc:2z4x6c8v1b3n5m7a9s2d4f6g",
    handle: "streamplace-support.bsky.social",
    displayName: "Streamplace Official Help",
    title: "Account Verification Helpdesk",
    excerpt:
      "Using Streamplace branding and asking viewers for app passwords in chat.",
    isLive: true,
    viewerCount: 27,
    reviewState: "open",
    takendown: false,
    muted: false,
    appealed: false,
    priorityScore: 88,
    reportCount: 5,
    strikeCount: 0,
    lastReportedAt: "37m ago",
    labels: ["impersonation"],
    tags: ["brand-impersonation"],
    reasons: ["misleading", "spam"],
  },
  {
    id: "subj-6",
    kind: "account",
    uri: "did:plc:6y8u1i3o5p7a9s2d4f6g8h1j",
    did: "did:plc:6y8u1i3o5p7a9s2d4f6g8h1j",
    handle: "pixelcraft-studio.bsky.social",
    displayName: "Pixelcraft Studio",
    title: "Daily blender & shader coding streams",
    excerpt:
      "False-positive spam reports from rival raid; verified benign channel activity.",
    reviewState: "closed",
    takendown: false,
    muted: false,
    appealed: false,
    priorityScore: 15,
    reportCount: 4,
    strikeCount: 0,
    lastReportedAt: "4h ago",
    lastReviewedAt: "3h ago",
    lastNote: "Reviewed VOD and chat logs — no policy violation found.",
    labels: [],
    tags: ["false-positive"],
    reasons: ["spam"],
  },
  {
    id: "subj-7",
    kind: "vod",
    uri: "at://did:plc:8h1j3k5l7z9x2c4v6b8n1m3q/place.stream.video/3lm5k4j2h8g6f",
    did: "did:plc:8h1j3k5l7z9x2c4v6b8n1m3q",
    handle: "mirror-sports-hd.bsky.social",
    displayName: "Sports Mirror HD",
    title: "Championship Finals Full Replay 1080p",
    excerpt:
      "Confirmed unauthorized rebroadcast; takedown issued following rights holder notice.",
    reviewState: "closed",
    takendown: true,
    muted: false,
    appealed: false,
    priorityScore: 40,
    reportCount: 9,
    strikeCount: 3,
    lastReportedAt: "6h ago",
    lastReviewedAt: "5h ago",
    lastNote: "Permanent takedown applied for repeat copyright infringement.",
    labels: ["copyright"],
    tags: ["dmca", "repeat-offender"],
    reasons: ["violation"],
  },
];

export const INITIAL_EVENTS: ModerationEvent[] = [
  {
    id: "evt-101",
    subjectId: "subj-1",
    subjectHandle: "airdrop-live-official.bsky.social",
    subjectKind: "livestream",
    action: "report",
    actorHandle: "viewer-419.bsky.social",
    createdAt: "3m ago",
    reason: "spam",
    comment: "Fake giveaway QR code linking to a phishing wallet page.",
  },
  {
    id: "evt-102",
    subjectId: "subj-2",
    subjectHandle: "throwaway8842.bsky.social",
    subjectKind: "chat",
    action: "escalate",
    actorHandle: "mod-oncall.stream.place",
    createdAt: "8m ago",
    comment: "Escalated for possible account-wide takedown (doxxing).",
  },
  {
    id: "evt-103",
    subjectId: "subj-2",
    subjectHandle: "throwaway8842.bsky.social",
    subjectKind: "chat",
    action: "report",
    actorHandle: "mira.stream.place",
    createdAt: "11m ago",
    reason: "rude",
    comment: "User is spamming personal info in chat after channel ban.",
  },
  {
    id: "evt-104",
    subjectId: "subj-3",
    subjectHandle: "midnight-arcade.bsky.social",
    subjectKind: "vod",
    action: "report",
    actorHandle: "kai.bsky.social",
    createdAt: "24m ago",
    reason: "sexual",
    comment: "Graphic scenes at 1:14:20 have no content warning label.",
  },
  {
    id: "evt-105",
    subjectId: "subj-5",
    subjectHandle: "streamplace-support.bsky.social",
    subjectKind: "livestream",
    action: "label",
    actorHandle: "mod-triage.stream.place",
    createdAt: "35m ago",
    addedLabels: ["impersonation"],
    comment: "Flagged impersonation while reviewing active stream.",
  },
  {
    id: "evt-106",
    subjectId: "subj-4",
    subjectHandle: "indie-radio-fm.bsky.social",
    subjectKind: "account",
    action: "appeal",
    actorHandle: "indie-radio-fm.bsky.social",
    createdAt: "2h ago",
    comment:
      "All tracks are CC-BY 4.0 from Free Music Archive. Attached tracklist.",
  },
  {
    id: "evt-107",
    subjectId: "subj-6",
    subjectHandle: "pixelcraft-studio.bsky.social",
    subjectKind: "account",
    action: "acknowledge",
    actorHandle: "mod-oncall.stream.place",
    createdAt: "3h ago",
    comment: "Reviewed VOD and chat logs — no policy violation found.",
  },
  {
    id: "evt-108",
    subjectId: "subj-4",
    subjectHandle: "indie-radio-fm.bsky.social",
    subjectKind: "account",
    action: "takedown",
    actorHandle: "mod-triage.stream.place",
    createdAt: "5h ago",
    durationHours: 72,
    comment: "Taken down pending copyright verification.",
  },
  {
    id: "evt-109",
    subjectId: "subj-7",
    subjectHandle: "mirror-sports-hd.bsky.social",
    subjectKind: "vod",
    action: "takedown",
    actorHandle: "mod-oncall.stream.place",
    createdAt: "5h ago",
    durationHours: null,
    comment: "Permanent takedown applied for repeat copyright infringement.",
  },
];

export function applyMockModerationAction(
  subjects: ModerationSubject[],
  events: ModerationEvent[],
  input: ApplyActionInput,
): { subjects: ModerationSubject[]; events: ModerationEvent[] } {
  const target = subjects.find((s) => s.id === input.subjectId);
  if (!target) return { subjects, events };

  const trimmedNote = input.comment.trim();
  const nextEvent: ModerationEvent = {
    id: `evt-${Date.now()}-${events.length}`,
    subjectId: target.id,
    subjectHandle: target.handle,
    subjectKind: target.kind,
    action: input.action,
    actorHandle: input.actorHandle,
    createdAt: "just now",
    comment: trimmedNote || undefined,
    addedLabels: input.labelsToAdd?.length ? input.labelsToAdd : undefined,
    removedLabels: input.labelsToRemove?.length
      ? input.labelsToRemove
      : undefined,
    durationHours: input.durationHours,
  };

  const nextSubjects = subjects.map((s) => {
    if (s.id !== input.subjectId) return s;

    let labels = [...s.labels];
    if (input.labelsToAdd?.length) {
      for (const l of input.labelsToAdd) {
        if (!labels.includes(l)) labels.push(l);
      }
    }
    if (input.labelsToRemove?.length) {
      labels = labels.filter((l) => !input.labelsToRemove?.includes(l));
    }

    const updated: ModerationSubject = {
      ...s,
      labels,
      lastReviewedAt: "just now",
      lastNote: trimmedNote || s.lastNote,
    };

    switch (input.action) {
      case "acknowledge":
        updated.reviewState = "closed";
        updated.appealed = false;
        break;
      case "label":
        updated.reviewState = "closed";
        updated.appealed = false;
        break;
      case "escalate":
        updated.reviewState = "escalated";
        break;
      case "mute":
        updated.muted = true;
        updated.reviewState = "closed";
        updated.appealed = false;
        break;
      case "takedown":
        updated.takendown = true;
        updated.isLive = false;
        updated.reviewState = "closed";
        updated.appealed = false;
        updated.strikeCount = s.strikeCount + 1;
        break;
      case "reverseTakedown":
        updated.takendown = false;
        updated.appealed = false;
        updated.reviewState = "closed";
        break;
      case "resolveAppeal":
        updated.appealed = false;
        updated.reviewState = "closed";
        break;
      case "comment":
        // Internal comments preserve the current queue state.
        break;
    }

    return updated;
  });

  return {
    subjects: nextSubjects,
    events: [nextEvent, ...events],
  };
}
