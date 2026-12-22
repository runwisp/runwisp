#!/bin/sh
# SPDX-FileCopyrightText: PoppyCake, s.r.o.
# SPDX-License-Identifier: GPL-3.0-or-later
#
# The demo's stand-in for the Claude Code CLI, so a demo never starts the real
# one. Each start plays one recorded turn in the CLI's stream-json protocol.

# pace waits the given milliseconds. While the demo's history is seeded it moves
# the run's virtual clock instead (see seed.go).
ms=0
[ -z "$DEMO_SEED_CLOCK" ] || ms=$(cat "$DEMO_SEED_CLOCK")
pace() {
  if [ -z "$DEMO_SEED_CLOCK" ]; then
    sleep "$(($1 / 1000)).$(printf %03d $(($1 % 1000)))"
    return
  fi
  ms=$((ms + $1))
  echo "$ms" >"$DEMO_SEED_CLOCK"
}

# settle lets the reader of a seeded run see the clock as it was at the last line.
settle() { [ -z "$DEMO_SEED_CLOCK" ] || sleep 0.01; }

# The arguments below are JSON already: \n and \" are written out.
tool() { # milliseconds, name, input, output
  n=$((n + 1))
  printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t'$n'","name":"'"$2"'","input":'"$3"'}]}}'
  settle
  pace "$1"
  printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t'$n'","content":"'"$4"'"}]}}'
  settle
  pace 900
}

say() { # the text, in the pieces it arrives in
  printf '%s\n' '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m"}}}' \
    '{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}'
  for piece in "$@"; do
    printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"text":"'"$piece"'"}}}'
    pace 350
  done
  printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_stop","index":0}}'
}

read -r message
echo '{"type":"system","subtype":"init","session_id":"demo"}'
pace 1200
case "$message" in
*command_result*)
  tool 400 Bash '{"command":"grep -c '"'renderer timed out'"' worker.log"}' '21'
  tool 300 Bash '{"command":"git log --oneline -4 -- worker/pdf"}' \
    '9e1c2ab Embed all note fonts in exports\n4d07f15 Print page numbers\nb83c6e0 Keep table borders in exports\n17aa92d Update Chromium'
  tool 200 Read '{"file_path":"worker/pdf/render.ts"}' \
    'const fonts = await loadFonts(allFonts);\nconst page = await browser.newPage();\nawait page.setContent(html(note, fonts), { timeout: 30_000 });'
  say 'Most of these errors are PDF exports that take longer than the ' 'renderer is allowed to.' \
    '\n\n**Cause:** since `9e1c2ab`, every export embeds all 64 fonts. ' 'Long notes now need more than the 30 seconds they get.' \
    '\n\n**Fix:** embed only the fonts the note uses, in `worker/pdf/render.ts`:' \
    '\n\n```ts\nconst fonts = await loadFonts(fontsUsedIn(note));\n```' \
    '\n\nThe Redis errors all come from one restart at 02:10, ' 'so there is nothing to fix.'
  ;;
*'raise the timeout'*)
  tool 300 Bash '{"command":"grep -rn 30_000 worker/pdf"}' 'worker/pdf/render.ts:41: await page.setContent(html(note, fonts), { timeout: 30_000 });'
  say 'Yes. Set it to `60_000` in `worker/pdf/render.ts:41`. ' 'The worker kills a job only after 5 minutes, ' 'so nothing else has to change.'
  ;;
*)
  say 'This is the demo, so nobody reads your message: ' 'a small script answers in place of a real agent.' \
    '\n\nIn your own RunWisp, a reply goes to Claude Code or Codex, ' 'which goes on where it stopped.'
  ;;
esac
echo '{"type":"result","is_error":false,"session_id":"demo"}'
