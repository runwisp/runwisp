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
	switch {
	case err != nil:
		return written
	case ms%1000 == 0:
		return strconv.Itoa(ms/1000) + "s"
	default:
		return written + "ms"
	}
}

// pm2Size turns the bytes in a process list back into what the user wrote.
func pm2Size(written string) string {
	n, err := strconv.ParseInt(written, 10, 64)
	if err != nil || n%(1<<20) != 0 {
		return written
	}
	return strconv.FormatInt(n>>20, 10) + "M"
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
		case !ok || !envName.MatchString(k) || strings.ContainsRune(s, 0):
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

func dropPM2SessionEnv(env map[string]string, appName string) {
	maps.DeleteFunc(env, func(k, v string) bool {
		return pm2SessionEnv[k] || k == appName && v == "{}" ||
			strings.HasPrefix(k, "SSH_") || strings.HasPrefix(k, "XDG_") || strings.HasPrefix(k, "SUDO_") ||
			strings.HasPrefix(k, "TERM_") || strings.HasPrefix(k, "NVM_")
	})
}
