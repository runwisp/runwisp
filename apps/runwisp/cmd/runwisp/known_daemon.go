// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"os"
	"os/user"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/fingerprint"
)

// knownDaemon is a daemon a command can mean without being told: the one whose
// run it is in, or the one `service install --local` set up. config is empty when
// an app supplies it.
type knownDaemon struct {
	config, data, socket string
}

func lookupKnownDaemon(euid int) (knownDaemon, bool) {
	if data := os.Getenv(executor.DaemonDataEnv); data != "" {
		return knownDaemon{
			config: os.Getenv(executor.DaemonConfigEnv),
			data:   data,
			socket: os.Getenv(executor.DaemonSocketEnv),
		}, true
	}
	if euid == 0 {
		return knownDaemon{}, false
	}
	unit, ok := installedUserUnit()
	return knownDaemon{config: unit.Config, data: unit.DataDir}, ok
}

// means reports whether a command naming cfg and data (either may be empty) is
// about d. Root's defaults never come from the current folder, so for root only a
// named path can mean something else.
func (d knownDaemon) means(cfg, data string, euid int) bool {
	switch {
	case flags.Socket != "":
		return false
	case cfg != "":
		return sameFile(cfg, d.config)
	case data != "":
		return sameFile(data, d.data)
	}
	return euid == 0 || !d.folderHasOther()
}

// folderHasOther reports whether the current folder has a setup of its own.
func (d knownDaemon) folderHasOther() bool {
	const cfg, data = "runwisp.toml", ".runwisp"
	ownData := !sameFile(data, d.data)
	switch {
	case ownData && datadir.PidFileLocked(datadir.PidFilePath(data)):
		return true
	case fileExists(cfg):
		return !sameFile(cfg, d.config)
	}
	return ownData && fileExists(datadir.DBPath(data)) || findAppDataDir(data, appDataDirCandidates) != data
}

func sameFile(a, b string) bool {
	if samePath(a, b) {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// installedUserUnit reads the unit `service install --local` wrote.
func installedUserUnit() (autostart.UserUnit, bool) {
	home := os.Getenv("HOME")
	if home == "" {
		u, err := user.Current()
		if err != nil {
			return autostart.UserUnit{}, false
		}
		home = u.HomeDir
	}
	return autostart.FindUserUnit(home, fingerprint.Generate())
}

// unitArgs are the settings of the installed system-wide or per-user unit.
func unitArgs(system bool) (autostart.InstallOptions, bool) {
	if system {
		return installedUnitArgs()
	}
	unit, ok := installedUserUnit()
	return unit.InstallOptions, ok
}

// A var so a test can describe a box that has one.
var systemConfigFile = "/etc/runwisp/runwisp.toml"

// resolvePathDefaults fills an unset --config or --data: flag, then env, then the
// known daemon's, then the euid's default. It must run before anything reads
// either field. Root's defaults are the system install's paths, so `sudo runwisp
// reload` finds that daemon from any directory. installing keeps to those: what
// happens to be in the current folder must not end up in a unit.
func resolvePathDefaults(euid int, installing bool) {
	cfg := cmp.Or(flags.CfgFile, os.Getenv("RUNWISP_CONFIG"))
	data := cmp.Or(flags.DataDir, os.Getenv("RUNWISP_DATA"))
	flags.CfgFile, flags.DataDir = defaultConfigPath(euid, cfg), defaultDataDir(euid, data)
	if installing || cfg != "" && data != "" {
		return
	}
	if d, ok := lookupKnownDaemon(euid); ok && d.means(cfg, data, euid) {
		flags.CfgFile = cmp.Or(cfg, d.config, flags.CfgFile)
		flags.DataDir = d.data
		flags.Socket = d.socket
		return
	}
	if cfg == "" {
		flags.CfgFile = findConfig(euid)
	}
}

// findConfig looks in the other default place when the euid's own has no file: a
// container often runs as root next to its runwisp.toml, or as a normal user with
// the config in /etc. An installed system service decides that for itself.
func findConfig(euid int) string {
	const local = "runwisp.toml"
	own, other := local, systemConfigFile
	if euid == 0 {
		own, other = other, own
	}
	if fileExists(own) || fileExists(systemUnitFile) || !fileReadable(other) {
		return own
	}
	return other
}

func fileReadable(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return fileExists(path)
}
