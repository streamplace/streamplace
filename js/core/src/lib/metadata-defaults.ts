export type ClippingPolicy = "everyone" | "mods" | "off";

// Keep these defaults in step with pkg/constants/constants.go.
export const DEFAULT_CONTENT_METADATA = {
  contentWarnings: [] as readonly string[],
  contentRights: {},
  distributionPolicy: {
    allowEveryoneToDistribute: true,
    allowGenAiTraining: false,
    clippingPolicy: "everyone" as ClippingPolicy,
    dvrEnabled: false,
    dvrWindowSeconds: -1,
    deleteAfter: undefined as number | undefined,
  },
} as const;
export const ALL_BROADCASTERS = "*";
export const INDEFINITE_ARCHIVAL = -1;

export function allowsEveryoneToDistribute(broadcasters?: string[]): boolean {
  return broadcasters?.length
    ? broadcasters.includes(ALL_BROADCASTERS)
    : DEFAULT_CONTENT_METADATA.distributionPolicy.allowEveryoneToDistribute;
}
