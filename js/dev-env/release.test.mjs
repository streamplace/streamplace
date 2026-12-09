import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import {
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  rm,
  writeFile,
} from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { TestNetwork } from "./dist/index.js";

const exec = promisify(execFile);
const repo = fileURLToPath(new URL("../../", import.meta.url));
const publisher = join(repo, "hack/release-atproto.mjs");
const SCHEMA = "com.atproto.lexicon.schema";

test(
  "release publication preserves native artifacts, immutable history and lexicon schemas",
  { timeout: 180_000 },
  async (t) => {
    const directory = await mkdtemp(join(tmpdir(), "streamplace-release-"));
    t.after(() => rm(directory, { recursive: true, force: true }));
    const network = await TestNetwork.create({});
    t.after(() => network.close());
    const password = randomUUID();
    const created = await fetch(
      `${network.pds.url}/xrpc/com.atproto.server.createAccount`,
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({
          handle: "release-test.test",
          email: "release-test@example.com",
          password,
        }),
      },
    );
    assert.equal(created.status, 200, await created.clone().text());
    const { did, accessJwt } = await created.json();
    const { stdout } = await exec("git", ["rev-parse", "HEAD"], { cwd: repo });
    const commit = stdout.trim();
    const env = {
      ...process.env,
      SP_RELEASE_PDS: network.pds.url,
      SP_RELEASE_DID: did,
      SP_RELEASE_IDENTIFIER: did,
      SP_RELEASE_PASSWORD: password,
    };
    async function publish(version, artifacts, overrides = {}) {
      return exec(
        process.execPath,
        [
          publisher,
          "publish",
          artifacts,
          version,
          commit,
          "latest",
          "",
          "0",
          "",
        ],
        { cwd: repo, env: { ...env, ...overrides } },
      );
    }
    async function records(collection) {
      const url = new URL(
        "/xrpc/com.atproto.repo.listRecords",
        network.pds.url,
      );
      url.search = new URLSearchParams({ repo: did, collection, limit: "100" });
      const response = await fetch(url);
      assert.equal(response.status, 200);
      return (await response.json()).records;
    }
    async function schemas() {
      const found = new Map();
      let cursor;
      do {
        const url = new URL(
          "/xrpc/com.atproto.repo.listRecords",
          network.pds.url,
        );
        url.search = new URLSearchParams({
          repo: did,
          collection: SCHEMA,
          limit: "100",
          ...(cursor && { cursor }),
        });
        const response = await fetch(url);
        assert.equal(response.status, 200);
        const page = await response.json();
        for (const record of page.records) {
          found.set(record.uri.split("/").at(-1), record.value);
        }
        cursor = page.cursor;
      } while (cursor);
      return found;
    }
    async function head() {
      const url = new URL(
        "/xrpc/com.atproto.sync.getLatestCommit",
        network.pds.url,
      );
      url.search = new URLSearchParams({ did });
      const response = await fetch(url);
      assert.equal(response.status, 200);
      return response.json();
    }
    async function releaseRecords() {
      return Promise.all(
        ["project", "manifest", "version", "channel"].map((name) =>
          records(`software.release.${name}`),
        ),
      );
    }
    // Edits the publishing account's repo directly, as a stand-in for drift.
    async function edit(method, body) {
      const response = await fetch(
        new URL(`/xrpc/com.atproto.repo.${method}`, network.pds.url),
        {
          method: "POST",
          headers: {
            "content-type": "application/json",
            authorization: `Bearer ${accessJwt}`,
          },
          body: JSON.stringify({ repo: did, collection: SCHEMA, ...body }),
        },
      );
      assert.equal(response.status, 200, await response.clone().text());
    }
    async function fixture(version) {
      const path = join(directory, version);
      await mkdir(path);
      const files = new Map();
      for (const arch of ["amd64", "arm64"]) {
        for (const suffix of [
          `linux-${arch}.tar.gz`,
          `linux-${arch}.deb`,
          `darwin-${arch}.tar.gz`,
        ]) {
          files.set(`streamplace-${version}-${suffix}`, Buffer.from(suffix));
        }
        for (const suffix of [
          `linux-${arch}.AppImage`,
          `darwin-${arch}.zip`,
          `darwin-${arch}.dmg`,
        ]) {
          files.set(
            `streamplace-desktop-${version}-${suffix}`,
            Buffer.from(suffix),
          );
        }
      }
      files.set(
        `streamplace-${version}-windows-amd64.zip`,
        Buffer.from("windows node"),
      );
      files.set(
        `streamplace-${version}-ios-release.xcarchive.tar.gz`,
        Buffer.from("ios archive"),
      );
      files.set(
        `streamplace-desktop-${version}-windows-amd64.exe`,
        Buffer.from("windows desktop"),
      );
      for (const flavor of ["debug", "release"]) {
        for (const ext of ["apk", "aab"]) {
          files.set(
            `streamplace-${version}-android-${flavor}.${ext}`,
            Buffer.from(flavor + ext),
          );
        }
      }
      const nupkg = Buffer.from("windows update");
      const sha1 = createHash("sha1").update(nupkg).digest("hex");
      files.set(
        `streamplace-desktop-${version}-windows-amd64.${sha1}.nupkg`,
        nupkg,
      );
      for (const helper of [
        `streamplace-${version}-android-e2e.apk`,
        `streamplace-${version}-android-e2e.aab`,
        `streamplace-${version}-android-e2e.apks`,
        `streamplace-${version}-android-debug.apks`,
        `streamplace-${version}-android-release.apks`,
        `streamplace-${version}-SHA256SUMS`,
        `streamplace-desktop-${version}-windows-amd64.nupkg`,
        `streamplace-${version}-12345678-linux-amd64.tar.gz`,
      ]) {
        await writeFile(join(path, helper), "must not publish");
      }
      await writeFile(
        join(path, `streamplace-desktop-${version}-windows-amd64.nupkg.sha1`),
        sha1,
      );
      await mkdir(join(path, `streamplace-${version}-ios-release.xcarchive`));
      for (const [name, bytes] of files)
        await writeFile(join(path, name), bytes);
      return { path, files };
    }

    const version = `v0.0.0-release-${randomUUID()}`;
    const first = await fixture(version);
    await t.test("GitLab package inventory gates publication", async () => {
      const files = new Map(first.files);
      files.delete(`streamplace-${version}-ios-release.xcarchive.tar.gz`);
      const metadata = Array.from(files, ([name, bytes]) => ({
        file_name: name,
        size: bytes.length,
        file_sha256: createHash("sha256").update(bytes).digest("hex"),
      }));
      metadata.push(
        ...[
          "linux-amd64.tar.gz",
          "linux-arm64.tar.gz",
          "darwin-amd64.tar.gz",
          "darwin-arm64.tar.gz",
          "windows-amd64.zip",
        ].map((target) => ({
          file_name: `obs-streamplace-${version}-${target}`,
        })),
      );
      let packageName = "feature-release";
      let allowDownload = false;
      const project = "/api/v4/projects/1";
      const server = createServer((req, res) => {
        const { pathname, searchParams } = new URL(req.url, "http://localhost");
        const download = `${project}/packages/generic/${packageName}/${version}/`;
        if (req.headers["job-token"] !== "release-test") {
          res.writeHead(401).end();
        } else if (
          pathname === `${project}/packages` &&
          searchParams.get("package_name") === packageName &&
          searchParams.get("package_version") === version
        ) {
          res.end(
            JSON.stringify([
              { name: packageName, version, package_type: "generic", id: 1 },
            ]),
          );
        } else if (pathname === `${project}/packages/1/package_files`) {
          res.end(JSON.stringify(metadata));
        } else if (allowDownload && pathname.startsWith(download)) {
          const bytes = files.get(
            decodeURIComponent(pathname.slice(download.length)),
          );
          if (bytes) res.end(bytes);
          else res.writeHead(404).end();
        } else {
          res.writeHead(404).end();
        }
      });
      await new Promise((resolve, reject) => {
        server.once("error", reject);
        server.listen(0, "127.0.0.1", resolve);
      });
      t.after(() => new Promise((resolve) => server.close(resolve)));

      const run = (mode, tag = "") =>
        exec(
          process.execPath,
          [publisher, mode, "", version, commit, "latest", "", "1", ""],
          {
            cwd: repo,
            env: {
              ...process.env,
              CI_API_V4_URL: `http://127.0.0.1:${server.address().port}/api/v4`,
              CI_PROJECT_ID: "1",
              CI_JOB_TOKEN: "release-test",
              CI_COMMIT_BRANCH: "feature/release",
              CI_COMMIT_TAG: tag,
              SP_RELEASE_PDS: "",
              SP_RELEASE_PASSWORD: "",
            },
            maxBuffer: 64 * 1024 * 1024,
          },
        );

      await run("check");
      for (const name of [
        `obs-streamplace-${version}-windows-arm64.zip`,
        `obs-streamplace-${version}-linux-amd64.tar.gz.bak`,
        `obs-streamplace-${version}-other-linux-amd64.tar.gz`,
        `streamplace-${version}-linux-amd64.txt`,
      ]) {
        metadata.push({ file_name: name });
        await assert.rejects(run("check"), (error) =>
          error.stderr.includes(name),
        );
        metadata.pop();
      }
      const missing = metadata.shift();
      await assert.rejects(
        run("check"),
        /missing required release deliverables/,
      );
      metadata.unshift(missing);

      packageName = "latest";
      allowDownload = true;
      const preview = await run("ci", version);
      assert.deepEqual(
        new Set(
          JSON.parse(preview.stdout).uploads.map((item) => item.fileName),
        ),
        new Set(files.keys()),
      );
      files.set(missing.file_name, Buffer.alloc(missing.size));
      await assert.rejects(
        run("ci", version),
        /GitLab download does not match package metadata/,
      );
    });
    const concurrent = await Promise.allSettled([
      publish(version, first.path),
      publish(version, first.path),
    ]);
    assert.ok(
      concurrent.some((result) => result.status === "fulfilled"),
      concurrent.map((result) => result.reason?.message).join("\n"),
    );
    const projects = await records("software.release.project");
    assert.equal(projects.length, 2);
    const desktop = projects.find(
      (record) => record.value.name === "streamplace-desktop",
    );
    assert.equal(
      desktop.value.parent,
      `at://${did}/software.release.project/streamplace`,
    );
    const manifests = await records("software.release.manifest");
    const versions = await records("software.release.version");
    const channels = await records("software.release.channel");
    assert.equal(manifests.length, 2);
    assert.equal(versions.length, 2);
    assert.equal(channels.length, 2);
    const seen = new Set();
    for (const record of versions) {
      const project = record.value.project.split("/").at(-1);
      assert.equal(
        record.uri,
        `at://${did}/software.release.version/${project}.${version}`,
      );
      const manifest = manifests.find(
        (item) => item.uri === record.value.manifest.uri,
      );
      assert.equal(record.value.manifest.cid, manifest.cid);
      assert.equal(manifest.value.project, record.value.project);
      const source = manifest.value.artifacts.filter(
        (item) => item.$type === "software.release.defs#gitRevision",
      );
      assert.deepEqual(source, [
        {
          $type: "software.release.defs#gitRevision",
          repository: "https://git.stream.place/streamplace/streamplace.git",
          commit: { algorithm: "sha1", digest: commit },
        },
      ]);
      const channel = channels.find(
        (item) => item.value.project === record.value.project,
      );
      assert.equal(
        channel.uri,
        `at://${did}/software.release.channel/${project}.latest`,
      );
      assert.equal(channel.value.channel, "latest");
      assert.deepEqual(channel.value.version, {
        uri: record.uri,
        cid: record.cid,
      });
      for (const artifact of manifest.value.artifacts.filter(
        (item) => item.$type === "software.release.defs#blobArtifact",
      )) {
        assert.equal(
          artifact.fileName.startsWith("streamplace-desktop-"),
          project === "streamplace-desktop",
        );
        const expected = first.files.get(artifact.fileName);
        assert.ok(expected, artifact.fileName);
        assert.equal(artifact.blob.size, expected.length);
        const os = artifact.fileName.includes("-darwin-")
          ? "macos"
          : artifact.fileName.includes("-windows-")
            ? "windows"
            : artifact.fileName.includes("-ios-")
              ? "ios"
              : artifact.fileName.includes("-linux-")
                ? "linux"
                : "android";
        assert.equal(artifact.target.os, os);
        assert.deepEqual(
          artifact.target.architectures,
          os === "android" || os === "ios"
            ? undefined
            : [artifact.fileName.includes("-arm64") ? "arm64" : "amd64"],
        );
        const url = new URL("/xrpc/com.atproto.sync.getBlob", network.pds.url);
        url.search = new URLSearchParams({ did, cid: artifact.blob.ref.$link });
        const downloaded = await fetch(url);
        assert.equal(downloaded.status, 200);
        assert.deepEqual(Buffer.from(await downloaded.arrayBuffer()), expected);
        seen.add(artifact.fileName);
      }
    }
    assert.deepEqual(seen, new Set(first.files.keys()));

    // Publish the full source documents for this checkout's place.stream.*
    // namespace, without republishing imported schemas. Documents under
    // pkg/spaces/lexicons replace or add to them (docs/spaces.md).
    const readDocs = async (root) =>
      (
        await Promise.all(
          (await readdir(root, { recursive: true }))
            .filter((name) => name.endsWith(".json"))
            .map(async (name) =>
              JSON.parse(await readFile(join(root, name), "utf8")),
            ),
        )
      ).filter((doc) => typeof doc.id === "string");
    const sources = await readDocs(join(repo, "lexicons"));
    const own = sources.filter((doc) => doc.id.startsWith("place.stream."));
    const overlay = await readDocs(join(repo, "pkg/spaces/lexicons"));
    const expected = new Map(
      [...own, ...overlay].map((doc) => [doc.id, { $type: SCHEMA, ...doc }]),
    );
    const published = await schemas();
    assert.deepEqual(published, expected);
    // The generated permission set lists the record collections that exist.
    const recordIds = own
      .filter((doc) => doc.defs.main?.type === "record")
      .map((doc) => doc.id);
    assert.ok(recordIds.includes("place.stream.livestream"));
    const permission = published
      .get("place.stream.authFull")
      .defs.main.permissions.find((item) => item.resource === "repo");
    assert.deepEqual([...permission.collection].sort(), recordIds.sort());
    // A PDS refuses a space grant whose type declaration it cannot resolve.
    const space = published
      .get("place.stream.authFull")
      .defs.main.permissions.find((item) => item.resource === "space");
    assert.equal(published.get(space.spaceType).defs.main.type, "space");

    // The offline preview shows the full schema bodies, not just their CIDs.
    const preview = await exec(
      process.execPath,
      [
        publisher,
        "publish",
        first.path,
        version,
        commit,
        "latest",
        "",
        "1",
        "",
      ],
      { cwd: repo, env, maxBuffer: 64 * 1024 * 1024 },
    );
    assert.deepEqual(
      new Map(
        JSON.parse(preview.stdout)
          .writes.filter((write) => write.uri.includes(`/${SCHEMA}/`))
          .map((write) => [write.uri.split("/").at(-1), write.value]),
      ),
      expected,
    );

    const secondVersion = `v0.0.1-release-${randomUUID()}`;
    const second = await fixture(secondVersion);
    await publish(secondVersion, second.path);
    const newerChannels = await records("software.release.channel");
    assert.ok(
      newerChannels.every((item) =>
        item.value.version.uri.endsWith(`.${secondVersion}`),
      ),
    );
    const settled = await head();
    await publish(version, first.path);
    assert.deepEqual(await head(), settled);
    assert.deepEqual(await records("software.release.channel"), newerChannels);
    assert.equal((await records("software.release.manifest")).length, 4);
    assert.equal((await records("software.release.version")).length, 4);

    // Drift in the schema registry, then a changed immutable release: the
    // rejected run must write nothing, schema repairs included.
    const removed = "place.stream.key";
    const rewritten = "place.stream.like";
    await edit("deleteRecord", { rkey: removed });
    await edit("putRecord", {
      rkey: rewritten,
      record: { $type: SCHEMA, lexicon: 1, id: rewritten, defs: {} },
    });
    const drifted = await head();
    const name = first.files.keys().next().value;
    const modified = join(first.path, name);
    await writeFile(
      modified,
      Buffer.concat([await readFile(modified), Buffer.from("changed")]),
    );
    await assert.rejects(publish(version, first.path));
    assert.deepEqual(await head(), drifted);
    assert.deepEqual(await records("software.release.channel"), newerChannels);
    assert.equal((await records("software.release.manifest")).length, 4);
    assert.deepEqual(
      (await records("software.release.version")).filter(
        (item) => item.value.version === version,
      ),
      versions,
    );

    // With the release identical again, the same command repairs only the
    // drifted schemas: no uploads, and immutable records and channels stay put.
    await writeFile(modified, first.files.get(name));
    const releaseBefore = await releaseRecords();
    const repaired = await publish(version, first.path);
    assert.deepEqual(
      JSON.parse(repaired.stdout)
        .writes.map(({ action, uri }) => `${action} ${uri}`)
        .sort(),
      [
        `create at://${did}/${SCHEMA}/${removed}`,
        `update at://${did}/${SCHEMA}/${rewritten}`,
      ],
    );
    assert.deepEqual(await releaseRecords(), releaseBefore);
    assert.deepEqual(await schemas(), expected);
    const repairedHead = await head();
    await publish(version, first.path);
    assert.deepEqual(await head(), repairedHead);

    await assert.rejects(
      publish(secondVersion, second.path, {
        SP_RELEASE_DID: "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa",
      }),
    );
    assert.equal((await records("software.release.project")).length, 2);
  },
);
