import { ChatSidebar } from "@/components/stream/chat-sidebar";
import {
  activityLabel,
  CopyButton,
  StreamInfo,
} from "@/components/stream/stream-info";
import { StreamNotificationProvider } from "@/components/stream/stream-notification-provider";
import { StreamNotifications } from "@/components/stream/stream-notifications";
import { VideoSection } from "@/components/stream/video-section";
import { Button, buttonVariants } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { useFullscreen } from "@/contexts/fullscreen-context";
import useAvatars from "@/hooks/use-avatars";
import { useLivenessState } from "@/hooks/use-liveness-state";
import { useLivestreamStore } from "@/hooks/use-livestream-store";
import { useStreamAvatar } from "@/hooks/use-stream-avatar";
import { useStreamplaceUrl } from "@/lib/store/hooks";
import type { LivestreamStore } from "@streamplace/core";
import {
  formatHandle,
  formatHandleWithAt,
  useActorLookup,
} from "@streamplace/core";
import {
  createFileRoute,
  Link,
  notFound,
  useNavigate,
} from "@tanstack/react-router";
import {
  ExternalLink,
  House,
  Info,
  MessageCircle,
  Search,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useStore } from "zustand";
import { useShallow } from "zustand/react/shallow";
import {
  chatOpenAfterLivenessChange,
  chatPreferenceKey,
  shouldOpenChat,
} from "../../components/stream/chat-preference";
import { StreamAvatar } from "../../components/stream/stream-avatar";

export const Route = createFileRoute("/$user/")({
  beforeLoad: ({ params }) => {
    if (!/[.:]/.test(params.user)) throw notFound();
  },
  component: StreamPage,
});

function StreamPage() {
  const { t } = useTranslation("common");
  const { user } = Route.useParams();
  const nodeUrl = useStreamplaceUrl();
  const actor = useActorLookup(user, nodeUrl);
  const actorFound = actor.status === "found";
  const { store, ready } = useLivestreamStore(user, actorFound);

  if (actor.status === "not-found") {
    return (
      <CreatorState
        title={t("creator-not-found-title")}
        description={t("creator-not-found-description", {
          handle: user.startsWith("did:") ? user : `@${user}`,
        })}
      >
        <Link
          to="/search"
          search={{ q: undefined }}
          className={buttonVariants({ variant: "default", size: "lg" })}
        >
          <Search />
          {t("search-for-streamers")}
        </Link>
        <Link
          to="/"
          className={buttonVariants({ variant: "outline", size: "lg" })}
        >
          <House />
          {t("nav-home")}
        </Link>
      </CreatorState>
    );
  }

  if (actor.status === "error") {
    return (
      <CreatorState
        title={t("creator-lookup-failed-title")}
        description={t("creator-lookup-failed-description")}
      >
        <Button size="lg" onClick={actor.retry}>
          {t("try-again")}
        </Button>
        <Link
          to="/"
          className={buttonVariants({ variant: "outline", size: "lg" })}
        >
          {t("nav-home")}
        </Link>
      </CreatorState>
    );
  }

  if (actor.status === "loading" || !ready || !store) {
    return (
      <div className="mx-auto max-w-6xl px-6 py-12">
        <div className="animate-pulse">
          <div className="mb-4 h-8 w-48 rounded bg-(--color-bg-elevated)" />
          <div className="aspect-video rounded bg-(--color-bg-elevated)" />
        </div>
      </div>
    );
  }

  return (
    <StreamNotifications store={store}>
      <StreamBody store={store} user={user} />
    </StreamNotifications>
  );
}

function CreatorState({
  title,
  description,
  children,
}: {
  title: string;
  description: string;
  children: React.ReactNode;
}) {
  return (
    <section
      aria-labelledby="creator-state-title"
      className="flex min-h-[calc(100svh-3rem)] items-center justify-center px-6 py-12"
    >
      <div className="max-w-md text-center">
        <h2
          id="creator-state-title"
          className="font-display text-2xl font-semibold text-(--color-fg)"
        >
          {title}
        </h2>
        <p className="mt-2 text-(--color-fg-muted)">{description}</p>
        <div className="mt-6 flex flex-wrap justify-center gap-2">
          {children}
        </div>
      </div>
    </section>
  );
}

