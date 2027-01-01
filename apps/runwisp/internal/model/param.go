// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// ParamKind is how a parameter reaches the run, named after its TOML key.
type ParamKind string

const (
	ParamEnv ParamKind = "env"
	ParamArg ParamKind = "arg"
	// ParamOption appends `--name value`, or `--name=value` when its key ends in
	// `=`.
	ParamOption ParamKind = "option"
	ParamFlag   ParamKind = "flag"
)

// Param value types. ParamFlag implies boolean, a non-empty Choices an enum.
const (
	ParamTypeString = "string"
	ParamTypeNumber = "number"
)

// EnvMaxValueLen caps one env or parameter value, well below Linux's 128 KiB
// limit for a single string. The config package uses it for env maps too.
const EnvMaxValueLen = 32 * 1024

// TaskParam declares one parameter, from runwisp.toml only.
type TaskParam struct {
	Kind ParamKind `json:"kind" enum:"env,arg,option,flag" doc:"How the parameter renders into the run"`
	// Key identifies the parameter: env name, positional label, or the literal
	// option or flag token (e.g. "--force").
	Key         string   `json:"key" doc:"Canonical parameter key (env name, positional label, or option/flag token)"`
	Type        string   `json:"type,omitempty" enum:"string,number" doc:"Value type; defaults to string"`
	Default     *string  `json:"default,omitempty" doc:"Default value used by scheduled runs and pre-filled in manual forms"`
	Required    bool     `json:"required,omitempty" doc:"Whether a manual trigger must supply a value"`
	Choices     []string `json:"choices,omitempty" doc:"Allowed values; renders as a dropdown"`
	AllowCustom bool     `json:"allowCustom,omitempty" doc:"When choices is set, allow values outside the list"`
	Description string   `json:"description,omitempty" doc:"Help text shown under the field"`
}

func unknownParamError(key string, params []TaskParam) error {
	if len(params) == 0 {
		return fmt.Errorf("unknown parameter %q: the task takes none", key)
	}
	names := make([]string, len(params))
	for i, p := range params {
		names[i] = p.Key
	}
	return fmt.Errorf("unknown parameter %q: the task takes %s", key, strings.Join(names, ", "))
}

// ResolveParamValues validates the supplied values, applies defaults and returns
// the map to store with the run. A key can be in three states:
//
//   - absent: use the declared default. A scheduled run passes nil.
//   - nil: leave the parameter out, default or not. An error if it is required.
//   - a value, the empty string included: pass exactly that.
//
// Flags always resolve to "true" or "false". A value parameter that ends up
// without a value has no key, so the history shows only what took effect.
func ResolveParamValues(params []TaskParam, supplied map[string]*string) (map[string]string, error) {
	byKey := make(map[string]TaskParam, len(params))
	for _, p := range params {
		byKey[p.Key] = p
	}
	for key := range supplied {
		if _, ok := byKey[key]; !ok {
			return nil, unknownParamError(key, params)
		}
	}

	resolved := make(map[string]string, len(params))
	for _, p := range params {
		raw, given := supplied[p.Key]
		val, present, err := resolveParam(p, raw, given)
		if err != nil {
			return nil, err
		}
		if present {
			resolved[p.Key] = val
		}
	}
	return resolved, nil
}

// resolveParam resolves one parameter. present says whether it belongs in the
// map; given says whether the key was supplied at all.
func resolveParam(p TaskParam, raw *string, given bool) (value string, present bool, err error) {
	if p.Kind == ParamFlag {
		val, err := resolveFlagValue(p, raw)
		if err != nil {
			return "", false, err
		}
		return val, true, nil
	}
	if given && raw == nil {
		if p.Required {
			return "", false, fmt.Errorf("parameter %q is required", p.Key)
		}
		return "", false, nil
	}
	if !given {
		if p.Default != nil {
			return *p.Default, true, nil
		}
		if p.Required {
			return "", false, fmt.Errorf("parameter %q is required", p.Key)
		}
		return "", false, nil
	}
	if err := validateParamValue(p, *raw); err != nil {
		return "", false, err
	}
	return *raw, true, nil
}

