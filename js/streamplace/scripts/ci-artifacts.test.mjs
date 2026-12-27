import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { artifactRkey, selectRecordsToPrune } from "./ci-artifacts.mjs";

describe("ci-artifacts", () => {
  it("builds safe rkeys and rejects unsafe ones", () => {
    assert.equal(
      artifactRkey("v0.13.13", "linux-amd64"),
      "v0.13.13.linux-amd64",
    );
    assert.throws(() => artifactRkey("../bad", "linux-amd64"));
  });

  it("keeps recent versions and prunes expired older records", () => {
    const now = Date.parse("2026-12-27T00:00:00.000Z");
    const day = 86400 * 1000;
    const mk = (ver, ageDays) => ({
      uri: `at://did:plc:ci/place.stream.ci.artifact/${ver}.linux-amd64`,
      value: {
        version: ver,
        createdAt: new Date(now - ageDays * day).toISOString(),
      },
    });
    const records = [
      mk("v0.13.12", 1),
      mk("v0.13.11", 5),
      mk("v0.13.10", 20),
      mk("v0.13.9", 30),
    ];
    const pruned = selectRecordsToPrune(records, {
      maxAgeDays: 14,
      keepVersions: 2,
      nowMs: now,
    });
    assert.deepEqual(
      pruned.map((r) => r.value.version),
      ["v0.13.10", "v0.13.9"],
    );
  });
});
