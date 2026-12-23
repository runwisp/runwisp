// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"runtime"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
)

const localFlagUsage = "target the per-user unit under your account instead of the system-wide service"

// resolveInstallScope defaults to one system-wide, root-owned RunWisp per host;
// --local asks for a per-user daemon. A scope that can't work fails here with the
// way out, not later in systemctl. euid only matters for a real install, as
// inspectOnly just reads.
func resolveInstallScope(local bool, euid int, inspectOnly bool) (systemWide bool, err error) {
	if local {
		// systemctl --user needs the calling user's session bus. Root has none under
		// sudo, so the unit would be written and never start.
		if euid == 0 && runtime.GOOS == "linux" {
			return false, &userFacingError{
				title: "--local does not work as root",
				details: "systemctl --user has no bus for root under sudo, so a user-scoped unit " +
					"installed this way would never start. Drop --local to install the system " +
					"service, or re-run without sudo as the account that should own the daemon.",
			}
		}
		return false, nil
	}

	if runtime.GOOS == "darwin" {
		return false, &userFacingError{
			title: "a system-wide service is not supported on macOS yet",
			details: "RunWisp only knows how to install a per-user LaunchAgent on macOS today — " +
				"a root LaunchDaemon is not implemented. Re-run with --local to install one " +
				"under your account.",
		}
	}

	if euid != 0 && !inspectOnly {
		return false, &userFacingError{
			title: "installing the system service requires root",
			details: "Re-run as root:\n" +
				"  " + sudoRunwisp("service", "install") + "\n\n" +
				"Or install a user-scoped unit under your own account instead:\n" +
				"  runwisp service install --local",
		}
	}

	return true, nil
}

// resolveManagedScope picks the installed unit that status, uninstall, stop and
// restart act on. Without --local it looks for one, so a mismatched scope can't
// report "nothing to do" while the real service runs.
func resolveManagedScope(deps autostart.Deps, local bool) (systemWide bool, err error) {
	if local {
		return false, nil
	}
	d := autostart.DetectScope(deps)
	switch {
	case d.SystemPath == "":
		// No system scope on this OS (macOS).
		return false, nil
	case d.SystemFound && d.UserFound:
		return false, &userFacingError{
			title: "both a system-wide and a user unit are installed",
			details: fmt.Sprintf(
				"  system: %s\n  user:   %s\n\n"+
					"Pass --local to act on the user unit, or re-run without it for the system one.",
				d.SystemPath, d.UserPath),
		}
	case d.UserFound:
		return false, nil
	default:
		// Nothing installed also reports the system scope, `service install`'s default.
		return true, nil
	}
}
