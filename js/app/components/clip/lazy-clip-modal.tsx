import { usePlayerStore } from "@streamplace/components";
import { useEffect, useState } from "react";

let clipModalPromise: Promise<typeof import("./clip-modal")> | null = null;
let redactModalPromise: Promise<typeof import("./redact-modal")> | null = null;

export function LazyClipModal() {
  const clipOpen = usePlayerStore((x) => x.clipModalOpen);
  const redactOpen = usePlayerStore((x) => x.redactModalOpen);
  const [ClipComp, setClipComp] = useState<
    (typeof import("./clip-modal"))["ClipModal"] | null
  >(null);
  const [RedactComp, setRedactComp] = useState<
    (typeof import("./redact-modal"))["RedactModal"] | null
  >(null);

  useEffect(() => {
    if (!clipOpen || ClipComp) return;
    if (!clipModalPromise) {
      clipModalPromise = import("./clip-modal");
    }
    clipModalPromise
      .then((mod) => {
        setClipComp(() => mod.ClipModal);
      })
      .catch((err) => {
        console.error("Failed to load ClipModal", err);
      });
  }, [clipOpen, ClipComp]);

  useEffect(() => {
    if (!redactOpen || RedactComp) return;
    if (!redactModalPromise) {
      redactModalPromise = import("./redact-modal");
    }
    redactModalPromise
      .then((mod) => {
        setRedactComp(() => mod.RedactModal);
      })
      .catch((err) => {
        console.error("Failed to load RedactModal", err);
      });
  }, [redactOpen, RedactComp]);

  return (
    <>
      {ClipComp ? <ClipComp /> : null}
      {RedactComp ? <RedactComp /> : null}
    </>
  );
}
