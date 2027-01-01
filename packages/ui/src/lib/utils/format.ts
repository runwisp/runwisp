// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

// Signed magnitude thresholds for Intl.RelativeTimeFormat, largest-first
// division. The buckets match date-fns' formatDistance.
const RELATIVE_DIVISIONS: [amount: number, unit: Intl.RelativeTimeFormatUnit][] = [
    [60, "seconds"],
    [60, "minutes"],
    [24, "hours"],
    [7, "days"],
    [4.34524, "weeks"],
    [12, "months"],
    [Number.POSITIVE_INFINITY, "years"],
];

const relativeTime = {
    always: new Intl.RelativeTimeFormat(undefined, { numeric: "always" }),
    auto: new Intl.RelativeTimeFormat(undefined, { numeric: "auto" }),
};

export interface RelativeTimeOptions {
    /** `"auto"` words the near units: "now", "yesterday", "tomorrow", "last week". Default `"always"`. */
    numeric?: Intl.RelativeTimeFormatNumeric;
}

/**
 * "N units ago" / "in N units" for `date` relative to `now`. Each unit is
 * truncated, not rounded, so it agrees with formatRelativeCompact: 21h50m
 * reads "21 hours ago" in both.
 */
export function formatRelativeTime(
    date: string | number | Date,
    now: Date = new Date(),
    { numeric = "always" }: RelativeTimeOptions = {},
): string {
    const format = relativeTime[numeric];
    let delta = (new Date(date).getTime() - now.getTime()) / 1000;
    for (const [amount, unit] of RELATIVE_DIVISIONS) {
        if (Math.abs(delta) < amount) {
            return format.format(Math.trunc(delta), unit);
        }
        delta /= amount;
    }
    return format.format(Math.trunc(delta), "years");
}

/**
 * "N units ago" for something that already happened. A `now` from a clock that
 * only ticks now and then can lag behind the event; that reads "just now".
 */
export function formatTimeAgo(date: string | number | Date, now: Date = new Date()): string {
    if (now.getTime() - new Date(date).getTime() < 1000) return "just now";
    return formatRelativeTime(date, now);
}

/**
 * Compact age of a past `date` for dense rows and live labels: "45s", "5m",
 * "3h", "2d". Each unit floors; a future date reads "0s".
 */
export function formatRelativeCompact(
    date: string | number | Date,
    now: Date = new Date(),
): string {
    const seconds = Math.max(0, Math.floor((now.getTime() - new Date(date).getTime()) / 1000));
    if (seconds < 60) return `${String(seconds)}s`;
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `${String(minutes)}m`;
    const hours = Math.floor(minutes / 60);
    if (hours < 24) return `${String(hours)}h`;
    return `${String(Math.floor(hours / 24))}d`;
}

const AGE_SECOND = 1000;
const AGE_MINUTE = 60 * AGE_SECOND;
const AGE_HOUR = 60 * AGE_MINUTE;
const AGE_DAY = 24 * AGE_HOUR;
const AGE_MONTH = 30 * AGE_DAY;
const AGE_YEAR = 365 * AGE_DAY;

/**
 * How long ago `date` was, short: "just now", "5m ago", "3h ago", "1d ago",
 * "3d ago", "2mo ago". "" for an invalid date. Mirrors `RelativeTime()` in
 * `apps/runwisp/internal/tui/uikit/helpers.go`: when changing thresholds here,
 * update both and apps/ui's __rhythm_vectors.json.
 */
export function formatAge(date: Date | string, now: Date = new Date()): string {
    const t = typeof date === "string" ? new Date(date) : date;
    if (Number.isNaN(t.getTime())) return "";

    const d = now.getTime() - t.getTime();
    if (d < 30 * AGE_SECOND) return "just now";
    if (d < AGE_MINUTE) return `${Math.floor(d / AGE_SECOND).toString()}s ago`;
    if (d < AGE_HOUR) return `${Math.floor(d / AGE_MINUTE).toString()}m ago`;
    if (d < AGE_DAY) return `${Math.floor(d / AGE_HOUR).toString()}h ago`;
    if (d < AGE_MONTH) return `${Math.floor(d / AGE_DAY).toString()}d ago`;
    if (d < AGE_YEAR) {
        const months = Math.floor(d / AGE_MONTH);
        return months <= 1 ? "1mo ago" : `${months.toString()}mo ago`;
    }
    const years = Math.floor(d / AGE_YEAR);
    return years <= 1 ? "1y ago" : `${years.toString()}y ago`;
}

