// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/runwisp/runwisp/apps/runwisp/internal/atomicfile"
)

// ReleasesURL is where release assets live.
const ReleasesURL = "https://github.com/runwisp/runwisp/releases"

// maxArchiveSize bounds a release download held in memory.
const maxArchiveSize = 256 << 20

// Method decides how to upgrade the binary at exe, installed via source. A non-nil
// argv is the package manager's command, a non-empty refusal says why we can't, and
// both empty means SelfReplace. root says whether we already run as root.
//
// npm-family installs are told apart by path, because bun and pnpm skip lifecycle
// scripts and leave no install hook to record it.
func Method(source, exe string, root bool) (argv []string, refusal string) {
	p := filepath.ToSlash(exe)
	switch source {
	case "homebrew":
		return []string{"brew", "upgrade", "runwisp"}, ""
	case "deb":
		return asRoot(root, "sh", "-c", "apt-get update && apt-get install --only-upgrade -y runwisp"), ""
	case "rpm":
		return asRoot(root, "dnf", "upgrade", "-y", "--refresh", "runwisp"), ""
	case "docker":
		return nil, "This RunWisp runs from the Docker image. Pull the new image and recreate the container:\n\n  docker compose pull && docker compose up -d"
	case "npx":
		return nil, "npx runs whichever version you ask for. Use:\n\n  npx runwisp@latest"
	case "npm":
		switch {
		case strings.Contains(p, "/.bun/install/global/"):
			return []string{"bun", "add", "-g", "runwisp@latest"}, ""
		case strings.Contains(p, "/pnpm/global/"):
			return []string{"pnpm", "add", "-g", "runwisp@latest"}, ""
		case strings.Contains(p, "/yarn/global/"):
			return []string{"yarn", "global", "add", "runwisp@latest"}, ""
		case strings.Contains(p, "/lib/node_modules/"):
			return []string{"npm", "install", "-g", "runwisp@latest"}, ""
		}
		project, _, _ := strings.Cut(p, "/node_modules/")
		return nil, fmt.Sprintf("RunWisp is a dependency of the project in %s. Update it there with your package manager, e.g.:\n\n  npm install runwisp@latest", project)
	case "composer":
		project, _, _ := strings.Cut(p, "/vendor/")
		return nil, fmt.Sprintf("RunWisp comes with the PHP package runwisp/runwisp in %s. Update it there:\n\n  composer update runwisp/runwisp", project)
	}
	return nil, ""
}

func asRoot(root bool, argv ...string) []string {
	if root {
		return argv
	}
	return append([]string{"sudo"}, argv...)
}

// LatestVersion returns the newest stable tag ("v1.6.0"). GitHub redirects
// /releases/latest to /releases/tag/<tag> and never to a draft or prerelease.
func LatestVersion(ctx context.Context, client *http.Client, releasesURL string) (string, error) {
	noFollow := *client
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, releasesURL+"/latest", nil)
	if err != nil {
		return "", err
	}
	res, err := noFollow.Do(req)
	if err != nil {
		return "", err
	}
	res.Body.Close()

	_, tag, ok := strings.Cut(res.Header.Get("Location"), "/releases/tag/")
	if !ok || !semver.IsValid(normalize(tag)) {
		return "", fmt.Errorf("can't tell the latest release from %s/latest (%s)", releasesURL, res.Status)
	}
	return tag, nil
}

// SelfReplace downloads the release archive, verifies it against
// checksums-sha256.txt, and atomically swaps the binary over exe. On any error exe
// is left untouched. A running daemon keeps its old inode until it restarts.
func SelfReplace(ctx context.Context, client *http.Client, releasesURL, tag, goos, goarch, exe string) error {
	asset, err := assetName(goos, goarch)
	if err != nil {
		return err
	}
	base := releasesURL + "/download/" + tag + "/"
	sums, err := fetch(ctx, client, base+"checksums-sha256.txt")
	if err != nil {
		return err
	}
	want, err := checksumFor(sums, asset)
	if err != nil {
		return err
	}
	archive, err := fetch(ctx, client, base+asset)
	if err != nil {
		return err
	}
	if got := sha256.Sum256(archive); hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("checksum mismatch for %s: refusing to install it", asset)
	}
	bin, err := extractBinary(archive)
	if err != nil {
		return fmt.Errorf("%s: %w", asset, err)
	}
	return atomicfile.Write(exe, bin, 0o755)
}

// assetName maps Go's platform names onto the archive names
// (runwisp-linux-x64.tar.gz).
func assetName(goos, goarch string) (string, error) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[goarch]
	if (goos != "linux" && goos != "darwin") || arch == "" {
		return "", fmt.Errorf("no release build for %s/%s", goos, goarch)
	}
	return "runwisp-" + goos + "-" + arch + ".tar.gz", nil
}

func fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", path.Base(url), res.Status)
	}
	return io.ReadAll(io.LimitReader(res.Body, maxArchiveSize))
}

func checksumFor(sums []byte, asset string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		if fields := strings.Fields(sc.Text()); len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("no checksum for %s in checksums-sha256.txt", asset)
}

func extractBinary(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("archive has no runwisp binary")
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg && hdr.Name == "runwisp" {
			return io.ReadAll(io.LimitReader(tr, maxArchiveSize))
		}
	}
}
