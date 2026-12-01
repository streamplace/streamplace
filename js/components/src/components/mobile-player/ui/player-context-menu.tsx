import { formatHandle, formatTimeParam } from "@streamplace/core";
import { Clock, Code, Link2 } from "lucide-react-native";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { Pressable, View } from "react-native";
import { useAuthor } from "../../../hooks/useAuthor";
import {
  borderRadius,
  shadows,
  spacing,
  tabularNums,
} from "../../../lib/theme/tokens";
import { type PlayerMode, usePlayerStore } from "../../../player-store";
import { useUrl } from "../../../streamplace-store";
import { Text, toast, useTheme } from "../../ui";
import { formatTime } from "./format-time";

export type PlayerShareUrls = {
  url: string;
  urlAtTime: string | null;
  embedUrl: string;
  embedCode: string;
};

export function buildPlayerShareUrls({
  mode,
  src,
  baseUrl,
  handle,
  currentTime,
}: {
  mode: PlayerMode;
  src: string;
  baseUrl: string;
  handle?: string | null;
  currentTime?: number;
}): PlayerShareUrls | null {
  const origin = baseUrl.replace(/\/+$/, "");
  if (!origin || !src) return null;

  if (mode === "vod") {
    const match = /^at:\/\/([^/]+)\/place\.stream\.video\/([^/?#]+)$/.exec(src);
    if (!match) return null;
    const userSeg = handle || match[1];
    const rkey = match[2];
    const url = `${origin}/${userSeg}/video/${rkey}`;
    const embedUrl = `${origin}/embed/${userSeg}/video/${rkey}`;
    const t = formatTimeParam(currentTime ?? 0);
    return {
      url,
      urlAtTime: `${url}?t=${t}`,
      embedUrl,
      embedCode: `<iframe src="${embedUrl}" width="640" height="360" frameborder="0" allowfullscreen></iframe>`,
    };
  }

  const userSeg = handle || src;
  const url = `${origin}/${userSeg}`;
  const embedUrl = `${origin}/embed/${userSeg}`;
  return {
    url,
    urlAtTime: null,
    embedUrl,
    embedCode: `<iframe src="${embedUrl}" width="640" height="360" frameborder="0" allowfullscreen></iframe>`,
  };
}

type MenuState = {
  x: number;
  y: number;
  time: number;
};

type MenuAction = {
  key: string;
  label: string;
  detail?: string;
  icon: ReactNode;
  onPress: () => void;
};

function currentVideoTime(
  videoRef: ReturnType<typeof usePlayerStore> extends never ? never : any,
  fallback: number,
): number {
  if (
    videoRef &&
    typeof videoRef === "object" &&
    "current" in videoRef &&
    videoRef.current &&
    Number.isFinite(videoRef.current.currentTime)
  ) {
    return videoRef.current.currentTime;
  }
  return fallback;
}

export function PlayerContextMenu({
  containerRef,
}: {
  containerRef: RefObject<any>;
}) {
  const { theme } = useTheme();
  const mode = usePlayerStore((x) => x.mode);
  const src = usePlayerStore((x) => x.src);
  const playTime = usePlayerStore((x) => x.playTime);
  const videoRef = usePlayerStore((x) => x.videoRef);
  const ingesting = usePlayerStore((x) => x.ingestConnectionState !== null);
  const author = useAuthor();
  const baseUrl = useUrl();

  const [menu, setMenu] = useState<MenuState | null>(null);
  const [coords, setCoords] = useState<{ left: number; top: number } | null>(
    null,
  );
  const menuRef = useRef<HTMLElement | null>(null);
  const itemRefs = useRef<(HTMLElement | null)[]>([]);

  const playTimeRef = useRef(playTime);
  playTimeRef.current = playTime;
  const videoRefLatest = useRef(videoRef);
  videoRefLatest.current = videoRef;

  const openAt = useCallback((clientX: number, clientY: number) => {
    const time = currentVideoTime(videoRefLatest.current, playTimeRef.current);
    setMenu({ x: clientX, y: clientY, time });
    setCoords({ left: clientX, top: clientY });
  }, []);

  useEffect(() => {
    const node = containerRef.current as HTMLElement | null;
    if (!node || typeof node.addEventListener !== "function" || ingesting) {
      return;
    }
    const onContextMenu = (e: MouseEvent) => {
      // Shift+right-click preserves the browser's native menu (e.g. Inspect).
      if (e.shiftKey) return;
      const target = e.target as HTMLElement | null;
      if (target?.closest?.("input, textarea, a")) return;
      e.preventDefault();
      openAt(e.clientX, e.clientY);
    };
    node.addEventListener("contextmenu", onContextMenu);
    return () => node.removeEventListener("contextmenu", onContextMenu);
  }, [containerRef, ingesting, openAt]);

  // Clamp the menu inside the viewport once rendered.
  useLayoutEffect(() => {
    if (!menu || !menuRef.current) return;
    const rect = menuRef.current.getBoundingClientRect();
    const pad = spacing[2];
    const maxLeft = Math.max(pad, window.innerWidth - rect.width - pad);
    const maxTop = Math.max(pad, window.innerHeight - rect.height - pad);
    const left = Math.max(pad, Math.min(maxLeft, menu.x));
    const top = Math.max(pad, Math.min(maxTop, menu.y));
    setCoords((prev) =>
      prev && prev.left === left && prev.top === top ? prev : { left, top },
    );
  }, [menu]);

  useEffect(() => {
    if (!menu) return;
    const close = () => setMenu(null);
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        close();
        return;
      }
      const nodes = itemRefs.current.filter(Boolean) as HTMLElement[];
      if (!nodes.length) return;
      const idx = nodes.indexOf(document.activeElement as HTMLElement);
      if (e.key === "ArrowDown") {
        e.preventDefault();
        nodes[(idx + 1) % nodes.length]?.focus();
      } else if (e.key === "ArrowUp") {
        e.preventDefault();
        nodes[(idx - 1 + nodes.length) % nodes.length]?.focus();
      } else if (e.key === "Home") {
        e.preventDefault();
        nodes[0]?.focus();
      } else if (e.key === "End") {
        e.preventDefault();
        nodes[nodes.length - 1]?.focus();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    window.addEventListener("resize", close);
    window.addEventListener("scroll", close, true);
    document.addEventListener("fullscreenchange", close);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("resize", close);
      window.removeEventListener("scroll", close, true);
      document.removeEventListener("fullscreenchange", close);
    };
  }, [menu]);

  const handle = author ? formatHandle(author) : null;
  const effectiveBaseUrl =
    baseUrl || (typeof window !== "undefined" ? window.location.origin : "");
  const share = menu
    ? buildPlayerShareUrls({
        mode,
        src,
        baseUrl: effectiveBaseUrl,
        handle,
        currentTime: menu.time,
      })
    : null;

  const copyText = useCallback(async (text: string, message: string) => {
    setMenu(null);
    try {
      await navigator.clipboard.writeText(text);
      toast.show(message, undefined, { variant: "success" });
    } catch {
      toast.show("Couldn't copy to clipboard", undefined, { variant: "error" });
    }
  }, []);

  if (!menu || !share || typeof document === "undefined") {
    return null;
  }

  const items: MenuAction[] = [
    {
      key: "copy-url",
      label: mode === "vod" ? "Copy video URL" : "Copy stream URL",
      icon: <Link2 size={spacing[4]} color={theme.colors.text2} />,
      onPress: () =>
        copyText(
          share.url,
          mode === "vod" ? "Video URL copied" : "Stream URL copied",
        ),
    },
    ...(share.urlAtTime
      ? [
          {
            key: "copy-url-at-time",
            label: "Copy video URL at current time",
            detail: formatTime(menu.time),
            icon: <Clock size={spacing[4]} color={theme.colors.text2} />,
            onPress: () =>
              copyText(
                share.urlAtTime!,
                `Video URL copied at ${formatTime(menu.time)}`,
              ),
          },
        ]
      : []),
    {
      key: "copy-embed",
      label: "Copy embed code",
      icon: <Code size={spacing[4]} color={theme.colors.text2} />,
      onPress: () => copyText(share.embedCode, "Embed code copied"),
    },
  ];

  // Portal into fullscreenElement when active so the menu stays above the video.
  const portalTarget =
    (document.fullscreenElement as HTMLElement | null) ?? document.body;

  const handleBackdropContextMenu = (e: any) => {
    if (e.shiftKey) {
      setMenu(null);
      return;
    }
    const node = containerRef.current as HTMLElement | null;
    const rect = node?.getBoundingClientRect?.();
    const inside =
      rect &&
      e.clientX >= rect.left &&
      e.clientX <= rect.right &&
      e.clientY >= rect.top &&
      e.clientY <= rect.bottom;
    if (inside) {
      e.preventDefault();
      openAt(e.clientX, e.clientY);
    } else {
      setMenu(null);
    }
  };

  return createPortal(
    <>
      <div
        data-testid="player-context-menu-backdrop"
        style={{
          position: "fixed",
          inset: 0,
          zIndex: 199999,
        }}
        onPointerDown={(e) => {
          if (e.button === 0) {
            e.stopPropagation();
            setMenu(null);
          }
        }}
        onContextMenu={handleBackdropContextMenu}
      />
      <View
        ref={menuRef as any}
        testID="player-context-menu"
        role="menu"
        accessibilityLabel="Player actions"
        style={[
          shadows.sm,
          {
            position: "fixed" as any,
            left: coords?.left ?? menu.x,
            top: coords?.top ?? menu.y,
            zIndex: 200000,
            minWidth: 260,
            padding: spacing[1],
            gap: spacing[1],
            backgroundColor: theme.colors.surface2,
            borderColor: theme.colors.border,
            borderWidth: 1,
            borderRadius: borderRadius.lg,
          },
        ]}
      >
        {items.map((item, idx) => (
          <ContextMenuItem
            key={item.key}
            item={item}
            setRef={(el) => {
              itemRefs.current[idx] = el;
            }}
          />
        ))}
      </View>
    </>,
    portalTarget,
  );
}

function ContextMenuItem({
  item,
  setRef,
}: {
  item: MenuAction;
  setRef: (el: HTMLElement | null) => void;
}) {
  const { theme } = useTheme();
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);

  return (
    <Pressable
      ref={setRef as any}
      testID={`player-context-menu-${item.key}`}
      role="menuitem"
      onPress={item.onPress}
      onHoverIn={() => setHovered(true)}
      onHoverOut={() => setHovered(false)}
      onFocus={() => setFocused(true)}
      onBlur={() => setFocused(false)}
      style={{
        flexDirection: "row",
        alignItems: "center",
        gap: spacing[3],
        paddingVertical: spacing[2],
        paddingHorizontal: spacing[3],
        borderRadius: borderRadius.md,
        backgroundColor: hovered ? theme.colors.surface3 : "transparent",
        ...(focused
          ? ({
              outlineStyle: "solid",
              outlineWidth: 2,
              outlineColor: theme.colors.focus,
              outlineOffset: 2,
            } as any)
          : {}),
      }}
    >
      <View style={{ width: spacing[4], alignItems: "center" }}>
        {item.icon}
      </View>
      <Text size="sm" weight="medium" style={{ flex: 1 }}>
        {item.label}
      </Text>
      {item.detail && (
        <Text size="xs" style={[tabularNums, { color: theme.colors.text3 }]}>
          {item.detail}
        </Text>
      )}
    </Pressable>
  );
}