// resolveFlagValue returns "true" or "false". nil means "not supplied": a flag
// can't be omitted.
func resolveFlagValue(p TaskParam, raw *string) (string, error) {
	if raw == nil {
		if p.Default != nil {
			return *p.Default, nil
		}
		return "false", nil
	}
	b, err := strconv.ParseBool(*raw)
	if err != nil {
		return "", fmt.Errorf("parameter %q expects a boolean, got %q", p.Key, *raw)
	}
	return strconv.FormatBool(b), nil
}

// validateParamValue applies the NUL and length checks declared defaults get at
// config load, so a supplied value can't slip past them into a failed spawn.
func validateParamValue(p TaskParam, value string) error {
	if strings.ContainsRune(value, 0) {
		return fmt.Errorf("parameter %q value contains a NUL byte", p.Key)
	}
	if len(value) > EnvMaxValueLen {
		return fmt.Errorf("parameter %q value is %d bytes; cap is %d", p.Key, len(value), EnvMaxValueLen)
	}
	if len(p.Choices) > 0 && !p.AllowCustom {
		if slices.Contains(p.Choices, value) {
			return nil
		}
		return fmt.Errorf("parameter %q value %q is not one of %s", p.Key, value, strings.Join(p.Choices, ", "))
	}
	if p.Type == ParamTypeNumber {
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return fmt.Errorf("parameter %q expects a number, got %q", p.Key, value)
		}
	}
	return nil
}

// SuppliedFromResolved turns a run's resolved values into supplied ones, to run
// it again exactly. A parameter missing there becomes an explicit nil, or an
// omitted one would get its default back. nil (no params) stays nil.
func SuppliedFromResolved(params []TaskParam, resolved map[string]string) map[string]*string {
	if resolved == nil {
		return nil
	}
	out := make(map[string]*string, len(params))
	for _, p := range params {
		if v, ok := resolved[p.Key]; ok {
			out[p.Key] = &v
		} else {
			out[p.Key] = nil // explicit omit
		}
	}
	return out
}

// PointerValues is for callers that can't express an explicit nil (the station
// protocol); there an absent key means the default.
func PointerValues(m map[string]string) map[string]*string {
	if m == nil {
		return nil
	}
	out := make(map[string]*string, len(m))
	for k, v := range m {
		out[k] = &v
	}
	return out
}

// EnvOverlay is what a run adds to the inherited environment: env, then secrets,
// then env parameters.
func (t *Task) EnvOverlay(params map[string]string) map[string]string {
	env := map[string]string{}
	maps.Copy(env, t.Env)
	maps.Copy(env, t.Secrets)
	maps.Copy(env, ParamEnvLayer(t.Parameters, params))
	return env
}

func ParamEnvLayer(params []TaskParam, resolved map[string]string) map[string]string {
	var out map[string]string
	for _, p := range params {
		if p.Kind != ParamEnv {
			continue
		}
		if v, ok := resolved[p.Key]; ok {
			if out == nil {
				out = make(map[string]string)
			}
			out[p.Key] = v
		}
	}
	return out
}

// ParamArgTokens returns the arg, option and flag parameters as argv, in
// declaration order. They are not quoted: whoever puts them into script text must
// do that (shellargs.Append).
func ParamArgTokens(params []TaskParam, resolved map[string]string) []string {
	var tokens []string
	for _, p := range params {
		switch p.Kind {
		case ParamArg:
			if v, ok := resolved[p.Key]; ok {
				tokens = append(tokens, v)
			}
		case ParamOption:
			if v, ok := resolved[p.Key]; ok {
				tokens = append(tokens, optionTokens(p.Key, v)...)
			}
		case ParamFlag:
			if resolved[p.Key] == "true" {
				tokens = append(tokens, p.Key)
			}
		}
	}
	return tokens
}

func optionTokens(key, v string) []string {
	if strings.HasSuffix(key, "=") {
		return []string{key + v}
	}
	return []string{key, v}
}
