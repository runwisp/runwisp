// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"sync"
)

// Source is where a daemon's config comes from. Boot and every reload load it
// through here, so the two take the same steps.
type Source interface {
	// Path is the root config's location, or the file an app's document stands
	// in for.
	Path() string
	Load() (*Config, error)
}

type FileSource string

func (s FileSource) Path() string { return string(s) }

func (s FileSource) Load() (*Config, error) {
	cfg, err := Load(string(s))
	if err != nil {
		return nil, err
	}
	// A root daemon executes whatever the config says.
	if err := AssertPrivilegedConfigTrust(cfg, string(s)); err != nil {
		return nil, err
	}
	return cfg, ApplyDaemonEnv(cfg)
}

// DocumentSource is the JSON config of an attached app. A document set here
// takes effect at the next Load; one a reload rejected stays current until the
// app sends another.
type DocumentSource struct {
	path string

	mu  sync.Mutex
	doc []byte
}

// NewDocumentSource returns a source whose document stands in for path.
func NewDocumentSource(path string, doc []byte) *DocumentSource {
	return &DocumentSource{path: path, doc: doc}
}

func (s *DocumentSource) Path() string { return s.path }

func (s *DocumentSource) Set(doc []byte) {
	s.mu.Lock()
	s.doc = doc
	s.mu.Unlock()
}

func (s *DocumentSource) Load() (*Config, error) {
	s.mu.Lock()
	doc := s.doc
	s.mu.Unlock()
	cfg, err := LoadDocument(s.path, doc)
	if err != nil {
		return nil, err
	}
	// The document itself comes over the owner-only local socket and is
	// trusted. The files it includes are read from disk, so they are checked.
	if err := assertIncludesTrusted(cfg, os.Geteuid()); err != nil {
		return nil, err
	}
	return cfg, ApplyDaemonEnv(cfg)
}