/** A locale date/time formatter for one fixed option set, built once. */
function dateFormatter(options: Intl.DateTimeFormatOptions): (date: string | Date) => string {
    const format = new Intl.DateTimeFormat(undefined, options);
    return (date) => format.format(new Date(date));
}

/** Date and time, 24-hour like every other clock in the UI, e.g. "Oct 20, 2026, 21:05". */
export const formatDateTime = dateFormatter({
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
});

/** Wall-clock time of day, seconds included, 24-hour, e.g. "17:15:02". */
export const formatClockTime = dateFormatter({
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
});

/** Calendar date without the time, e.g. "22 Jun 2026". */
export const formatCalendarDate = dateFormatter({
    year: "numeric",
    month: "short",
    day: "numeric",
});

/** Time of day, no seconds, 24-hour, e.g. "17:15". */
export const formatTimeHM = dateFormatter({ hour: "2-digit", minute: "2-digit", hour12: false });

/** Day and month, no year, e.g. "22 Jun". */
export const formatDayMonth = dateFormatter({ month: "short", day: "numeric" });

const runDayFormat = new Intl.DateTimeFormat(undefined, { day: "numeric", year: "numeric" });
// The month on its own: next to a day, some locales (sk, cs) switch to a number.
const runMonthFormat = new Intl.DateTimeFormat(undefined, { month: "short" });
const YEAR_MS = 365 * 86_400_000;

/**
 * The day a run started, in the locale's names but always day before month and
 * capitalized: "4 Dec" (in Slovak too), or "4 Dec 2025" once it is over a year
 * old.
 */
export function formatRunDay(date: string | Date, now: Date = new Date()): string {
    const d = new Date(date);
    const parts = runDayFormat.formatToParts(d);
    const part = (type: Intl.DateTimeFormatPartTypes): string =>
        parts.find((p) => p.type === type)?.value ?? "";
    const name = runMonthFormat.format(d);
    // Capitalized like a heading even where the locale writes it lower-case ("dec").
    const month = name.charAt(0).toLocaleUpperCase() + name.slice(1);
    return now.getTime() - d.getTime() > YEAR_MS
        ? `${part("day")} ${month} ${part("year")}`
        : `${part("day")} ${month}`;
}

export const formatFullDateTime = dateFormatter({
    year: "numeric",
    month: "short",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
});

