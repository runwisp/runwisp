// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cutover"
	"github.com/spf13/cobra"
)

type takeoverRequest struct {
	Yes    bool
	DryRun bool
	Force  bool
	Binary string
	// AllowSkippedCronJobs proceeds although some cron sources won't load. Those jobs
	// stay stopped.
	AllowSkippedCronJobs bool
}

var takeoverOpts takeoverRequest

var takeoverCmd = &cobra.Command{
	Use:   "takeover",
	Short: "Take the schedule over from cron and retire it",
	Long: `Hand your cron jobs over to RunWisp, in one step.

Run it on a box that has cron jobs and nothing else — no ` + "`runwisp.toml`" + ` needed.
RunWisp finds your crontabs, writes a config that reads them live, installs
itself as a system service so it starts on boot, then stops and masks the system
cron service so exactly one scheduler owns your jobs. Nothing is converted or
rewritten: ` + "`crontab -e`" + ` keeps working, and ` + "`sudo runwisp reload`" + ` picks up an edit.

Until cron is retired, RunWisp deliberately does not run the jobs it reads from
your crontabs: cron is still running them, and firing them from both would run
every one of them twice. So those tasks show up as held, and this is the command
that makes them RunWisp's.

Order matters, and nothing is destructive until RunWisp is in place: the config
and unit are written first, cron is masked second, RunWisp is started third. If
RunWisp fails to start or crashes right away, cron is unmasked and restarted
rather than leaving the box with no scheduler at all. ` + "`runwisp service uninstall`" + ` hands cron back.

` + "`--dry-run`" + ` prints the plan and stops, always — including the cases that cannot
proceed, so you can see what would need fixing. Re-running a finished
take-over is a no-op, so it is safe in a provisioning script.

Needs root and systemd. Run as anyone else, it re-runs itself with sudo
(--dry-run too: reading every crontab needs root). macOS's cron lives under SIP-protected
/System/Library/LaunchDaemons and cannot be masked by anything running as you —
there, use ` + "`runwisp import cron`" + ` and remove the crontab by hand.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runTakeover(cmd, flags)
	},
	// Replaces the root hook, which would create the data dir this only bakes into a
	// unit. Only root can take over cron, so others are re-run through sudo before
	// resolvePathDefaults picks non-root defaults. A dry run too, or it could not
	// read the crontabs.
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if err := elevateOnLinux(cmd.ErrOrStderr(), "Taking over cron needs root."); err != nil {
			return err
		}
		return servicePathPreRun(cmd, args)
	},
}

func init() {
	takeoverCmd.Flags().BoolVar(&takeoverOpts.DryRun, "dry-run", false, "print the plan and exit without writing")
	takeoverCmd.Flags().BoolVar(&takeoverOpts.Force, "force", false, "overwrite a hand-edited unit")
	takeoverCmd.Flags().BoolVarP(&takeoverOpts.Yes, "yes", "y", false, "take over without asking (for provisioning scripts)")
	takeoverCmd.Flags().BoolVar(&takeoverOpts.AllowSkippedCronJobs, "allow-skipped-cron-jobs", false,
		"take over cron even though some cron jobs failed to load (those jobs stay stopped)")
	takeoverCmd.Flags().StringVar(&takeoverOpts.Binary, "binary", "", "override the binary path baked into the unit (default: auto-detect)")
}

// newTakeover is a var so tests can substitute the machine.
var newTakeover = resolveCutover

// runTakeover computes one cutover plan, shows it, asks once, and performs it.
func runTakeover(cmd *cobra.Command, f Flags) error {
	out := cmd.OutOrStdout()

	c, err := newTakeover(cmd, f, takeoverOpts)
	if err != nil {
		return err
	}

	plan, err := c.Compute(cmd.Context())
	if err != nil {
		return err
	}
	cutover.Render(out, plan)

	// Exit non-zero, so a provisioning script can't mistake a blocked plan for a
	// take-over that happened.
	if plan.Blocked() {
		return blockedCutoverError(plan)
	}

	if plan.NothingToDo() {
		fmt.Fprintln(out, "\nNothing to do — RunWisp already owns the cron jobs on this box.")
		return nil
	}

	if takeoverOpts.DryRun {
		fmt.Fprintln(out, "\nDry run — nothing was written, and cron is untouched.")
		return nil
	}

	ok, err := c.Confirm(plan)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Fprintln(out, "Aborted — nothing was written, and cron is untouched.")
		return nil
	}

	res, err := c.Execute(cmd.Context(), plan, out)
	if err != nil {
		return asUserFacing(err)
	}
	if res.SettingsStale {
		fmt.Fprintln(out, staleSettingsNote)
	}
	if !res.Aborted {
		printTakeoverDone(out, f, plan.Opts.Binary)
	}
	return nil
}

// printTakeoverDone says where the dashboard is and how to get in. Every line
// names binary, the copy the unit runs: the operator's home copy would upgrade a
// binary the service never starts. Over SSH it also spells out the tunnel, since
// the dashboard is on loopback.
func printTakeoverDone(out io.Writer, f Flags, binary string) {
	url := localBindURL("http", f.Host, f.Port)
	if cfg, err := config.Load(f.CfgFile); err == nil {
		url = daemonListenURL(cfg, f)
	}
	fmt.Fprintf(out, "\nDashboard:  %s\n", url)
	if tunnel := sshTunnelHint(os.Getenv("SSH_CONNECTION"), cmp.Or(os.Getenv("SUDO_USER"), os.Getenv("USER")), f.Port); tunnel != "" {
		fmt.Fprintf(out, "Tunnel:     %s\n", tunnel)
	}
	fmt.Fprintf(out, "Password:   %s\nUpgrade:    %s\nReload:     %s (after crontab -e)\n",
		sudoRunwispFor(binary, "password"), sudoRunwispFor(binary, "upgrade"), sudoRunwispFor(binary, "reload"))
}

// sshTunnelHint is the ssh command that forwards port to this box's loopback,
// built from SSH_CONNECTION ("client-ip client-port server-ip server-port").
// "" when this isn't an SSH session.
func sshTunnelHint(sshConnection, user string, port int) string {
	fields := strings.Fields(sshConnection)
	if len(fields) < 3 {
		return ""
	}
	host := fields[2]
	if user != "" {
		host = user + "@" + host
	}
	return fmt.Sprintf("ssh -L %d:127.0.0.1:%d %s", port, port, host)
}
