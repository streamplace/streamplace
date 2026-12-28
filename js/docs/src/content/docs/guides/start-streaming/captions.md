---
title: Captions for your stream
description: Turn captions on, use your own captioner, and add captions to VODs.
sidebar:
  order: 30
---

Captions let people follow your stream without sound. They work on live streams
and recorded videos, on the web, iOS and Android.

## For viewers

- Press **CC** in the player to turn captions on or off.
- Open the menu next to it to pick a language.
- Change the size, font and colors in **Settings → Captions**, or with
  **Caption style** in the same menu. This only changes what you see. On iOS and
  Android, recorded videos use your device's own caption settings.

## For streamers

Captions are **on** by default. Streamplace listens to your stream and writes
them for you. Automatic captions make mistakes, so use a human captioner when
it matters.

To change this, open the stream settings in your live dashboard:

| Setting                 | What it does                                                                                                                                         |
| ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Captions**            | On: we caption your stream, or use your own captions if you send any. Off: your stream has no captions of its own.                                   |
| **Use my own captions** | Only use the captions you send. We never write any for you.                                                                                          |
| **Allow node captions** | On: a server showing your stream may add its own captions when you have none. Turn off both this and **Captions** if you want no automatic captions. |
| **Languages**           | The languages you speak, such as `en, es`, with the main one first. Leave it empty and we work it out. This doesn't translate your stream.           |

### Send your own captions

You can use any of these:

- **Captions in your video.** If your encoder already adds CEA-608/708 captions,
  they just work.
- **The browser captioner**, below. It runs on your computer.
- **A captioning service or tool** that can [push captions](#for-captioning-tools).

### Browser captioner

1. Start your stream.
2. Open `https://YOUR-NODE/captioner` and sign in.
3. Pick your microphone, language and a model, and start.

It listens to your microphone in the browser and sends only the text. Bigger
models are more accurate but slower; the page shows how fast yours runs, so pick
the biggest one that keeps up. If captions show up early or late, adjust the
offset.

Choose **Use my own captions** as well, so that we don't also write our own.

If you stream from the browser, you can turn on **Caption my stream on this
device** on the Go Live page instead. The page may reload once.

:::note[Running the captioner inside OBS]
A normal browser window is easiest. To use an OBS Browser Source, start OBS with
`--enable-media-stream`, then use **Interact** to sign in and allow the
microphone. Turn off **Shutdown source when not visible**.
:::

### Show captions in your video

Viewers don't need this: they have the CC button. If you want the text to be part
of the picture, add this as a Browser Source in OBS:

```text
https://YOUR-NODE/embed/captions/YOUR-HANDLE
```

Viewers can't turn this off. Change how it looks by adding options to the end,
such as `?fontSize=42&position=top`:

| Option                | Values                                                  |
| --------------------- | ------------------------------------------------------- |
| `fontSize`            | Size in pixels                                          |
| `color`, `background` | A CSS color. Write `#` as `%23`                         |
| `position`            | `top`, `center` or `bottom`                             |
| `maxLines`            | 1 to 10                                                 |
| `font`                | A caption font, such as `proportionalSans`              |
| `track`               | Which captions to show, if there is more than one track |

## Recorded videos

Your stream's captions stay with its recording. To add or replace captions, open
the video for editing, find **Captions**, choose the language and upload a
`.vtt` or `.srt` file. Uploading again for the same language replaces them.

You can download any track as VTT or SRT from the same place.

Your transcripts are saved to your own AT Protocol account, so other apps can use
them. Captions a server added by itself are saved to that server's account.

## For captioning tools

Send captions to the node you stream to, while the stream is live:

```http
POST /xrpc/place.stream.caption.pushCaptions
Authorization: Bearer YOUR-STREAM-KEY
Content-Type: application/json
```

```json
{
  "language": "en",
  "source": "human",
  "cues": [
    {
      "id": "cart-0001",
      "startTime": "2026-10-01T18:00:05.000Z",
      "endTime": "2026-10-01T18:00:07.500Z",
      "text": "Welcome to the stream.",
      "final": true
    }
  ]
}
```

- Keep the stream key secret. A signed-in OAuth session works too.
- Times are when the words were spoken, in UTC, so keep your clock right. A cue
  can start up to 5 minutes ago or 30 seconds from now, and last up to 30 seconds.
- Send small batches often. A request takes up to 100 cues, of 2,000 bytes of
  text each.
- To correct a cue you haven't finished, send it with `"final": false` and send it
  again with the same `id`.
- Use `"source": "auto"` for speech recognition.

See the reference for
[pushing](/docs/lex-reference/caption/place-stream-caption-pushcaptions/),
[importing](/docs/lex-reference/caption/place-stream-caption-importcaptions/),
[listing](/docs/lex-reference/caption/place-stream-caption-listtracks/) and
[downloading](/docs/lex-reference/caption/place-stream-caption-getcaptions/)
captions. If you run a node, see the
[operator guide](/docs/guides/installing/captions/).
