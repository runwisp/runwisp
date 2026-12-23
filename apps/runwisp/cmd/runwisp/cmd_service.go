// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"

	"github.com/spf13/cobra"
)

var serviceCmd = &cobra.Command{
	Use:   "service",
	Short: "Manage RunWisp autostart (systemd on Linux/WSL, launchd on macOS)",
	Long: `Manage RunWisp autostart so the daemon survives a reboot.

  runwisp service install     wire up systemd or launchd to start on boot
  runwisp service uninstall   remove the unit/plist (does not touch data)
  runwisp service status      show autostart and binary/unit drift

This is OS integration only — it never edits runwisp.toml.

For "is the daemon alive right now?" use 'runwisp status' instead.`,
	// Replaces the root pre-run, which would create a data dir the operator has not
	// consented to yet. Cobra runs only the nearest hook, so the rest of the root
	// one has to be repeated: without resolvePathDefaults an unset --config or
	// --data would bake an empty path into the unit.
	PersistentPreRunE: servicePathPreRun,
}

// servicePathPreRun is for commands that bake a data dir into a unit rather than
// write to it now.
func servicePathPreRun(cmd *cobra.Command, _ []string) error {
	if err := resolveLogConfig(); err != nil {
		return err
	}
	// The port is baked into the unit, so the RUNWISP_PORT fallback has to apply
	// here too.
	if err := resolvePortConfig(cmd); err != nil {
		return err
	}
	resolvePathDefaults(os.Geteuid())
	return nil
}

func init() {
	serviceCmd.AddCommand(serviceInstallCmd)
	serviceCmd.AddCommand(serviceUninstallCmd)
	serviceCmd.AddCommand(serviceStatusCmd)
}
