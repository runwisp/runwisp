package station

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// The wire's container and HTTP specs differ from the daemon's own execution
// defs (a container's env is a map, it carries only the blocks to build, an
// HTTP body has no "none" kind), so those two convert here; the other spec
// types share the model's JSON.

// parseSpec reads a runwisp.v1 spec into an execution def.
func parseSpec(raw json.RawMessage) (model.ExecutionDef, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "container":
		var s protocol.ContainerSpec
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		switch {
		case s.Dockerfile != "" && (s.BaseImage != "" || len(s.Blocks) > 0):
			return nil, errors.New("a container spec takes either dockerfile or baseImage (with its blocks), not both")
		case s.Dockerfile == "" && s.BaseImage == "":
			return nil, errors.New("a container spec needs a dockerfile or a baseImage")
		}
		return containerDef(s), nil
	case "http":
		var s protocol.HTTPSpec
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return httpDef(s)
	}
	return model.ParseExecutionDef(raw)
}

// checkSpecEnums refuses an enum value this daemon doesn't know. Running with
// the default instead would quietly do something other than the station asked
// (an unknown envBase would inherit the daemon's whole env), and would keep a
// newer value from ever being added safely.
func checkSpecEnums(def model.ExecutionDef) error {
	switch d := def.(type) {
	case *model.ShellExecution:
		return knownEnum("envBase", protocol.EnvBase(d.EnvBase), protocol.EnvBaseValues)
	case *model.ComposeExecution:
		return cmp.Or(knownEnum("mode", protocol.ComposeMode(d.Mode), protocol.ComposeModeValues),
			knownEnum("pull", protocol.ComposePull(d.Pull), protocol.ComposePullValues))
	case *model.ContainerExecution:
		for _, p := range d.Ports {
			if err := knownEnum("port protocol", protocol.PortProtocol(p.Protocol), protocol.PortProtocolValues); err != nil {
				return err
			}
		}
	}
	return nil
}

// knownEnum refuses v unless it is empty (the default) or one of known. An
// unknown value is unsupported, not invalid: it is most likely one added to
// the protocol after this daemon was built.
func knownEnum[T ~string](field string, v T, known []T) error {
	if v == "" || slices.Contains(known, v) {
		return nil
	}
	return newError(protocol.ErrorCodeUnsupported, "unknown %s %q", field, v)
}

// marshalSpec writes an execution def as a runwisp.v1 spec.
func marshalSpec(def model.ExecutionDef) (json.RawMessage, error) {
	switch d := def.(type) {
	case *model.ContainerExecution:
		return json.Marshal(containerSpec(d))
	case *model.HTTPExecution:
		return json.Marshal(httpSpec(d))
	}
	return model.MarshalExecutionDef(def)
}

func containerDef(s protocol.ContainerSpec) *model.ContainerExecution {
	d := &model.ContainerExecution{Script: s.Script, BaseImage: s.BaseImage, Dockerfile: s.Dockerfile}
	for _, b := range s.Blocks {
		d.Blocks = append(d.Blocks, model.DockerfileBlock{Label: b.Label, Dockerfile: b.Dockerfile, Enabled: true})
	}
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		d.Env = append(d.Env, model.KeyValue{Key: k, Value: s.Env[k]})
	}
	for _, v := range s.Volumes {
		d.Volumes = append(d.Volumes, model.VolumeMount{Host: v.Host, Container: v.Container, ReadOnly: v.ReadOnly})
	}
	for _, p := range s.Ports {
		d.Ports = append(d.Ports, model.PortMapping{Host: p.Host, Container: p.Container, Protocol: string(p.Protocol)})
	}
	return d
}

func containerSpec(d *model.ContainerExecution) protocol.ContainerSpec {
	s := protocol.ContainerSpec{Type: "container", Script: d.Script, Dockerfile: d.Dockerfile}
	if d.Dockerfile == "" { // a raw Dockerfile replaces the image and blocks
		s.BaseImage = d.BaseImage
	}
	for _, b := range d.Blocks {
		if b.Enabled && d.Dockerfile == "" {
			s.Blocks = append(s.Blocks, protocol.DockerfileBlock{Label: b.Label, Dockerfile: b.Dockerfile})
		}
	}
	if len(d.Env) > 0 {
		s.Env = make(map[string]string, len(d.Env))
		for _, kv := range d.Env {
			s.Env[kv.Key] = kv.Value // a later entry wins, as in the run's env
		}
	}
	for _, v := range d.Volumes {
		s.Volumes = append(s.Volumes, protocol.VolumeMount{Host: v.Host, Container: v.Container, ReadOnly: v.ReadOnly})
	}
	for _, p := range d.Ports {
		s.Ports = append(s.Ports, protocol.PortMapping{Host: p.Host, Container: p.Container, Protocol: protocol.PortProtocol(p.Protocol)})
	}
	return s
}

// The model's form kind; the wire calls it form.
const modelFormKind = "formData"

func httpDef(s protocol.HTTPSpec) (*model.HTTPExecution, error) {
	d := &model.HTTPExecution{Method: s.Method, URL: s.URL, Headers: keyValues(s.Headers)}
	if b := s.Body; b != nil {
		switch b.Kind {
		case protocol.HTTPBodyKindJson:
			d.Body = &model.HTTPBody{Kind: "json", JSON: b.Json}
		case protocol.HTTPBodyKindForm:
			d.Body = &model.HTTPBody{Kind: modelFormKind, Fields: keyValues(b.Fields)}
		case "":
			return nil, errors.New("http body kind is required")
		default:
			return nil, newError(protocol.ErrorCodeUnsupported, "unknown http body kind %q", b.Kind)
		}
	}
	return d, nil
}

func httpSpec(d *model.HTTPExecution) protocol.HTTPSpec {
	s := protocol.HTTPSpec{Type: "http", Method: d.Method, URL: d.URL}
	for _, h := range d.Headers {
		s.Headers = append(s.Headers, protocol.KeyValue{Key: h.Key, Value: h.Value})
	}
	if b := d.Body; b != nil {
		switch b.Kind {
		case "json":
			s.Body = &protocol.HTTPBody{Kind: protocol.HTTPBodyKindJson, Json: b.JSON}
		case modelFormKind:
			s.Body = &protocol.HTTPBody{Kind: protocol.HTTPBodyKindForm}
			for _, f := range b.Fields {
				s.Body.Fields = append(s.Body.Fields, protocol.KeyValue{Key: f.Key, Value: f.Value})
			}
		}
	}
	return s
}

func keyValues(in []protocol.KeyValue) []model.KeyValue {
	var out []model.KeyValue
	for _, kv := range in {
		out = append(out, model.KeyValue{Key: kv.Key, Value: kv.Value})
	}
	return out
}
