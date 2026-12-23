// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package account looks up users and groups the way the rest of the machine
// does, NSS included.
//
// RunWisp ships built with CGO_ENABLED=0, and there os/user reads only
// /etc/passwd and /etc/group. An account from LDAP, SSSD or systemd-userdb
// then doesn't exist, although cron runs its jobs just fine. So a miss is asked
// again through getent(1), which is part of libc on every glibc distro. A box
// without getent keeps os/user's answer.
//
// Deciding whether a job may run and becoming the account to run it must give
// the same answer, so importer, config and executor all go through here.
package account

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"os/user"
	"strings"
	"time"
)

// nssTimeout bounds one getent or id call: a directory server that is down must
// not hang a config load or a run.
const nssTimeout = 5 * time.Second

// nssCommand runs one NSS query and returns its stdout. A package var so a test
// can describe a machine with a directory service. Never assigned outside tests.
var nssCommand = func(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nssTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err
}

// Exists reports whether name is an account on this machine. When the directory
// service can't answer, it says yes: a run that then fails with the lookup error
// is visible, a job dropped as "no such account" may not be.
func Exists(name string) bool {
	if name == "" {
		return false
	}
	_, err := Lookup(name)
	_, unknown := errors.AsType[user.UnknownUserError](err)
	return !unknown
}

// Lookup is user.Lookup with NSS accounts included. It returns
// user.UnknownUserError only when there really is no such account.
func Lookup(name string) (*user.User, error) {
	u, err := user.Lookup(name)
	if _, unknown := errors.AsType[user.UnknownUserError](err); !unknown {
		return u, err
	}
	// getent also takes a uid as the key, so only an entry of that name counts.
	return nssUser(name, err, func(u *user.User) bool { return u.Username == name })
}

// LookupID is user.LookupId with NSS accounts included.
func LookupID(uid string) (*user.User, error) {
	u, err := user.LookupId(uid)
	if _, unknown := errors.AsType[user.UnknownUserIdError](err); !unknown {
		return u, err
	}
	return nssUser(uid, err, func(u *user.User) bool { return u.Uid == uid })
}

// LookupGroup is user.LookupGroup with NSS groups included.
func LookupGroup(name string) (*user.Group, error) {
	g, err := user.LookupGroup(name)
	if _, unknown := errors.AsType[user.UnknownGroupError](err); !unknown {
		return g, err
	}
	f, nssErr := getent("group", name, 3)
	switch {
	case nssErr != nil:
		return nil, nssErr
	case f != nil && f[0] == name:
		return &user.Group{Name: f[0], Gid: f[2]}, nil
	}
	return nil, err
}

// GroupIDs is u.GroupIds with NSS groups included for an account os/user
// can't see.
func GroupIDs(u *user.User) ([]string, error) {
	if _, err := user.Lookup(u.Username); err == nil {
		return u.GroupIds()
	}
	out, err := nssCommand("id", "-G", "--", u.Username)
	if err != nil {
		return nil, fmt.Errorf("id -G %s: %w", u.Username, err)
	}
	return strings.Fields(out), nil
}

// nssUser asks getent for key and returns the entry if match accepts it, or
// notFound.
func nssUser(key string, notFound error, match func(*user.User) bool) (*user.User, error) {
	f, err := getent("passwd", key, 7)
	if err != nil {
		return nil, err
	}
	if f != nil {
		if u := (&user.User{Username: f[0], Uid: f[2], Gid: f[3], Name: f[4], HomeDir: f[5]}); match(u) {
			return u, nil
		}
	}
	return nil, notFound
}

// getentNotFound is getent's exit code for a key that isn't in the database.
const getentNotFound = 2

// getent returns the colon-separated fields of one database entry. It returns
// nil fields when there is none, or no getent here; an error means the lookup
// itself failed and says nothing about the key.
func getent(database, key string, minFields int) ([]string, error) {
	if key == "" || strings.HasPrefix(key, "-") {
		return nil, nil // never a flag
	}
	out, err := nssCommand("getent", database, key)
	if exit, ok := errors.AsType[*exec.ExitError](err); errors.Is(err, exec.ErrNotFound) || ok && exit.ExitCode() == getentNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getent %s %s: %w", database, key, err)
	}
	line, _, _ := strings.Cut(out, "\n")
	fields := strings.Split(line, ":")
	if len(fields) < minFields {
		return nil, nil
	}
	return fields, nil
}
