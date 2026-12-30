// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

func notePM2Unreadable(ref itemRef, key, value string) {
	ref.note(NoteKeyUnreadable, key+" = "+value+" isn't a value RunWisp can read, so the setting was dropped.")
}

var pm2Time = regexp.MustCompile(`^\d+[hms]?$`)

// duration reads PM2's milliseconds, or a string like "10s". "" when unset or 0,
// where PM2 uses its default.
func (a *pm2App) duration(key string, ref itemRef) string {
	written := a.text(key)
	if written == "" || written == "0" {
		return ""
	}
	if !pm2Time.MatchString(written) {
		notePM2Unreadable(ref, key, written)
		return ""
	}
	ms, err := strconv.Atoi(written)
	if err != nil {
		if !strings.ContainsAny(written, "hms") {
			notePM2Unreadable(ref, key, written)
			return ""
		}
		unit := map[byte]time.Duration{'h': time.Hour, 'm': time.Minute, 's': time.Second}[written[len(written)-1]]
		n, _ := strconv.Atoi(written[:len(written)-1])
		if n > int(maxDuration/unit) {
			notePM2Unreadable(ref, key, written)
			return ""
		}
		return written
	}
	switch {
	case ms > int(maxDuration/time.Millisecond):
		notePM2Unreadable(ref, key, written)
		return ""
	case ms%1000 == 0:
		return strconv.Itoa(ms/1000) + "s"
	default:
		return written + "ms"
	}
}

const jsonString = `(?s)("(?:\\.|[^"\\])*"?|'(?:\\.|[^'\\])*'?)|`

var (
	jsonComment       = regexp.MustCompile(jsonString + `//[^\n]*|/\*.*?(?:\*/|\z)`)
	jsonTrailingComma = regexp.MustCompile(jsonString + `,\s*([}\]])`)
)

// stripJSONComments blanks // and /* */ comments and drops trailing commas,
// outside strings.
func stripJSONComments(data []byte) []byte {
	return jsonTrailingComma.ReplaceAll(jsonComment.ReplaceAll(data, []byte("$1 ")), []byte("$1$2"))
}

var pm2Size = regexp.MustCompile(`^([0-9]+)([KMG]?)$`)

// size reads a memory option, which is bytes or a number with a unit. "" is unset,
// or not a limit max_memory takes.
func (a *pm2App) size(key string, ref itemRef) string {
	written := a.text(key)
	if written == "" || written == "0" {
		return ""
	}
	var bytes int64
	m := pm2Size.FindStringSubmatch(written)
	if m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		if unit := map[string]int64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30}[m[2]]; n <= 1<<50/unit {
			bytes = n * unit
		}
	}
	switch {
	case bytes < 1<<20:
		notePM2Unreadable(ref, key, written)
		return ""
	case m[2] != "":
		return strings.ToLower(written) + "b"
	case bytes%(1<<20) == 0: // a process list has what the user wrote in bytes
		return strconv.FormatInt(bytes>>20, 10) + "mb"
	default:
		return written
	}
}

// pm2Truthy mirrors JavaScript, except that an empty list or object and the
// string "false" are off too.
func pm2Truthy(v any) bool {
	switch v := v.(type) {
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	s, _ := pm2Text(v)
	return s != "" && s != "false" && s != "0"
}

// pm2Text renders a scalar; ok is false for null, a list or an object.
func pm2Text(v any) (s string, ok bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case float64: // from YAML; %v would print 1e+06
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case json.Number, bool, int, int64, uint64:
		return fmt.Sprint(v), true
	}
	return "", false
}

// pm2ArgWords is the pattern PM2 itself splits an args string with.
var pm2ArgWords = regexp.MustCompile(`[^\s"'=]+="[^"]*"|[^\s"'=]+='[^']*'|"([^"]*)"|'([^']*)'|\S+`)

// pm2Words reads args or node_args, a list or one string.
func pm2Words(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, e := range list {
			if s, ok := pm2Text(e); ok {
				out = append(out, s)
			}
		}
		return out
	}
	s, _ := pm2Text(v)
	for _, w := range pm2ArgWords.FindAllString(s, -1) {
		if w = textutil.TrimMatchedQuotes(w); strings.TrimSpace(w) != "" {
			out = append(out, w)
		}
	}
	return out
}

// envName is the variable name config accepts. A shell environment holds others,
// such as bash's exported functions.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envFits reports whether config accepts the variable.
func envFits(name, value string) bool {
	return envName.MatchString(name) && !strings.ContainsRune(value, 0) && len(value) <= model.EnvMaxValueLen
}

func pm2Env(v any) (env map[string]string, bad []string) {
	env = map[string]string{}
	vars, isMap := v.(map[string]any)
	if v != nil && !isMap {
		return env, []string{"env"}
	}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		s, ok := pm2Text(vars[k])
		switch {
		case vars[k] == nil: // PM2 doesn't pass a null on
		case !ok || !envFits(k, s):
			bad = append(bad, k)
		default:
			env[k] = s
		}
	}
	return env, bad
}

// pm2SessionEnv is what a login shell or PM2 itself puts in the environment.
// PATH, LANG and HOSTNAME stay: apps depend on them, and an nvm node is found
// only through PATH.
var pm2SessionEnv = textSet("PWD", "OLDPWD", "SHLVL", "_", "HOME", "USER", "LOGNAME", "SHELL", "MAIL", "TERM",
	"COLORTERM", "LS_COLORS", "LESSOPEN", "LESSCLOSE", "MOTD_SHOWN", "DISPLAY", "WAYLAND_DISPLAY",
	"DBUS_SESSION_BUS_ADDRESS", "TMUX", "TMUX_PANE", "STY", "WINDOWID", "container",
	"INVOCATION_ID", "JOURNAL_STREAM", "NOTIFY_SOCKET", "MANAGERPID", "SYSTEMD_EXEC_PID",
	"PM2_HOME", "PM2_USAGE", "PM2_INTERACTOR_PROCESSING", "PM2_JSON_PROCESSING", "PM2_PROGRAMMATIC",
	"NODE_APP_INSTANCE", "NODE_CHANNEL_FD", "NODE_UNIQUE_ID", "unique_id", "pm_id")

// dropPM2Marker removes the entry PM2 adds to an app's env under the app's own
// name, an empty object. It isn't a variable of the app.
func dropPM2Marker(vars map[string]any, appName string) {
	if m, isMap := vars[appName].(map[string]any); isMap && len(m) == 0 || vars[appName] == "{}" {
		delete(vars, appName)
	}
}

func dropPM2SessionEnv(env map[string]string) {
	maps.DeleteFunc(env, func(k, _ string) bool {
		return pm2SessionEnv[k] ||
			strings.HasPrefix(k, "SSH_") || strings.HasPrefix(k, "XDG_") || strings.HasPrefix(k, "SUDO_") ||
			strings.HasPrefix(k, "TERM_") || strings.HasPrefix(k, "NVM_")
	})
}
