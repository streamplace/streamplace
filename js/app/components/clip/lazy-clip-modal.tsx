import { usePlayerStore } from "@streamplace/components";
import { useEffect, useState } from "react";

let clipModalPromise: Promise<typeof import("./clip-modal")> | null = null;

export function LazyClipModal() {
  const open = usePlayerStore((x) => x.clipModalOpen);
  const [ModalComp, setModalComp] = useState<
    (typeof import("./clip-modal"))["ClipModal"] | null
  >(null);

  useEffect(() => {
    if (!open || ModalComp) return;
    if (!clipModalPromise) {
      clipModalPromise = import("./clip-modal");
    }
    clipModalPromise
      .then((mod) => {
        setModalComp(() => mod.ClipModal);
      })
      .catch((err) => {
        console.error("Failed to load ClipModal", err);
      });
  }, [open, ModalComp]);

  if (!ModalComp) return null;
  return <ModalComp />;
}
