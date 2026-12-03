import { type RefObject } from "react";

// Native platforms have no right-click context menu; web lives in player-context-menu.tsx.
export function PlayerContextMenu(_props: { containerRef: RefObject<any> }) {
  return null;
}
