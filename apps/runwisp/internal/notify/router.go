// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notify

// Rule sends matching events to a list of channel IDs. Unknown IDs are skipped;
// config load validates them.
type Rule struct {
	Match     Predicate
	ActionIDs []string
}

type Router struct {
	rules    []Rule
	channels map[string]Channel
}

func NewRouter(rules []Rule, channels map[string]Channel) *Router {
	return &Router{rules: rules, channels: channels}
}

// Route returns each channel with a matching rule once. notify.delivery_failed
// never gets here: it goes straight to the in-app channel, which prevents
// cycles.
func (r *Router) Route(ev *Event) []Channel {
	seen := make(map[string]struct{}, len(r.rules))
	out := make([]Channel, 0, len(r.rules))
	for _, rule := range r.rules {
		if rule.Match == nil || !rule.Match(ev) {
			continue
		}
		for _, id := range rule.ActionIDs {
			if _, dup := seen[id]; dup {
				continue
			}
			c, ok := r.channels[id]
			if !ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}
