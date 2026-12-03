import {
  Button,
  Text,
  useIsAdmin,
  usePDSAgent,
  useToast,
  useTranslation,
} from "@streamplace/components";
import { useEffect, useState } from "react";
import { place } from "streamplace";

// Admin-only offer to syndicate an account this node is not syncing.
export function SyndicateButton({ did }: { did: string }) {
  const repo = did as `did:${string}:${string}`;
  const { t } = useTranslation("common");
  const isAdmin = useIsAdmin();
  const agent = usePDSAgent();
  const toast = useToast();
  const [state, setState] = useState<
    "syncing" | "available" | "submitting" | "syndicated" | null
  >(null);

  useEffect(() => {
    setState(null);
    if (!isAdmin || !agent) return;
    let mounted = true;
    agent.client
      .call(place.stream.broadcast.getSyndication, { repo })
      .then((res) => {
        if (mounted) setState(res.syncing ? "syncing" : "available");
      })
      .catch((err) => console.error("failed to get syndication state", err));
    return () => {
      mounted = false;
    };
  }, [isAdmin, agent, repo]);

  if (!isAdmin || !agent) return null;

  if (state === "syndicated") {
    return (
      <Text color="muted" testID="syndicate-status">
        {t("syndicate-status")}
      </Text>
    );
  }
  if (state !== "available" && state !== "submitting") return null;

  const syndicate = async () => {
    setState("submitting");
    try {
      await agent.client.call(place.stream.broadcast.syndicate, { repo });
      setState("syndicated");
    } catch (e: any) {
      setState("available");
      toast.show(t("syndicate-failed"), e?.message, { variant: "error" });
    }
  };

  return (
    <Button
      size="sm"
      variant="secondary"
      width="min"
      testID="syndicate-button"
      loading={state === "submitting"}
      onPress={syndicate}
    >
      {t("syndicate")}
    </Button>
  );
}
