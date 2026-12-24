// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/runwisp/runwisp/apps/runwisp/internal/account"
	"github.com/runwisp/runwisp/apps/runwisp/internal/atomicfile"
	"github.com/runwisp/runwisp/apps/runwisp/internal/netguard"
)

// hostDescription says whether a bind host exposes the daemon to the network.
func hostDescription(host string) string {
	if host == "" || netguard.IsLoopbackHost(host) {
		return "loopback only"
	}
	switch host {
	case "0.0.0.0", "::":
		return "ALL INTERFACES — accessible from the network"
	default:
		return host
	}
}

// renderInstallBanner prints the confirmation banner. `runwisp takeover` uses
// it too, so the headline names the consequence rather than the command.
func renderInstallBanner(out io.Writer, plan Plan, opts InstallOptions) {
	if opts.TakeOverCron && plan.CronUnit != "" {
		fmt.Fprintf(out, "RunWisp is taking over from %s — about to perform these actions:\n", plan.CronUnit)
	} else {
		fmt.Fprintln(out, "RunWisp service install — about to perform these actions:")
	}
	fmt.Fprintln(out)
	for i, step := range plan.Steps {
		fmt.Fprintf(out, "  %d. %s\n", i+1, step.Description)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Resolved settings:")
	fmt.Fprintf(out, "  Binary:    %s\n", plan.Binary)
	fmt.Fprintf(out, "  Config:    %s\n", plan.Config)
	fmt.Fprintf(out, "  Data dir:  %s\n", plan.DataDir)
	fmt.Fprintf(out, "  Port:      %d (%s)\n", plan.Port, hostDescription(plan.Host))
	fmt.Fprintln(out)
	if plan.Kind == PlanUpdate && plan.Diff != "" {
		fmt.Fprintln(out, "Generated content has drifted; diff:")
		fmt.Fprintln(out, plan.Diff)
	}
}

func renderUninstallBanner(out io.Writer, plan Plan, opts UninstallOptions) {
	fmt.Fprintln(out, "RunWisp service uninstall — about to perform these actions:")
	fmt.Fprintln(out)
	for i, step := range plan.Steps {
		fmt.Fprintf(out, "  %d. %s\n", i+1, step.Description)
	}
	if opts.Purge {
		fmt.Fprintf(out, "  %d. Permanently delete data dir: %s\n", len(plan.Steps)+1, opts.DataDir)
	}
	fmt.Fprintln(out)
}

// isDirWritable probes by creating a file, because mode bits lie under ACLs
// and SELinux.
func isDirWritable(dir string) bool {
	probe := filepath.Join(dir, ".runwisp-writable-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return false
	}
	_ = f.Close()
	_ = os.Remove(probe)
	return true
}

func fileSHA(path string) (sha string, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return hashContent(data), true
}

// BinarySHA identifies the binary an install puts in place. At plan time the
// target may not exist yet, or hold the previous version.
func BinarySHA(opts InstallOptions) string {
	sha, _ := fileSHA(cmp.Or(opts.CopyBinaryFrom, opts.Binary))
	return sha
}

// binaryCopyNeeded is false when the target already is an identical copy that only
// root or we can change. A link doesn't count: it can lead back to the user's own
// binary, which linkUserCopy would then replace with a link to the link.
func binaryCopyNeeded(opts InstallOptions) bool {
	if opts.CopyBinaryFrom == "" {
		return false
	}
	info, err := os.Lstat(opts.Binary)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return true
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return true
	}
	src, _ := fileSHA(opts.CopyBinaryFrom)
	dst, ok := fileSHA(opts.Binary)
	return !ok || src != dst
}

// copyBinary installs src at dst, mode 0755, through a temp file and rename:
// dst may be the running service's binary, which can't be opened for writing,
// and a reader must never see half a file.
func copyBinary(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(dst, data, 0o755)
}

// sudoOwner is the account that ran sudo.
type sudoOwner struct {
	Home     string
	UID, GID int
}

// sudoOwnerFromEnv has ok false when this isn't a sudo run.
func sudoOwnerFromEnv() (sudoOwner, bool) {
	name := os.Getenv("SUDO_USER")
	uid, uidErr := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, gidErr := strconv.Atoi(os.Getenv("SUDO_GID"))
	if name == "" || name == "root" || uidErr != nil || gidErr != nil {
		return sudoOwner{}, false
	}
	u, err := account.Lookup(name)
	if err != nil || u.HomeDir == "" {
		return sudoOwner{}, false
	}
	return sudoOwner{Home: u.HomeDir, UID: uid, GID: gid}, true
}

// linkUserCopy replaces src with a symlink to dst when src is an exact copy in
// owner's home. Otherwise `runwisp upgrade` would upgrade a binary the service
// never starts. The link is owned by owner, like the file it replaces.
func linkUserCopy(src, dst string, owner sudoOwner) (bool, error) {
	if owner.Home == "" || !strings.HasPrefix(src, owner.Home+string(filepath.Separator)) {
		return false, nil
	}
	if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	srcSHA, _ := fileSHA(src)
	if dstSHA, ok := fileSHA(dst); !ok || srcSHA != dstSHA {
		return false, nil
	}
	tmp := src + ".runwisp-link"
	_ = os.Remove(tmp)
	if err := os.Symlink(dst, tmp); err != nil {
		return false, err
	}
	if err := os.Lchown(tmp, owner.UID, owner.GID); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	if err := os.Rename(tmp, src); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return true, nil
}

func (st *Status) fillBinary(path string) {
	if sha, ok := fileSHA(path); ok {
		st.BinaryExists = true
		st.BinaryOnDiskSHA = sha
	}
}

func (st *Status) fillDataDir(fsys FileSystem, dir string) {
	if info, err := fsys.Stat(dir); err == nil && info.IsDir() {
		st.DataDirWritable = isDirWritable(dir)
		st.DataDirLastWrite = info.ModTime()
	}
}

func requireConfig(fsys FileSystem, path string) error {
	if _, err := fsys.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrConfigMissing
		}
		return fmt.Errorf("stat config: %w", err)
	}
	return nil
}

func confirmProceed(p Prompter) error {
	ok, err := p.Confirm("Proceed?", false)
	if err == nil && !ok {
		return ErrAborted
	}
	return err
}

func confirmUninstall(p Prompter, opts UninstallOptions) error {
	if err := confirmProceed(p); err != nil || !opts.Purge {
		return err
	}
	return confirmPurge(p, opts.DataDir)
}

// confirmPurge makes the operator type the word; --yes does not answer it.
func confirmPurge(p Prompter, dataDir string) error {
	return p.ConfirmLiteral(
		fmt.Sprintf("Type 'delete' to permanently remove the data dir %s:", dataDir),
		"delete",
	)
}

func purgeDataDir(out io.Writer, dataDir string) error {
	if dataDir == "" {
		return nil
	}
	if err := os.RemoveAll(dataDir); err != nil {
		return fmt.Errorf("remove data dir %s: %w", dataDir, err)
	}
	fmt.Fprintf(out, "Purged data dir %s\n", dataDir)
	return nil
}