/** The viewer's local calendar day of date as `YYYY-MM-DD`, what an `<input type="date">` holds; "" when invalid. */
export function formatLocalDay(date: string | number | Date): string {
    const d = new Date(date);
    if (Number.isNaN(d.getTime())) return "";
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${String(d.getFullYear())}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

/** Formats date with options in timeZone; the browser's zone when unset or unknown to Intl. */
function formatInZone(date: Date, options: Intl.DateTimeFormatOptions, timeZone?: string): string {
    if (timeZone) {
        try {
            return new Intl.DateTimeFormat(undefined, { ...options, timeZone }).format(date);
        } catch {
            // A zone the daemon knows but this browser's Intl doesn't.
        }
    }
    return new Intl.DateTimeFormat(undefined, options).format(date);
}

/** Whether clocks in two zones read the same at date, whatever the zones are called. */
export function sameClock(date: Date, zone: string, other: string): boolean {
    const read = (timeZone: string): string =>
        formatInZone(date, { dateStyle: "short", timeStyle: "short" }, timeZone);
    return read(zone) === read(other);
}

/**
 * "in 7 hours (02:30)". Pass timeZone for a scheduled time, so the clock time
 * agrees with the cron description ("At 02:30") written in the schedule's zone,
 * and showZone to name it: "in 7 hours (02:30 UTC)".
 */
export function formatRelativeTimeWithAbsolute(
    dateStr: string | Date,
    now: Date = new Date(),
    timeZone?: string,
    showZone = false,
): string {
    const date = new Date(dateStr);
    const diffDays = Math.abs(now.getTime() - date.getTime()) / (1000 * 60 * 60 * 24);
    const year = (d: Date): string => formatInZone(d, { year: "numeric" }, timeZone);
    // The year only when it differs, so "in 1 year (Feb 29)" can't hide which Feb 29.
    const options: Intl.DateTimeFormatOptions =
        diffDays < 1
            ? { hour: "numeric", minute: "2-digit", hour12: false }
            : year(date) === year(now)
              ? { month: "short", day: "numeric" }
              : { year: "numeric", month: "short", day: "numeric" };
    const zone = showZone && timeZone ? ` ${timeZone}` : "";
    return `${formatRelativeTime(date, now)} (${formatInZone(date, options, timeZone)}${zone})`;
}

export function formatBytes(bytes: number): string {
    const units: [string, ...string[]] = ["B", "KB", "MB", "GB", "TB", "PB"];
    let value = bytes;
    let unitIndex = 0;
    while (value >= 1024 && unitIndex < units.length - 1) {
        value /= 1024;
        unitIndex++;
    }
    const unit = units[unitIndex] ?? "B";
    const digits = value < 10 && unitIndex > 0 ? 1 : 0;
    return `${new Intl.NumberFormat("en", { maximumFractionDigits: digits }).format(value)} ${unit}`;
}

/** "450ms", "12s", "3m 4s", "1h 12m". A negative span (clock skew) reads "0ms". */
export function formatDuration(ms: number): string {
    if (ms <= 0) return "0ms";
    if (ms < 1000) return String(ms) + "ms";
    const s = Math.floor(ms / 1000);
    if (s < 60) return String(s) + "s";
    const m = Math.floor(s / 60);
    const rem = s % 60;
    if (m < 60) return rem > 0 ? String(m) + "m " + String(rem) + "s" : String(m) + "m";
    const h = Math.floor(m / 60);
    const remM = m % 60;
    return remM > 0 ? String(h) + "h " + String(remM) + "m" : String(h) + "h";
}

// Largest first, so formatDurationExact can peel units off greedily.
const DURATION_UNITS: [unit: string, ms: number][] = [
    ["d", 86_400_000],
    ["h", 3_600_000],
    ["m", 60_000],
    ["s", 1000],
    ["ms", 1],
];

// Every unit name parseDuration takes, in ms. The `ms` package's set.
const UNIT_ALIASES: [ms: number, names: string[]][] = [
    [1, ["ms", "msec", "msecs", "millisecond", "milliseconds"]],
    [1000, ["s", "sec", "secs", "second", "seconds"]],
    [60_000, ["m", "min", "mins", "minute", "minutes"]],
    [3_600_000, ["h", "hr", "hrs", "hour", "hours"]],
    [86_400_000, ["d", "day", "days"]],
    [604_800_000, ["w", "week", "weeks"]],
    [31_557_600_000, ["y", "yr", "yrs", "year", "years"]],
];
const UNIT_MS = new Map(UNIT_ALIASES.flatMap(([size, names]) => names.map((n) => [n, size])));

/**
 * parseDuration reads a duration into milliseconds. It takes what the `ms`
 * package does ("500" as milliseconds, ".5h", "2 hours", "30 sec", "1w", "1y",
 * any case) plus compound forms: "5m 30s", "1h30m". Returns null when any part
 * isn't a number with a unit (only a lone number may go without one).
 */
export function parseDuration(text: string): number | null {
    const s = text.trim().toLowerCase();
    // Bounded like `ms`, which also keeps the number pattern's backtracking cheap.
    if (!s || s.length > 100) return null;
    const segment = /(-?\d*\.?\d+)\s*([a-z]*)\s*/y;
    let total = 0;
    let segments = 0;
    let bare = false;
    while (segment.lastIndex < s.length) {
        const match = segment.exec(s);
        if (!match) return null;
        const [, amount = "", unit = ""] = match;
        const size = unit ? UNIT_MS.get(unit) : 1;
        if (size === undefined) return null;
        bare ||= !unit;
        total += Number(amount) * size;
        segments++;
    }
    if (bare && segments > 1) return null;
    return Math.round(total);
}

/** formatDurationExact renders milliseconds as "1h 5m 30s", keeping every non-zero unit. */
export function formatDurationExact(ms: number): string {
    const parts: string[] = [];
    let rest = Math.round(ms);
    for (const [unit, size] of DURATION_UNITS) {
        const amount = Math.floor(rest / size);
        if (amount > 0) {
            parts.push(String(amount) + unit);
            rest -= amount * size;
        }
    }
    return parts.length > 0 ? parts.join(" ") : "0ms";
}