function StreamBody({ store, user }: { store: LivestreamStore; user: string }) {
  const navigate = useNavigate();
  const liveness = useLivenessState(store);
  const avatar = useStreamAvatar(store);
  const activeTeleport = useStore(store, (s) => s.activeTeleport);
  const livestreamDid = useStore(store, (s) => s.livestream?.author.did);
  const teleportDids = useMemo(
    () => (activeTeleport ? [activeTeleport.streamer] : []),
    [activeTeleport?.streamer],
  );
  const teleportProfiles = useAvatars(teleportDids);
  const { theatre, fullscreen } = useFullscreen();

  useEffect(() => {
    if (!activeTeleport || activeTeleport.streamer === livestreamDid) return;
    const targetDid = activeTeleport.streamer;
    const startsAt = new Date(activeTeleport.startsAt).getTime();
    if (!Number.isFinite(startsAt)) return;
    const timer = setTimeout(
      () => {
        const target = formatHandle({
          did: targetDid,
          handle: teleportProfiles[targetDid]?.handle,
        });
        void navigate({ to: "/$user", params: { user: target } });
      },
      Math.max(0, startsAt - Date.now()),
    );
    return () => clearTimeout(timer);
  }, [activeTeleport, livestreamDid, navigate, teleportProfiles]);
  // Offline streams default to a closed chat; the chat has nothing
  // to show, and the shorter offline player should take the page
  // width. Live streams honor the user's saved preference.
  const isOffline = liveness === "offline" || liveness === "never-live";
  const preferredChatOpen = useRef(true);
  const [chatOpen, setChatOpen] = useState(() => {
    if (typeof window === "undefined") {
      preferredChatOpen.current = true;
      return !isOffline;
    }
    const isWide = window.matchMedia("(min-aspect-ratio: 1/1)").matches;
    let savedPreference: string | null = null;
    try {
      const preferenceKey = chatPreferenceKey(isWide);
      if (preferenceKey) {
        savedPreference = localStorage.getItem(preferenceKey);
      }
    } catch {
      // Storage can be unavailable in private browsing or embedded contexts.
    }
    preferredChatOpen.current = savedPreference !== "false";
    return shouldOpenChat(isOffline, savedPreference);
  });
  const wasOffline = useRef(isOffline);
  const userChangedChat = useRef(false);

  const toggleChat = useCallback(() => {
    userChangedChat.current = true;
    setChatOpen((prev) => {
      const next = !prev;
      preferredChatOpen.current = next;
      try {
        const isWide = window.matchMedia("(min-aspect-ratio: 1/1)").matches;
        const preferenceKey = chatPreferenceKey(isWide);
        if (preferenceKey) {
          localStorage.setItem(preferenceKey, String(next));
        }
      } catch {
        // The current view can still update when storage is unavailable.
      }
      return next;
    });
  }, []);

  // Auto-close when a live stream goes offline. When it becomes live again,
  // restore the intended state unless the viewer explicitly changed chat
  // during this visit. This covers false-offline startup results in any
  // orientation while preserving desktop preferences.
  useEffect(() => {
    const nextChatOpen = chatOpenAfterLivenessChange({
      isOffline,
      wasOffline: wasOffline.current,
      userChangedChat: userChangedChat.current,
      preferredChatOpen: preferredChatOpen.current,
      currentChatOpen: chatOpen,
    });
    if (nextChatOpen !== chatOpen) {
      setChatOpen(nextChatOpen);
    }
    wasOffline.current = isOffline;
  }, [isOffline, chatOpen]);

  return (
    <div className="flex h-full flex-col">
      <div className="wide:h-full relative flex min-h-0 flex-1 flex-col">
        <div
          className={`wide:overflow-y-auto z-0 flex min-h-0 min-w-0 flex-1 flex-col transition-[margin] duration-300 ease-in-out ${chatOpen ? "wide:mr-90" : ""}`}
        >
          <VideoSection
            store={store}
            user={user}
            liveness={liveness}
            overlay={
              (!chatOpen || fullscreen) && (
                <StreamNotificationProvider
                  filter="important"
                  position="top-right"
                />
              )
            }
          />

          {!theatre && (
            <div className="wide:block hidden">
              <StreamInfo
                store={store}
                user={user}
                liveness={liveness}
                chatOpen={chatOpen}
                onToggleChat={toggleChat}
                avatar={avatar}
              />
            </div>
          )}

          {/* Stacked layout details */}
          <div className="wide:hidden flex min-h-0 flex-1 flex-col">
            <MobileStreamBar
              store={store}
              user={user}
              chatOpen={chatOpen}
              onToggleChat={toggleChat}
              avatar={avatar}
            />

            {!chatOpen && !isOffline && (
              <MobileStreamDetails store={store} user={user} avatar={avatar} />
            )}

            <div
              className={`min-h-0 flex-1 flex-col border-t ${chatOpen ? "flex" : "hidden"}`}
            >
              <ChatSidebar store={store} avatar={avatar} />
            </div>
          </div>
        </div>

        {/* Sidebar layout chat */}
        <div
          className={`wide:flex fixed right-0 bottom-0 z-20 hidden w-90 flex-col overflow-hidden transition-all duration-300 ease-in-out ${
            chatOpen ? "translate-x-0" : "translate-x-full"
          } ${theatre ? "top-0" : "top-12"}`}
        >
          <ChatSidebar store={store} onClose={toggleChat} avatar={avatar} />
        </div>
      </div>
    </div>
  );
}

