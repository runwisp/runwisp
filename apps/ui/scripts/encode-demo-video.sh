#!/usr/bin/env bash
# SPDX-FileCopyrightText: PoppyCake, s.r.o.
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Encodes the committed docs assets from the lossless PNG frames captured by a
# demo-video-style tour (screencast.ts writes them + a frames.txt concat list):
#   - <basename>.webp : animated WebP (full color, autoplays + loops inline in
#                       an <img> on GitHub). Only for clips without a framed
#                       variant (the TUI clip brings its own terminal window).
#   - <basename>-framed.webp : the same clip inside a browser window whose
#                       address bar follows the page (README hero). Only when
#                       scripts/frame-demo-video.ts wrote framed/frames.txt.
#                       Near-lossless at 12 fps: UI footage is flat colour and
#                       sharp text, which lossy VP8 smears (4:2:0 chroma, DCT
#                       ringing) and the lossless codec stores cheaply.
#   - <basename>-framed-dark.webp : the dark-theme framed clip, when
#                       DEMO_COLOR_SCHEME=dark (reads test-results/demo-video-dark
#                       and encodes only this file).
#   - <basename>.mp4  : AV1 at 12 fps (faststart), runwisp.com <video> + social.
#                       Screen-content tuning keeps text sharp at half the size
#                       of H.264. Skipped when DEMO_SKIP_MP4 is set.
#   - <basename>.h264.mp4 : H.264 fallback <source> for browsers without AV1
#                       decode (Safari before M3/A17 Pro).
#
# The frames are lossless and captured at 2× device pixels, so this is a single
# lossy generation (PNG -> WebP/MP4) with a sharp downscale — no VP8 mush.
#
# Shared by both showcase clips:
#   - Web UI (`bun run demo-video`): playwright.demo-video.config.ts +
#     web-ui.demo-video.ts -> runwisp-demo-framed[-dark].webp + runwisp-demo.mp4.
#   - TUI (`bun run demo-tui`): playwright.tui-demo.config.ts + tui.demo.ts ->
#     tui-demo.webp (DEMO_REC_SUBDIR/DEMO_OUT_BASENAME/DEMO_SKIP_MP4 below).
#
# Prefers `ffmpeg` on PATH; falls back to the host's ffmpeg through
# `flatpak-spawn --host` (this dev box is Silverblue, where ffmpeg lives on the
# host, not in the toolbox).
#
# The stock Homebrew `ffmpeg` formula on macOS ships without libwebp at all
# (no `libwebp_anim` encoder). When that's the case, the plain WebP step falls
# back to resampling frames to PNGs via ffmpeg and assembling them with
# `img2webp` (`brew install webp`). The framed WebP always goes through
# `img2webp`, since ffmpeg has no near-lossless knob. The MP4 step needs
# libaom-av1 and libx264 (both in Homebrew's and the static Linux ffmpeg).
#
# Quality knobs (env overrides):
#   DEMO_VIDEO_FPS        output frame rate               (default 24)
#   DEMO_VIDEO_WEBP_WIDTH WebP width in px                (default 1120)
#   DEMO_VIDEO_WEBP_Q     WebP quality 0-100, higher=big  (default 82)
#   DEMO_VIDEO_FRAMED_WIDTH framed WebP width in px       (default 1000)
#   DEMO_VIDEO_FRAMED_FPS framed WebP frame rate          (default 12)
#   DEMO_VIDEO_FRAMED_NEAR_LOSSLESS framed WebP near-lossless
#                         level 0-100, 100=lossless       (default 40)
#   DEMO_VIDEO_MP4_FPS    MP4 frame rate                  (default 12)
#   DEMO_VIDEO_MP4_WIDTH  AV1 MP4 max width in px         (default 2560)
#   DEMO_VIDEO_MP4_CRF    AV1 CRF, lower=better/bigger    (default 32)
#   DEMO_VIDEO_H264_WIDTH H.264 MP4 max width in px       (default 1920)
#   DEMO_VIDEO_H264_CRF   H.264 CRF, lower=better/bigger  (default 20)
#   DEMO_REC_SUBDIR       test-results/<subdir> to read   (default demo-video)
#   DEMO_OUT_BASENAME     output file basename            (default runwisp-demo)
#   DEMO_SKIP_MP4         set (any value) to skip the MP4 encode
#   DEMO_COLOR_SCHEME     `dark` encodes only the dark framed WebP

set -euo pipefail

ui_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="$(cd "$ui_dir/../.." && pwd)"
dark=""
[[ "${DEMO_COLOR_SCHEME:-}" == dark ]] && dark=1
rec_dir="$ui_dir/test-results/${DEMO_REC_SUBDIR:-demo-video${dark:+-dark}}"
frames_list="$rec_dir/frames/frames.txt"
out_dir="$repo_root/apps/docs/src/assets/screenshots"
out_basename="${DEMO_OUT_BASENAME:-runwisp-demo}"

fps="${DEMO_VIDEO_FPS:-24}"
webp_width="${DEMO_VIDEO_WEBP_WIDTH:-1120}"
webp_q="${DEMO_VIDEO_WEBP_Q:-82}"
framed_width="${DEMO_VIDEO_FRAMED_WIDTH:-1000}"
framed_fps="${DEMO_VIDEO_FRAMED_FPS:-12}"
framed_near_lossless="${DEMO_VIDEO_FRAMED_NEAR_LOSSLESS:-40}"
mp4_fps="${DEMO_VIDEO_MP4_FPS:-12}"
mp4_width="${DEMO_VIDEO_MP4_WIDTH:-2560}"
mp4_crf="${DEMO_VIDEO_MP4_CRF:-32}"
h264_width="${DEMO_VIDEO_H264_WIDTH:-1920}"
h264_crf="${DEMO_VIDEO_H264_CRF:-20}"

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

