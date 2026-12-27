import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  buildCheckRecord,
  buildKnotlessReleaseRecord,
  checkRkey,
  refHash,
  releaseRkey,
} from "./knotless-lib.mjs";

describe("knotless-lib", () => {
  it("matches live Knotless ref_hash on stream.place/streamplace", () => {
    assert.equal(refHash("refs/heads/next"), "hcozq27p3sqzawpuztl5jscdcv");
  });

  it("builds push and pull dev.knotless.check record keys", () => {
    const ownerDid = "did:plc:rbvrr34edl5ddpuwcubjiost";
    const repoKey = "3n5oeg3bdxmxc";
    const commit = "04fbea0813bb752d72295945b7261bed578cb248";
    const baseCommit = "1111111111111111111111111111111111111111";

    const pushKey = checkRkey({
      ownerDid,
      repoKey,
      refOrPull: "refs/heads/next",
      commit,
      workflow: "github-ci",
    });
    assert.equal(
      pushKey,
      `${refHash(ownerDid)}.${repoKey}.hcozq27p3sqzawpuztl5jscdcv.${commit}.github-ci`,
    );

    const pullUri = "at://did:plc:abc/dev.knotless.pull/3n5oeg3bdxmxd";
    const pullKey = checkRkey({
      ownerDid,
      repoKey,
      refOrPull: pullUri,
      commit,
      baseCommit,
      workflow: "github-ci",
    });
    assert.equal(
      pullKey,
      `${refHash(ownerDid)}.${repoKey}.${refHash(pullUri)}.${commit}.${baseCommit}.github-ci`,
    );
  });

  it("builds release rkey and record without leading v", () => {
    const rkey = releaseRkey({
      repoKey: "3n5oeg3bdxmxc",
      pkg: "streamplace",
      version: "v0.13.13",
    });
    assert.equal(
      rkey,
      `3n5oeg3bdxmxc.${refHash("streamplace")}.${refHash("0.13.13")}`,
    );

    const rec = buildKnotlessReleaseRecord({
      repoKey: "3n5oeg3bdxmxc",
      pkg: "streamplace",
      version: "v0.13.13",
      commit: "04fbea0813bb752d72295945b7261bed578cb248",
      notes: "### Fixed\n\n- bug",
      files: [
        {
          fileName: "streamplace-v0.13.13-linux-amd64.tar.gz",
          size: 123,
          sha256: "a".repeat(64),
          blob: {
            $type: "blob",
            ref: { $link: "bafkreiabc" },
            mimeType: "application/octet-stream",
            size: 123,
          },
        },
      ],
      createdAt: "2026-12-27T00:00:00.000Z",
    });
    assert.equal(rec.version, "0.13.13");
    assert.equal(rec.files[0].parts.length, 1);

    const chk = buildCheckRecord({
      ownerDid: "did:plc:rbvrr34edl5ddpuwcubjiost",
      repoName: "streamplace",
      repoKey: "3n5oeg3bdxmxc",
      ref: "refs/heads/next",
      commit: "04fbea0813bb752d72295945b7261bed578cb248",
      workflow: "github-ci",
      status: "success",
      startedAt: "2026-12-27T00:00:00.000Z",
      finishedAt: "2026-12-27T00:05:00.000Z",
    });
    assert.equal(chk.$type, "dev.knotless.check");
    assert.equal(chk.repo.key, "3n5oeg3bdxmxc");
  });
});
