// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

/** The daemon's configured public URL prefix, injected into the served shell. */
export function basePath(): string {
    if (typeof document === "undefined" || typeof document.querySelector !== "function") return "";
    return document.querySelector<HTMLMetaElement>('meta[name="runwisp-base"]')?.content ?? "";
}

/** Prefix an application-absolute path with the daemon's public URL prefix. */
export function appUrl(path: string): string {
    return path.startsWith("/") ? basePath() + path : path;
}

/** Namespace browser storage and cross-tab channels when mounted under a path. */
export function scopedName(name: string): string {
    const base = basePath();
    return base === "" ? name : `${name}@${base}`;
}
