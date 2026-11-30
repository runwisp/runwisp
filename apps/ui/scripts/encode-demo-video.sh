#!/usr/bin/env bash
# SPDX-FileCopyrightText: PoppyCake, s.r.o.
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Encodes the committed docs assets from the lossless PNG frames captured by a
# demo-video-style tour (screencast.ts writes them + a frames.txt concat list):
#   - <basename>.webp : animated WebP (full color, autoplays + loops inline in
#                       an <img> on GitHub).
#   - <basename>-framed.webp : the same clip inside a browser window whose
#                       address bar follows the page (README hero). Only when
#                       scripts/frame-demo-video.ts wrote framed/frames.txt.
#   - <basename>.mp4  : H.264 (faststart), docs site <video> + social. Skipped
#                       when DEMO_SKIP_MP4 is set.
#
# The frames are lossless and captured at 2× device pixels, so this is a single
# lossy generation (PNG -> WebP/MP4) with a sharp downscale — no VP8 mush.
#
# Shared by both showcase clips:
#   - Web UI (`bun run demo-video`): playwright.demo-video.config.ts +
#     web-ui.demo-video.ts -> runwisp-demo.webp/.mp4.
#   - TUI (`bun run demo-tui`): playwright.tui-demo.config.ts + tui.demo.ts ->
#     tui-demo.webp (DEMO_REC_SUBDIR/DEMO_OUT_BASENAME/DEMO_SKIP_MP4 below).
#
# Prefers `ffmpeg` on PATH; falls back to the host's ffmpeg through
# `flatpak-spawn --host` (this dev box is Silverblue, where ffmpeg lives on the
# host, not in the toolbox).
#
# The stock Homebrew `ffmpeg` formula on macOS ships without libwebp at all
# (no `libwebp_anim` encoder). When that's the case, the WebP step falls back
# to resampling frames to PNGs via ffmpeg and assembling them with `img2webp`
# (`brew install webp`); the MP4 step is unaffected since libx264 is core ffmpeg.
#
# Quality knobs (env overrides):
#   DEMO_VIDEO_FPS        output frame rate               (default 24)
#   DEMO_VIDEO_WEBP_WIDTH WebP width in px                (default 1120)
#   DEMO_VIDEO_WEBP_Q     WebP quality 0-100, higher=big  (default 82)
#   DEMO_VIDEO_FRAMED_WIDTH framed WebP width in px       (default 1000)
#   DEMO_VIDEO_FRAMED_Q   framed WebP quality 0-100       (default 72)
#   DEMO_VIDEO_MP4_WIDTH  MP4 width in px                 (default 1280)
#   DEMO_VIDEO_MP4_CRF    H.264 CRF, lower=better/bigger  (default 20)
#   DEMO_REC_SUBDIR       test-results/<subdir> to read   (default demo-video)
#   DEMO_OUT_BASENAME     output file basename            (default runwisp-demo)
#   DEMO_SKIP_MP4         set (any value) to skip the MP4 encode

set -euo pipefail

ui_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="$(cd "$ui_dir/../.." && pwd)"
rec_dir="$ui_dir/test-results/${DEMO_REC_SUBDIR:-demo-video}"
frames_list="$rec_dir/frames/frames.txt"
out_dir="$repo_root/apps/docs/src/assets/screenshots"
out_basename="${DEMO_OUT_BASENAME:-runwisp-demo}"

fps="${DEMO_VIDEO_FPS:-24}"
webp_width="${DEMO_VIDEO_WEBP_WIDTH:-1120}"
webp_q="${DEMO_VIDEO_WEBP_Q:-82}"
framed_width="${DEMO_VIDEO_FRAMED_WIDTH:-1000}"
framed_q="${DEMO_VIDEO_FRAMED_Q:-72}"
mp4_width="${DEMO_VIDEO_MP4_WIDTH:-1280}"
mp4_crf="${DEMO_VIDEO_MP4_CRF:-20}"

# --- locate ffmpeg -----------------------------------------------------------
if command -v ffmpeg >/dev/null 2>&1; then
    ffmpeg() { command ffmpeg "$@"; }