# Read once: `ffmpeg -encoders | grep -q` trips pipefail (grep exits early,
# ffmpeg dies of SIGPIPE), so a present encoder would look missing.
encoders="$(ffmpeg -hide_banner -encoders 2>/dev/null || true)"

# --- locate the captured frames ----------------------------------------------
if [[ ! -f "$frames_list" ]]; then
    echo "[encode] ERROR: no frames at $frames_list — record first." >&2
    exit 1
fi
echo "[encode] source: $frames_list ($(grep -c '^file ' "$frames_list") frames)"
mkdir -p "$out_dir"

webp="$out_dir/${out_basename}.webp"
framed_webp="$out_dir/${out_basename}-framed${dark:+-dark}.webp"
mp4="$out_dir/${out_basename}.mp4"
h264="$out_dir/${out_basename}.h264.mp4"

# The concat demuxer replays each PNG for its recorded duration (variable fps);
# the fps filter resamples to a constant rate. -safe 0 allows absolute paths.

# --- animated WebP -----------------------------------------------------------
# resample_pngs <concat list> <dir> <width> <fps>: constant-rate PNGs for img2webp.
resample_pngs() {
    rm -rf "$2" && mkdir -p "$2"
    ffmpeg -y -f concat -safe 0 -i "$1" \
        -vf "fps=${4},scale=${3}:-2:flags=lanczos" \
        "$2/f_%05d.png"
}

# encode_webp <concat list> <output> <width> <quality> <pixel format>
encode_webp() {
    local list="$1" out="$2" width="$3" q="$4" pix_fmt="$5"
    echo "[encode] -> $out (width ${width}, q ${q})"
    if grep -q libwebp_anim <<<"$encoders"; then
        ffmpeg -y -f concat -safe 0 -i "$list" \
            -vf "fps=${fps},scale=${width}:-2:flags=lanczos,format=${pix_fmt}" \
            -c:v libwebp_anim -loop 0 -q:v "$q" -compression_level 6 -an \
            "$out"
    elif command -v img2webp >/dev/null 2>&1; then
        echo "[encode] ffmpeg has no libwebp_anim encoder — falling back to img2webp"
        local resampled_dir="$rec_dir/frames-resampled"
        resample_pngs "$list" "$resampled_dir" "$width" "$fps"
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

# encode_framed <concat list> <output>: near-lossless, keeps the alpha corners.
encode_framed() {
    echo "[encode] -> $2 (width ${framed_width}, ${framed_fps} fps, near-lossless ${framed_near_lossless})"
    if ! command -v img2webp >/dev/null 2>&1; then
        echo "[encode] ERROR: img2webp is not on PATH (apt install webp / brew install webp)." >&2
        exit 1
    fi
    local resampled_dir="$rec_dir/framed-resampled"
    resample_pngs "$1" "$resampled_dir" "$framed_width" "$framed_fps"
    img2webp -loop 0 -near_lossless "$framed_near_lossless" -lossless -m 6 \
        -d "$(awk -v fps="$framed_fps" 'BEGIN { printf "%d", 1000 / fps }')" \
        "$resampled_dir"/f_*.png -o "$2"
    rm -rf "$resampled_dir"
}

# Browser-framed variant (README hero) when scripts/frame-demo-video.ts ran,
# else the plain clip.
framed_list="$rec_dir/framed/frames.txt"
if [[ -f "$framed_list" ]]; then
    encode_framed "$framed_list" "$framed_webp"
else
    encode_webp "$frames_list" "$webp" "$webp_width" "$webp_q" yuv420p
fi

# --- MP4 (runwisp.com + social) ---------------------------------------------
# encode_mp4 <max width> <output> <codec args...>: bt709-tagged 4:2:0, with
# full-resolution chroma scaling so coloured text doesn't fringe.
encode_mp4() {
    local width="$1" out="$2"
    shift 2
    echo "[encode] -> $out (max width ${width}, ${mp4_fps} fps)"
    ffmpeg -y -f concat -safe 0 -i "$frames_list" \
        -vf "fps=${mp4_fps},scale='min(${width},iw)':-2:flags=lanczos+accurate_rnd+full_chroma_int:out_color_matrix=bt709,format=yuv420p" \
        "$@" -colorspace bt709 -color_primaries bt709 -color_trc bt709 -movflags +faststart -an \
        "$out"
}

if [[ -n "${DEMO_SKIP_MP4:-}" || -n "$dark" ]]; then
    echo "[encode] skipping MP4 (DEMO_SKIP_MP4 set or dark)"
else
    if ! grep -q libaom-av1 <<<"$encoders"; then
        echo "[encode] ERROR: ffmpeg has no libaom-av1 encoder." >&2
        exit 1
    fi
    encode_mp4 "$mp4_width" "$mp4" \
        -c:v libaom-av1 -crf "$mp4_crf" -b:v 0 -cpu-used 6 -row-mt 1 -tune-content screen
    encode_mp4 "$h264_width" "$h264" \
        -c:v libx264 -crf "$h264_crf" -preset slow -tune animation
fi
echo "[encode] done:"
ls -lh "$out_dir/${out_basename}"*
