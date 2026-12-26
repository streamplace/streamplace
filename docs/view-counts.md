# VOD view counts

A video's view count is the sum of every `place.stream.media.viewCount` record
indexed for it. Nodes publish those records in their own server repos, never in
the video author's, and learn of each other's over the firehose.

Two things produce them:

|            | Session reports (`viewlog.LiveCounter`)   | Usage reports (`viewlog.RunAggregation`)                |
| ---------- | ----------------------------------------- | ------------------------------------------------------- |
| Source     | media playlist requests the node answers  | view logs, including ingested CDN access logs           |
| Carries    | `count`                                   | `tracks` (bytes, duration), and `count` for stragglers  |
| Window     | one UTC day, rewritten while it's open    | `--view-count-aggregate-interval` (5m), after it closes |
| Delay      | `--view-count-report-interval` (30s)      | 15m, or whenever the CDN archives its logs              |
| Record key | `<windowStart-tid>-<video-rkey>-sessions` | `<windowStart-tid>-<video-rkey>`                        |

## What is a view

A playback session (`pkg/psession`) that fetches a media playlist: a
`getVideoPlaylist` request with a `track`. Every HLS player makes one to start,
whether the segments come from the node, a CDN or MoQ. The web player's
MediaSource engine doesn't need a playlist, so it asks for a one-segment one when
playback starts. Page loads, link unfurlers, master playlists and
`getVideoManifest` are not views.

The session is signed by the node, so one can't be made up, but anyone can ask for
a new one: reloading a page is a new view, as it is for livestream totals.

## Reporting

```mermaid
sequenceDiagram
  participant P as Player
  participant N as Node
  participant D as statedb
  participant V as Other viewers
  P->>N: getVideoPlaylist?track=…&sid=…
  Note over N: every 30s
  N->>D: insert (sid, video), first node wins
  N->>N: rewrite today's record in the server repo, if the count grew
  N->>N: index it from the firehose
  N-->>V: subscribeViewCounts: new totals
```

`counted_views` in statedb holds each counted `(sid, video)` once for the station,
credited to the node that stored it first. A node's record is the number of rows
credited to it, so records of a station's nodes add up. A video costs one record
per node per day it is watched, and no commits while nobody new is watching.

A node that stops reports what it has first. One that crashes loses at most an
interval of views, and publishes anything stored but unpublished when it restarts.

## Reconciling with access logs

Aggregation skips every session in `counted_views`, so for an ordinary playback a
usage report has `count: 0` and only adds bytes and duration, however late the logs
are and however often a window is aggregated again. A session the node never saw
start (an engine whose report failed, a client that reads `getVideoManifest`
itself) is counted from the logs instead. Sessions are kept for 7 days, well past
the 48 hours for which CDN logs are ingested.

`view_count_windows` remembers which node published a usage window. When another
node takes the task to aggregate it again, it hands the task to that node; otherwise
both repos would have a copy and the window would count twice.

An older version of a rewritten record never replaces a newer one in the index
(`indexedAt` decides), whatever order relays deliver them in.

## Following a count

`place.stream.media.subscribeViewCounts?uri=<at-uri>` is a WebSocket. It sends the
totals, in the shape `getVideo` returns them, on connect and after each report:

```json
{
  "$type": "place.stream.media.subscribeViewCounts#viewCounts",
  "uri": "at://did:plc:…/place.stream.video/…",
  "viewCounts": { "count": 72, "bytes": 0, "durationMs": 0, "reporters": 1 }
}
```

`subscribeViewCounts` in `@streamplace/core` wraps it with reconnects. Each socket
counts toward `--rate-limit-websocket`.

## Rolling out

Nothing needs configuring, with or without a CDN or its logs. Expect:

- Counts to grow more slowly than before on nodes that served segments themselves.
  Usage reports counted a session once per 5-minute window, so an hour's viewing was
  12 views. It is now one. Records already published are untouched.
- During a rolling upgrade of several nodes, sessions counted live by a new node and
  aggregated by an old one count twice. Upgrade the nodes together.
- A warning every `--cdn-log-ingest-interval` if the CDN's log storage has nothing
  in it, which means logging is off or the pull zone name is wrong.

If a CDN log source has been misconfigured, fix it **at least 48 hours after**
upgrading. Windows from before the upgrade have no counted sessions to skip and no
recorded publisher, so ingesting their logs would count them a second time.

Something that has been filling gaps in the view logs with estimated events can keep
running through the upgrade: its sessions are ones the node now counts live, so
aggregation skips them. To retire it:

1. Upgrade, and play a video from a fresh session. Within a minute `getVideo`'s
   `viewCounts.count` should rise, `listRecords` on the node's repo should show a
   `…-sessions` record, and an open `subscribeViewCounts` socket should get a message.
2. Stop it. Leave its files under `view-logs/` for at least 48 hours, and leave the
   records made from them for good: they are the only count of those views.

To go back, set `--view-count-report-interval=0`. Session reports already published
keep counting, and sessions in them are still skipped.