function MobileStreamBar({
  store,
  user,
  chatOpen,
  onToggleChat,
  avatar,
}: {
  store: LivestreamStore;
  user: string;
  chatOpen: boolean;
  onToggleChat: () => void;
  avatar?: string;
}) {
  const { t } = useTranslation("common");
  const state = useStore(
    store,
    useShallow((s) => ({
      livestream: s.livestream,
      viewers: s.viewers,
    })),
  );

  const author = state.livestream?.author;
  const record = state.livestream?.record;
  const title = record?.title || user;
  const authorLabel =
    author?.displayName || (author ? formatHandle(author) : user);
  const node = useStreamplaceUrl();

  return (
    <div className="flex items-center gap-2 border-b border-(--color-border) bg-(--color-bg) px-3 py-2.5">
      <StreamAvatar
        avatar={avatar ?? author?.avatar}
        label={authorLabel}
        className="h-8 w-8 text-xs"
      />

      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-2">
          <div className="truncate text-sm font-semibold">{title}</div>
          {state.viewers != null && (
            <span className="flex shrink-0 items-center gap-1 text-[11px] font-medium text-(--color-fg-muted)">
              <span className="h-1.5 w-1.5 rounded-full bg-(--color-accent)" />
              {t("watching-count", { count: state.viewers })}
            </span>
          )}
        </div>
        <div className="truncate text-xs text-(--color-fg-muted)">
          {author
            ? formatHandleWithAt(author)
            : user.startsWith("did:")
              ? user
              : `@${user}`}
        </div>
      </div>

      {chatOpen && (
        <Sheet>
          <SheetTrigger
            render={
              <button
                type="button"
                className="flex size-11 items-center justify-center rounded-lg text-(--color-fg-muted) transition-colors hover:bg-(--color-bg-overlay) hover:text-(--color-fg)"
                aria-label={t("stream-info")}
                title={t("stream-info")}
              >
                <Info className="h-4 w-4" />
              </button>
            }
          />
          <SheetContent side="bottom" className="rounded-t-xl">
            <SheetHeader>
              <SheetTitle>{title}</SheetTitle>
            </SheetHeader>
            <div className="px-4 pb-6">
              <MobileStreamDetailsContent
                store={store}
                user={user}
                avatar={avatar}
              />
            </div>
          </SheetContent>
        </Sheet>
      )}

      <CopyButton
        user={author ? formatHandle(author) : user}
        nodeBaseURL={node}
        variant="ghost"
        size="icon-touch"
        className="text-(--color-fg-muted) hover:bg-(--color-bg-overlay) hover:text-(--color-fg)"
      />

      <button
        type="button"
        onClick={onToggleChat}
        className="flex size-11 items-center justify-center rounded-lg text-(--color-fg-muted) transition-colors hover:bg-(--color-bg-overlay) hover:text-(--color-fg)"
        aria-label={chatOpen ? t("chat-close") : t("chat-open")}
        title={chatOpen ? t("chat-close") : t("chat-open")}
      >
        {chatOpen ? (
          <X className="h-4 w-4" />
        ) : (
          <MessageCircle className="h-4 w-4" />
        )}
      </button>
    </div>
  );
}

