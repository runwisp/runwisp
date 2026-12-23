// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"fmt"
	"os/user"
	"strconv"
	"syscall"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// runAs is a resolved run-as identity: the process credential, and the HOME,
// USER and LOGNAME seeded beneath the task's own env.
type runAs struct {
	cred     *syscall.Credential
	identity []string
	// home expands a working_dir of `~`. Empty for a bare numeric uid with no
	// account.
	home string
	// name is the account name, for messages.
	name string
}

// resolveRunAs resolves a `user` or `user:group` spec; digits are a numeric id.
// It happens at run time because the account may not exist at config load. Any
// error must fail the start, never fall back to the daemon's own uid.
func resolveRunAs(spec string) (*runAs, error) {
	userPart, groupPart, err := model.ParseRunUserSpec(spec)
	if err != nil {
		return nil, err
	}
	if userPart == "" {
		return nil, nil
	}

	ru, err := lookupRunAsUser(userPart)
	if err != nil {
		return nil, err
	}

	gid, gidKnown := ru.gid, ru.gidKnown
	if groupPart != "" {
		gid, err = lookupRunAsGid(groupPart)
		if err != nil {
			return nil, err
		}
		gidKnown = true
	}
	if !gidKnown {
		return nil, fmt.Errorf("numeric uid %q has no account entry; give an explicit group, e.g. %q", userPart, userPart+":"+userPart)
	}

	cred := &syscall.Credential{Uid: ru.uid, Gid: gid}
	if err := applySupplementaryGroups(cred, ru.entry, userPart); err != nil {
		return nil, err
	}

	return &runAs{cred: cred, identity: identityEnv(ru.username, ru.home), home: ru.home, name: ru.username}, nil
}

// resolvedUser is the run-as user. entry is nil for a bare numeric uid with no
// account, and gidKnown is then false unless the spec names a group.
type resolvedUser struct {
	uid      uint32
	gid      uint32
	gidKnown bool
	username string
	home     string
	entry    *user.User
}

func lookupRunAsUser(part string) (resolvedUser, error) {
	if isAllDigits(part) {
		entry, err := account.LookupID(part)
		if err != nil {
			// No account for this uid: the caller requires an explicit group.
			n, convErr := strconv.ParseUint(part, 10, 32)
			if convErr != nil {
				return resolvedUser{}, fmt.Errorf("invalid numeric uid %q: %w", part, convErr)
			}
			return resolvedUser{uid: uint32(n), username: part}, nil
		}
		return userFromEntry(entry)
	}
	entry, err := account.Lookup(part)
	if err != nil {
		return resolvedUser{}, fmt.Errorf("unknown user %q: %w", part, err)
	}
	return userFromEntry(entry)
}

func userFromEntry(u *user.User) (resolvedUser, error) {
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return resolvedUser{}, fmt.Errorf("user %q has a non-numeric uid %q", u.Username, u.Uid)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return resolvedUser{}, fmt.Errorf("user %q has a non-numeric gid %q", u.Username, u.Gid)
	}
	return resolvedUser{
		uid:      uint32(uid),
		gid:      uint32(gid),
		gidKnown: true,
		username: u.Username,
		home:     u.HomeDir,
		entry:    u,
	}, nil
}

func lookupRunAsGid(part string) (uint32, error) {
	if isAllDigits(part) {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("invalid numeric gid %q: %w", part, err)
		}
		return uint32(n), nil
	}
	g, err := account.LookupGroup(part)
	if err != nil {
		return 0, fmt.Errorf("unknown group %q: %w", part, err)
	}
	n, err := strconv.ParseUint(g.Gid, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("group %q has a non-numeric gid %q", part, g.Gid)
	}
	return uint32(n), nil
}

// applySupplementaryGroups sets the user's own groups. Without an account
// Groups stays nil, which clears them to just the primary gid.
//
// If they can't be looked up the run must fail: keeping the daemon's groups
// would be a privilege escalation, as membership in docker or disk is
// effectively root.
func applySupplementaryGroups(cred *syscall.Credential, entry *user.User, label string) error {
	if entry == nil {
		return nil
	}
	gidStrs, err := account.GroupIDs(entry)
	if err != nil {
		return fmt.Errorf("run-as %q: cannot read supplementary groups: %w", label, err)
	}
	groups := make([]uint32, 0, len(gidStrs))
	for _, s := range gidStrs {
		n, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return fmt.Errorf("run-as %q: non-numeric supplementary gid %q: %w", label, s, err)
		}
		groups = append(groups, uint32(n))
	}
	cred.Groups = groups
	return nil
}

// identityEnv returns HOME, USER and LOGNAME of the target user, who would
// otherwise get the daemon's HOME (often /root). Empty ones are skipped.
func identityEnv(username, home string) []string {
	var env []string
	if username != "" {
		env = append(env, "USER="+username, "LOGNAME="+username)
	}
	if home != "" {
		env = append(env, "HOME="+home)
	}
	return env
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
