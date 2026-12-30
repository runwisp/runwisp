// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"os"
	"reflect"
	"strings"
)

// UnsetEnvError is a ${VAR} this process has no value for. The daemon may well
// have one.
type UnsetEnvError struct{ msg string }

func (e *UnsetEnvError) Error() string { return e.msg }

// expandConfig substitutes ${VAR} and ${file:path} in every string value of the
// decoded wire config, in place. Rules:
//   - An unset variable or unreadable file is a hard error; a set but empty
//     variable substitutes "".
//   - File content is trimmed. Relative paths resolve against baseDir.
//   - $${ escapes to a literal ${. Any other $ passes through.
//   - Fields tagged expand:"-" (`run`) are skipped: the shell expands those.
//   - A `prompt` keeps ${NAME} for the task's own env parameters.
//   - Map keys are never substituted.
func expandConfig(raw *tomlConfig, baseDir string, lookupEnv func(string) (string, bool)) error {
	e := &expander{baseDir: baseDir, lookupEnv: lookupEnv}
	if err := e.walkValue(reflect.ValueOf(raw).Elem(), ""); err != nil {
		return err
	}
	for name, task := range raw.Tasks {
		if err := e.expandPrompt(task, "tasks."+name+".prompt"); err != nil {
			return err
		}
	}
	return nil
}

// expandPrompt leaves the task's env parameters for the run to fill in.
func (e *expander) expandPrompt(task *taskWire, path string) (err error) {
	params, unknown := task.envParams(), ""
	prompt := expander{baseDir: e.baseDir, lookupEnv: func(name string) (string, bool) {
		if params[name] {
			return "${" + name + "}", true
		}
		value, ok := e.lookupEnv(name)
		if !ok {
			unknown = name
		}
		return value, ok
	}}
	task.Prompt, err = prompt.substitute(task.Prompt, path)
	if unknown != "" {
		return &UnsetEnvError{fmt.Sprintf("%s: ${%s} is neither an env parameter of this task nor a set environment variable", path, unknown)}
	}
	return err
}

// withHostname makes ${HOSTNAME} always resolve. Most shells set it without
// exporting it, and service managers never set it.
func withHostname(lookupEnv func(string) (string, bool), hostname func() (string, error)) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if v, ok := lookupEnv(name); ok || name != "HOSTNAME" {
			return v, ok
		}
		h, err := hostname()
		return h, err == nil
	}
}

type expander struct {
	baseDir   string
	lookupEnv func(string) (string, bool)
}

// walkValue needs a settable v; map and interface values aren't, so those go
// through walkCopy.
func (e *expander) walkValue(v reflect.Value, path string) error {
	switch v.Kind() {
	case reflect.String:
		s, err := e.substitute(v.String(), path)
		if err != nil {
			return err
		}
		v.SetString(s)
	case reflect.Pointer:
		if !v.IsNil() {
			return e.walkValue(v.Elem(), path)
		}
	case reflect.Interface:
		// Free-form [compose.<alias>] blocks decode to map[string]any.
		if !v.IsNil() {
			elem, err := e.walkCopy(v.Elem(), path)
			if err != nil {
				return err
			}
			v.Set(elem)
		}
	case reflect.Struct:
		return e.walkStruct(v, path)
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if err := e.walkValue(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		return e.walkMap(v, path)
	default:
	}
	return nil
}

func (e *expander) walkStruct(v reflect.Value, path string) error {
	t := v.Type()
	for i := 0; i < v.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			// Skip unexported fields, except embedded structs: their exported
			// sub-fields are still settable.
			if !f.Anonymous || v.Field(i).Kind() != reflect.Struct {
				continue
			}
		}
		if f.Tag.Get("expand") == "-" {
			continue
		}
		fieldPath := path
		if !f.Anonymous {
			// Embedded fields are keys of the outer table, so they don't extend the
			// path.
			fieldPath = joinPath(path, tomlFieldName(f))
		}
		if err := e.walkValue(v.Field(i), fieldPath); err != nil {
			return err
		}
	}
	return nil
}

// walkMap never touches keys: env, task and service names stay literal.
func (e *expander) walkMap(m reflect.Value, path string) error {
	for _, key := range m.MapKeys() {
		val, err := e.walkCopy(m.MapIndex(key), joinPath(path, fmt.Sprintf("%v", key.Interface())))
		if err != nil {
			return err
		}
		m.SetMapIndex(key, val)
	}
	return nil
}

func (e *expander) walkCopy(v reflect.Value, path string) (reflect.Value, error) {
	c := reflect.New(v.Type()).Elem()
	c.Set(v)
	return c, e.walkValue(c, path)
}

// substitute scans s once, left to right. An unterminated ${ is an error.
func (e *expander) substitute(s, path string) (string, error) {
	if !strings.Contains(s, "$") {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, "$${"):
			b.WriteString("${")
			i += 3
		case strings.HasPrefix(rest, "${"):
			end := strings.IndexByte(rest[2:], '}')
			if end < 0 {
				return "", fmt.Errorf("%s: unterminated ${ in %q", path, s)
			}
			value, err := e.resolveRef(rest[2:2+end], path)
			if err != nil {
				return "", err
			}
			b.WriteString(value)
			i += 2 + end + 1
		default:
			b.WriteByte('$')
			i++
		}
	}
	return b.String(), nil
}

// resolveRef resolves the inside of one ${...}: "file:path" or a variable name.
func (e *expander) resolveRef(ref, path string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("%s: empty ${} substitution", path)
	}
	if filePath, ok := strings.CutPrefix(ref, "file:"); ok {
		if filePath == "" {
			return "", fmt.Errorf("%s: ${file:} has no path", path)
		}
		resolved, err := resolvePath(e.baseDir, filePath)
		if err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		content, err := os.ReadFile(resolved)
		if err != nil {
			return "", fmt.Errorf("%s: read ${file:%s}: %w", path, filePath, err)
		}
		return strings.TrimSpace(string(content)), nil
	}
	value, ok := e.lookupEnv(ref)
	if !ok {
		return "", &UnsetEnvError{fmt.Sprintf("%s: environment variable %s is not set", path, ref)}
	}
	return value, nil
}

func tomlFieldName(f reflect.StructField) string {
	return cmp.Or(tomlTagName(f), f.Name)
}

func joinPath(base, elem string) string {
	if base == "" {
		return elem
	}
	return base + "." + elem
}