function MobileStreamDetails({
  store,
  user,
  avatar,
}: {
  store: LivestreamStore;
  user: string;
  avatar?: string;
}) {
  const { t } = useTranslation("common");

  return (
    <section className="min-h-0 flex-1 overflow-y-auto bg-(--color-bg) px-4 py-5">
      <div className="mx-auto w-full max-w-xl">
        <h2 className="font-display mb-4 text-lg font-semibold text-(--color-fg)">
          {t("stream-details")}
        </h2>
        <MobileStreamDetailsContent store={store} user={user} avatar={avatar} />
      </div>
    </section>
  );
}

function MobileStreamDetailsContent({
  store,
  user,
  avatar,
}: {
  store: LivestreamStore;
  user: string;
  avatar?: string;
}) {
  const { t } = useTranslation("common");
  const state = useStore(
    store,
    useShallow((s) => ({
      livestream: s.livestream,
    })),
  );

  const author = state.livestream?.author;
  const record = state.livestream?.record;
  const authorLabel =
    author?.displayName || (author ? formatHandle(author) : user);
  const activity = activityLabel(record?.activity, t);
  const tags = record?.tags ?? [];
  const description = (
    record as { description?: string } | undefined
  )?.description?.trim();

  return (
    <div className="space-y-5">
      {(activity || tags.length > 0) && (
        <div className="flex flex-wrap items-center gap-1.5">
          {activity && (
            <span className="rounded-full border border-(--color-border) bg-(--color-bg-elevated) px-2 py-0.5 text-xs font-medium text-(--color-fg-muted)">
              {activity}
            </span>
          )}
          {tags.map((tag) => (
            <span
              key={tag}
              className="rounded-full border border-(--color-border) bg-(--color-bg-elevated) px-2 py-0.5 text-xs text-(--color-fg-subtle)"
            >
              {tag.startsWith("lang:") ? tag.slice(5).toUpperCase() : tag}
            </span>
          ))}
        </div>
      )}

      {description && (
        <p className="text-sm leading-relaxed whitespace-pre-wrap text-(--color-fg)">
          {description}
        </p>
      )}

      <div className="flex items-center gap-3 border-t border-(--color-border) pt-4">
        <StreamAvatar
          avatar={avatar ?? author?.avatar}
          label={authorLabel}
          className="h-11 w-11"
        />
        <div className="min-w-0 flex-1">
          <div className="truncate font-medium text-(--color-fg)">
            {authorLabel}
          </div>
          {author && (
            <div className="truncate text-sm text-(--color-fg-muted)">
              {formatHandleWithAt(author)}
            </div>
          )}
        </div>
        {author && (
          <a
            href={`https://bsky.app/profile/${formatHandle(author)}`}
            target="_blank"
            rel="noopener noreferrer"
            className="flex size-11 items-center justify-center rounded-lg text-(--color-fg-muted) transition-colors hover:bg-(--color-bg-overlay) hover:text-(--color-fg)"
            aria-label={t("view-profile")}
            title={t("view-profile")}
          >
            <ExternalLink className="h-4 w-4" />
          </a>
        )}
      </div>

      <a
        href={`/chat-popout/${encodeURIComponent(author ? formatHandle(author) : user)}`}
        target="_blank"
        rel="noopener noreferrer"
        className="inline-flex min-h-11 items-center gap-2 rounded-lg px-3 text-sm font-medium text-(--color-fg-muted) transition-colors hover:bg-(--color-bg-overlay) hover:text-(--color-fg)"
      >
        <ExternalLink className="h-4 w-4" />
        {t("chat-pop-out")}
      </a>
    </div>
  );
}
