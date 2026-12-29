/** Public live HLS master playlist. `index.m3u8` is an ignored query key so the URL ends in .m3u8. */
export function liveHlsUrl(base: string, streamer: string): string {
  const origin = base.replace(/\/+$/, "");
  return `${origin}/xrpc/place.stream.playback.getLivePlaylist?streamer=${encodeURIComponent(streamer)}&index.m3u8`;
}
