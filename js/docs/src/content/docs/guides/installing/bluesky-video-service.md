---
title: Bluesky video service
description: Serve video uploads and playback for Bluesky-compatible apps from a Streamplace node.
---

A Streamplace node answers Bluesky's video API (`app.bsky.video.*`), so an app
built from Bluesky's social-app can upload and play video through it instead of
`video.bsky.app`.

## How it works

1. The app calls `app.bsky.video.getUploadLimits` with a service-auth token
   addressed to the node, then posts the file to `app.bsky.video.uploadVideo`
   with the `com.atproto.repo.uploadBlob` token it minted for its own PDS.
2. The node processes the upload like any other VOD upload. It assembles a flat
   MP4, uploads it to the user's repo, and publishes `ing.dasl.muxl.track`
   records referencing that blob in `derivedFrom` (falling back to
   `place.stream.media.track`'s `repoBlob` for older OAuth sessions). No
   `place.stream.video` record is created.
3. `app.bsky.video.getJobStatus` returns the blob once the track records exist.
   The app embeds it in an `app.bsky.embed.video` post.
4. `/watch/{did}/{cid}/playlist.m3u8` and `/watch/{did}/{cid}/thumbnail.jpg`
   play any video whose track records name that repo blob.

## Requirements

- The node writes to the user's repo with the OAuth session it holds for them.
  Users without one are told they can't upload.
- Uploaders need the `vod` role, the same as other VOD uploads. See
  [Access Control](/features-dev/access-control).
- Videos must be H.264 or AV1 and at most 100 MB. Streamplace doesn't
  transcode uploads yet.

## Pointing an app at the node

In social-app, set `VIDEO_SERVICE` to the node's URL and `VIDEO_SERVICE_DID` to
its DID (`did:web:` and the node's hostname).

Point the AppView's video URLs at the node (or a CDN in front of it):

```sh
BSKY_VIDEO_PLAYLIST_URL_PATTERN=https://node.example.com/watch/%s/%s/playlist.m3u8
BSKY_VIDEO_THUMBNAIL_URL_PATTERN=https://node.example.com/watch/%s/%s/thumbnail.jpg
```

Only videos uploaded through a Streamplace node play from `/watch`. If a CDN
previously pulled from another video service, purge it when you switch.
