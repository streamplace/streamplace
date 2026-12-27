import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  classifyCommit,
  extractVersionNotes,
  formatReleaseNotes,
  nextVersionFrom,
  prependChangelog,
} from "./changelog.mjs";

describe("changelog", () => {
  it("classifies conventional commits and skips internal chores", () => {
    assert.equal(
      classifyCommit({ sha: "a", subject: "chore: tidy scripts", body: "" }),
      null,
    );
    assert.equal(
      classifyCommit({
        sha: "a",
        subject: "chore: release v0.13.13",
        body: "",
      }),
      null,
    );
    assert.deepEqual(
      classifyCommit({
        sha: "b",
        subject: "feat(player): add AV1 fallback",
        body: "",
      }),
      {
        section: "added",
        breaking: false,
        scope: "player",
        summary: "add AV1 fallback",
        sha: "b",
      },
    );
    assert.deepEqual(
      classifyCommit({
        sha: "c",
        subject: "fix!: require colon rkeys",
        body: "",
      }),
      {
        section: "breaking",
        breaking: true,
        scope: undefined,
        summary: "require colon rkeys",
        sha: "c",
      },
    );
  });

  it("bumps patch by default and minor on breaking while pre-1.0", () => {
    const feat = classifyCommit({ sha: "1", subject: "feat: x", body: "" });
    const brk = classifyCommit({ sha: "2", subject: "feat!: y", body: "" });
    assert.equal(nextVersionFrom("v0.13.12", [feat]), "v0.13.13");
    assert.equal(nextVersionFrom("v0.13.12", [feat, brk]), "v0.14.0");
    assert.equal(nextVersionFrom("v1.2.3", [brk]), "v2.0.0");
  });

  it("formats, prepends, replaces, and extracts terse release notes", () => {
    const notes = formatReleaseNotes([
      classifyCommit({
        sha: "1",
        subject: "fix(chat): trim trailing spaces",
        body: "",
      }),
      classifyCommit({
        sha: "2",
        subject: "feat: knotless release staging",
        body: "",
      }),
    ]);
    assert.equal(
      notes,
      "### Added\n\n- knotless release staging\n\n### Fixed\n\n- **chat:** trim trailing spaces",
    );

    const doc1 = prependChangelog("", {
      version: "v0.13.13",
      date: "2026-12-27",
      notes,
    });
    assert.equal(extractVersionNotes(doc1, "v0.13.13"), notes);

    const updatedNotes = "### Fixed\n\n- updated entry";
    const doc2 = prependChangelog(doc1, {
      version: "v0.13.13",
      date: "2026-12-28",
      notes: updatedNotes,
    });
    assert.equal(extractVersionNotes(doc2, "v0.13.13"), updatedNotes);
    assert.equal((doc2.match(/^## v0\.13\.13/gm) || []).length, 1);
  });
});
