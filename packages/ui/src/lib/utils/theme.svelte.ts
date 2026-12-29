// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

// Anything past auto/light/dark is `<palette>-<light|dark>`, with its colours in
// theme-palettes.css.
const THEME_PREFERENCES = [
    "auto",
    "light",
    "dark",
    "solarized-light",
    "solarized-dark",
    "contrast-light",
    "contrast-dark",
] as const;

export type ThemePreference = (typeof THEME_PREFERENCES)[number];
type ResolvedTheme = "light" | "dark";

// Shared by every RunWisp surface. Keep the key and apply() in sync with the
// no-flash <head> scripts in each app's app.html / layout.
const THEME_STORAGE_KEY = "runwisp:theme";

function storageKey(): string {
    if (typeof document === "undefined" || typeof document.querySelector !== "function") {
        return THEME_STORAGE_KEY;
    }
    const base = document.querySelector<HTMLMetaElement>('meta[name="runwisp-base"]')?.content;
    return base ? `${THEME_STORAGE_KEY}@${base}` : THEME_STORAGE_KEY;
}

function isPreference(value: string | null): value is ThemePreference {
    return THEME_PREFERENCES.some((p) => p === value);
}

function readStored(): string | null {
    try {
        return localStorage.getItem(storageKey());
    } catch {
        return null; // private mode / embedded contexts
    }
}

function createThemeStore() {
    const browser = typeof window !== "undefined";
    let preference = $state<ThemePreference>("auto");
    let resolved = $state<ResolvedTheme>("light");

    const media = browser ? globalThis.matchMedia("(prefers-color-scheme: dark)") : null;

    function apply(): void {
        if (!browser) return;
        if (preference === "auto") {
            resolved = media?.matches === true ? "dark" : "light";
        } else {
            resolved = preference.endsWith("dark") ? "dark" : "light";
        }
        const root = document.documentElement;
        root.classList.toggle("dark", resolved === "dark");
        const [palette, variant] = preference.split("-");
        if (palette && variant) root.dataset.palette = palette;
        else delete root.dataset.palette;
    }

    if (browser) {
        const stored = readStored();
        if (isPreference(stored)) preference = stored;
        apply();
        // Re-resolve live when the OS preference changes while in `auto`.
        media?.addEventListener("change", () => {
            if (preference === "auto") apply();
        });
    }

    return {
        get preference(): ThemePreference {
            return preference;
        },
        get resolved(): ResolvedTheme {
            return resolved;
        },
        set(pref: ThemePreference): void {
            preference = pref;
            try {
                localStorage.setItem(storageKey(), pref);
            } catch {
                // not persisted; still applied for this page
            }
            apply();
        },
    };
}

export const themeStore = createThemeStore();
