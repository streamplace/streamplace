---
title: Run an atproto video service
description: Configure app.bsky.video uploads and an on-demand HLS playback origin.
---

Run one dedicated Streamplace process per video store and state database. The service is off by default. Set `SP_BSKY_VIDEO_CONFIG` (or `--bsky-video-config`) to a JSON file. This minimal configuration enables uploads for users of one PDS and playback for videos from any PDS:

```json
{
  "did": "did:web:video.example.org",
  "pdsHosts": ["pds.example.org"]
}
```

Keep the internal HTTP listener private. Use HTTPS on the public listener, configure the client's service-auth audience to match `did`, and leave private-network trust disabled. Native installations need `ffmpeg` with libx264 and AAC, plus `ffprobe`, on `PATH`. Use a nonprivileged account, a scratch volume with a disk quota and process memory/CPU limits for media decoding. Persist the state database and the configured VOD store (filesystem or S3). Do not make the bucket public: the origin enforces takedowns.

### Capacity and policy

- `dailyVideos` (25) and `dailyBytes` (1,000,000,000) limit uploads per DID. `maxBytes` defaults to 300,000,000 per input. `maxDuration` defaults to 180,000,000,000 nanoseconds (three minutes). `pdsHosts` and `didPrefixes` restrict upload eligibility; leave both empty for open uploads.
- `prefix` defaults to `/watch`. The public entry points are `{prefix}/{did}/{cid}/playlist.m3u8` and `thumbnail.jpg` in the same directory. A miss fetches the blob from the author's PDS and checks its CID. The first request can receive 503: configure the CDN to honor `no-store`, never cache errors and retry with backoff. Forward Range requests and retain CORS headers.
- `workers` defaults to 2 and `queue` to 16. Uploads and lazy misses have separate capacity; budget for both. `wait` sets the playback request's wait in nanoseconds (default 2,000,000,000); it does not cancel background rendering. Increase queue length only if callers can wait: a deeper queue does not increase throughput and queued uploads consume scratch space. Estimate sustainable jobs/second from worker count divided by measured seconds/job. Keep queue wait plus processing time below upload-token expiry.
- Watch queue depth, job failures, transcode seconds, bytes written and lazy misses on the internal metrics endpoint. Use filesystem or bucket metrics for current retained bytes. Back up state and blobs together. After restart check interrupted jobs before retrying uploads.

### Takedowns

Set `denylistFile` to a local text file, one DID or `did/cid` per line. Replace it atomically. Origin denial alone cannot recall an immutable response cached at the edge. For permanent removal, POST to the **internal** `/bsky-video/purge?did=...&cid=...`; omit `cid` to purge the DID. URL-encode parameters. Retry a failed purge and verify both the origin and the public CDN deny playback.

For Bunny, configure `cdnURL` (public HTTPS CDN origin) and `bunnyAPIKey` together. Restrict the config file to the service account. Disable Perma-Cache and cache variation by request headers; verify purge propagation across your zone before cutover. If no CDN hook is configured, invalidate edge objects yourself. Already-downloaded content cannot be recalled.

### Migration and rollback

1. Deploy alongside the old origin with independent storage and database. Test an upload to a disposable account, the processed PDS blob, playlists, segments and thumbnail. Test a blob uploaded directly to a PDS too.
2. Enumerate local authors' video embeds from your AppView database or relay. Request the new origin's master playlist for each distinct `(did, cid)` at bounded concurrency; retry 503s and confirm 200s. Leave external videos lazy. Stop backfill if interactive queue depth grows.
3. Keep the AppView's public URL patterns unchanged. Switch the pull-zone origin and **purge the zone at cutover**: old cached masters and variants can reference paths and segment boundaries that do not exist on the new origin. Check playback from the CDN, not just the origin. To roll back, restore the old origin and purge again.
4. Before changing upload clients, use a disposable, publicly resolvable test PDS account to post an `app.bsky.embed.video` containing an MP4 uploaded directly to that PDS. Confirm the PDS serves the referenced blob. Test the resulting post through every external AppView you need to support, including playback through its own CDN. Success on your origin is not evidence another CDN will fetch that blob. If playback fails, stop and decide whether losing that audience is acceptable.
5. Switch the web client's upload URL and service DID, upload from the composer and play the resulting feed post. Then ship the same change on mobile. Older clients can continue to upload through the previous service: their PDS blobs are playable through lazy rendering. Roll back uploads independently by reverting the URL and DID. Reverting a client setting does not move or remove blobs already published.
