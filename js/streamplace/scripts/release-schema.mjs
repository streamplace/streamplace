import { fileURLToPath } from "node:url";
import { readLexiconDocs } from "./lexicon-docs.mjs";

export const DEFAULT_DID = "did:plc:rbvrr34edl5ddpuwcubjiost";
export const SCHEMA = "com.atproto.lexicon.schema";
export const SCHEMA_NAMESPACE = "place.stream.";
// Generated from the record lexicons by `make lexicons`, never hand-written.
const AUTH_FULL = "place.stream.authFull";
const SCHEMA_ROOT = fileURLToPath(
  new URL("../../../lexicons/place/stream", import.meta.url),
);
const SCHEMA_OVERLAY_ROOT = fileURLToPath(
  new URL("../../../pkg/spaces/lexicons", import.meta.url),
);

/** Published place.stream.* documents, with raw spaces overlays taking precedence. */
export function readSchemaDocs() {
  const byID = new Map(
    readLexiconDocs([SCHEMA_ROOT]).map((doc) => [doc.id, doc]),
  );
  for (const doc of readLexiconDocs([SCHEMA_OVERLAY_ROOT])) {
    byID.set(doc.id, doc);
  }
  const docs = [...byID.values()].sort((a, b) => a.id.localeCompare(b.id));
  for (const { id } of docs) {
    if (!id.startsWith(SCHEMA_NAMESPACE)) {
      throw new Error(`${id} is not a ${SCHEMA_NAMESPACE}* lexicon`);
    }
  }
  if (!docs.some(({ id }) => id === AUTH_FULL)) {
    throw new Error(
      `${AUTH_FULL} is missing from the checkout; run make lexicons`,
    );
  }
  return docs;
}
