// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"strconv"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// paramWire is one [tasks.*.params] entry. Exactly one of env/arg/option/flag
// names its kind and key.
type paramWire struct {
	Env    string `toml:"env,omitempty"`
	Arg    string `toml:"arg,omitempty"`
	Option string `toml:"option,omitempty"`
	Flag   string `toml:"flag,omitempty"`

	// expand:"-" because the expander can't write through an `any`, so ${VAR}
	// does not work in a param default.
	Default     any      `toml:"default,omitempty" expand:"-"`
	Required    bool     `toml:"required,omitempty"`
	Type        string   `toml:"type,omitempty"`
	Choices     []string `toml:"choices,omitempty"`
	AllowCustom bool     `toml:"allow_custom,omitempty"`
	Description string   `toml:"description,omitempty"`
}

// toTaskParams derives Kind and Key and canonicalises the default. The other
// rules live in validateTaskParams.
func toTaskParams(params []paramWire, taskName string) ([]model.TaskParam, error) {
	if len(params) == 0 {
		return nil, nil
	}
	out := make([]model.TaskParam, 0, len(params))
	for i, w := range params {
		kind, key, err := w.identity()
		if err != nil {
			return nil, fmt.Errorf("invalid params[%d] for task %q: %w", i, taskName, err)
		}
		def, err := canonicalizeParamDefault(w.Default)
		if err != nil {
			return nil, fmt.Errorf("invalid params[%d] (%s) for task %q: %w", i, key, taskName, err)
		}
		// Every consumer compares a flag default with exactly "true", so "1" or
		// "TRUE" would read as off.
		if kind == model.ParamFlag && def != nil {
			b, perr := strconv.ParseBool(*def)
			if perr != nil {
				return nil, fmt.Errorf("invalid params[%d] (%s) for task %q: flag default %q must be a boolean", i, key, taskName, *def)
			}
			canon := strconv.FormatBool(b)
			def = &canon
		}
		out = append(out, model.TaskParam{
			Kind:        kind,
			Key:         key,
			Type:        w.Type,
			Default:     def,
			Required:    w.Required,
			Choices:     w.Choices,
			AllowCustom: w.AllowCustom,
			Description: w.Description,
		})
	}
	return out, nil
}

// identity requires exactly one of env/arg/option/flag.
func (w *paramWire) identity() (model.ParamKind, string, error) {
	type identity struct {
		kind model.ParamKind
		key  string
	}
	candidates := []identity{
		{model.ParamEnv, w.Env},
		{model.ParamArg, w.Arg},
		{model.ParamOption, w.Option},
		{model.ParamFlag, w.Flag},
	}
	var set identity
	n := 0
	for _, c := range candidates {
		if c.key != "" {
			set = c
			n++
		}
	}
	if n != 1 {
		return "", "", fmt.Errorf("each param must set exactly one of env/arg/option/flag")
	}
	return set.kind, set.key, nil
}

// canonicalizeParamDefault returns nil when no default is declared.
func canonicalizeParamDefault(v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	var s string
	switch t := v.(type) {
	case string:
		s = t
	case bool:
		s = strconv.FormatBool(t)
	case int64:
		s = strconv.FormatInt(t, 10)
	case float64:
		// 'f' rather than 'g', so the program gets plain digits and not "1e+21".
		s = strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return nil, fmt.Errorf("default must be a string, number, or bool")
	}
	return &s, nil
}