elif command -v flatpak-spawn >/dev/null 2>&1; then
    echo "[encode] ffmpeg not on PATH — using host ffmpeg via flatpak-spawn"
    ffmpeg() { flatpak-spawn --host ffmpeg "$@"; }
else
    echo "[encode] ERROR: no ffmpeg found (not on PATH, no flatpak-spawn)." >&2
    exit 1
fi

# --- locate the captured frames ----------------------------------------------
if [[ ! -f "$frames_list" ]]; then
    echo "[encode] ERROR: no frames at $frames_list — record first." >&2
    exit 1
fi
echo "[encode] source: $frames_list ($(grep -c '^file ' "$frames_list") frames)"
mkdir -p "$out_dir"

webp="$out_dir/${out_basename}.webp"
framed_webp="$out_dir/${out_basename}-framed.webp"
mp4="$out_dir/${out_basename}.mp4"

# The concat demuxer replays each PNG for its recorded duration (variable fps);
# the fps filter resamples to a constant rate. -safe 0 allows absolute paths.

# --- animated WebP -----------------------------------------------------------
# encode_webp <concat list> <output> <width> <quality> <pixel format>
encode_webp() {
    local list="$1" out="$2" width="$3" q="$4" pix_fmt="$5"
    echo "[encode] -> $out (width ${width}, q ${q})"
    if ffmpeg -hide_banner -encoders 2>/dev/null | grep -q libwebp_anim; then
        ffmpeg -y -f concat -safe 0 -i "$list" \
            -vf "fps=${fps},scale=${width}:-2:flags=lanczos,format=${pix_fmt}" \
            -c:v libwebp_anim -loop 0 -q:v "$q" -compression_level 6 -an \
            "$out"
    elif command -v img2webp >/dev/null 2>&1; then
        echo "[encode] ffmpeg has no libwebp_anim encoder — falling back to img2webp"
        local resampled_dir="$rec_dir/frames-resampled"
        rm -rf "$resampled_dir" && mkdir -p "$resampled_dir"
        ffmpeg -y -f concat -safe 0 -i "$list" \
            -vf "fps=${fps},scale=${width}:-2:flags=lanczos" \
            "$resampled_dir/f_%05d.png"
        local frame_duration_ms
        frame_duration_ms=$(awk -v fps="$fps" 'BEGIN { printf "%d", 1000 / fps }')
        img2webp -loop 0 -lossy -q "$q" -m 6 -d "$frame_duration_ms" \
            "$resampled_dir"/f_*.png -o "$out"
        rm -rf "$resampled_dir"
    else
        echo "[encode] ERROR: ffmpeg has no libwebp_anim encoder and img2webp is not on PATH (brew install webp)." >&2
        exit 1
    fi
}

encode_webp "$frames_list" "$webp" "$webp_width" "$webp_q" yuv420p

# Browser-framed variant (README hero), when scripts/frame-demo-video.ts ran.
framed_list="$rec_dir/framed/frames.txt"
if [[ -f "$framed_list" ]]; then
    encode_webp "$framed_list" "$framed_webp" "$framed_width" "$framed_q" yuva420p
fi

# --- MP4 (docs site + social) ------------------------------------------------
if [[ -n "${DEMO_SKIP_MP4:-}" ]]; then
    echo "[encode] skipping MP4 (DEMO_SKIP_MP4 set)"
    echo "[encode] done:"
    ls -lh "$out_dir/${out_basename}"*.webp
else
    echo "[encode] -> $mp4 (width ${mp4_width}, crf ${mp4_crf})"
    ffmpeg -y -f concat -safe 0 -i "$frames_list" \
        -vf "fps=${fps},scale=${mp4_width}:-2:flags=lanczos" \
        -c:v libx264 -pix_fmt yuv420p -crf "$mp4_crf" -preset slow -movflags +faststart -an \
        "$mp4"

    echo "[encode] done:"
    ls -lh "$out_dir/${out_basename}"*.webp "$mp4"
fi
