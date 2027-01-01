# Changelog

All notable changes to RunWisp will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Look up past runs from the command line.** `runwisp runs` filters by task, result, time and trigger, and sorts by duration. See [the docs](https://docs.runwisp.com/reference/cli/#runwisp-runs).
- **Search the output of all your jobs** with `runwisp logs '*' --grep PATTERN`, from any time range with `--since` and `--until`.
- **Use RunWisp through an AI agent.** `runwisp mcp` lets apps that speak MCP look up runs, search logs and control jobs, or only look with `--read-only`, and `npx skills add runwisp/runwisp` teaches your agent the commands. See [the docs](https://docs.runwisp.com/reference/agents/).
- `runwisp import pm2 --env production` applies each app's `env_production`, and JSON ecosystem files may have comments.

### Changed

- `runwisp status` lists tasks whose last run failed and services that are stopped or restarting.
- `runwisp run --detach` works with the daemon on the same machine, without `--url`.
- `runwisp import pm2` imports a cluster mode app as one copy, with PM2's number in a note, as separate processes can't share its port. See [From PM2](https://docs.runwisp.com/coming-from/pm2/#what-differs).
- `runwisp stop` exits with 1 when no daemon runs, and names the data directory it looked in.
- `runwisp list` says when no daemon answered, and which socket it tried.

### Fixed

- Filtering runs by exit code 0 no longer lists runs that are still going.
- The list of runs in the web UI keeps working when a run starts while you scroll to older ones.
- The Docker image runs `logs`, `pause` and `resume` against another daemon without asking for a password setting and a config file first.
- After `runwisp service install --local`, commands such as `status`, `logs` and `restart` find the service from any folder, and `runwisp service status` no longer reports drift right after the install.
- `runwisp` commands inside a task or service reach the daemon that runs it, also in a container.
- A daemon whose port is taken stops before it starts any app.
- Root uses `./runwisp.toml` when there is no `/etc/runwisp/runwisp.toml`, and other users find the one in `/etc/runwisp`, as in an image with its own user.
- `runwisp list` works in `docker exec` when the config needs a variable only the daemon has.
- The overview lists a service under **Needs attention** while some of its instances are down, instead of counting it as healthy.
- `runwisp import supervisord` keeps `%(ENV_X)s`, the `[supervisord]` environment, multi-line commands, stop waits over 8 seconds, and supervisord's defaults for settings you left out.
- `runwisp import` names every setting it can't carry over, and values over RunWisp's limits no longer give a file that fails `runwisp validate`.
- `runwisp import` says when it waits for input, and stops when the command piped into it printed nothing.
- The live log and the saved log keep up when a program prints text that isn't UTF-8.
- Coloured output keeps its colours in services that run for a long time, and lines without colour are saved without colour codes.
- `GET /api/runs` returns every run once across pages when sorted by task name, status or exit code.
- `runwisp import supervisord` keeps spaces inside quoted `environment` values.
- `env_file` accepts files that start with a byte order mark, as some Windows editors save them, and a tab after `export`.
- Ctrl+C during `runwisp run` stops the run and marks it as stopped, with or without a daemon. It exits with 130 instead of 0. Use `--detach` if you want the run to keep going.
- Alerts show the actual error even when blank lines come after it, and no more color codes like `[31m`.
- Stopping a run yourself, or skipping one because the last is still going, is no longer an error in the daemon's log.
- `runwisp import cron` gets the log file right when its name has quotes or a `$(date)` in it.
- You can scroll up in a fast live log or agent chat without it pulling you back down.
- Wrapped log lines no longer overlap.
- When you delete all runs matching a filter, they disappear from the list right away. Undo brings them back right away too.
- Escape in a dropdown of the run dialog closes just the dropdown, not the whole dialog with everything you typed.
- Checkboxes in the run dialog are no longer squeezed onto one line.
- A long task name no longer hides the exit code in the TUI.
- `g` in the TUI goes to the real start of a long log, once is enough. And if older lines fail to load, you can just try again.
- TUI log search no longer says "No matches" while you're still typing.
- Mistyped a param name? The error now lists the ones the task takes.
- When a reload is rejected, it says you're still on the old config.

## [1.16.0] - 2026-12-30

### Added

- **Memory and CPU limits.** Set `max_memory` and `max_cpus` on tasks, services and compose services. A run over its memory limit is killed and ends as `out_of_memory`; one that wants more CPU is slowed down (on macOS, compose services only). See [the docs](https://docs.runwisp.com/configuration/tasks/#max_memory).
- **Move from PM2 with one command.** `runwisp import pm2` turns your PM2 apps into `runwisp.toml`, memory limits included. See [From PM2](https://docs.runwisp.com/coming-from/pm2/).
- **Solarized and high contrast themes**, light and dark, in the web UI and the TUI.
- **Settings in the TUI.** Pick the theme, the time zone, who gets the mouse, and a beep for new failures.
- **Host RunWisp under a path**, such as `https://example.com/runwisp`, with `RUNWISP_BASE_PATH`.
- RunWisp Station gets the CPU time and memory each task used, and catches up on up to 7 days after an outage.

### Changed

- A `#` after a space starts a comment in `env_file` and `secrets_file`.
  Migration: put values that contain ` #` in quotes.
- The web UI has an animated flame logo and easier to read secondary text.

### Removed

- `runwisp import systemd`, as it could leave out settings without saying so. Jobs you already imported keep working. [From systemd](https://docs.runwisp.com/coming-from/systemd/) shows how to move a unit by hand.

### Fixed

- Stopping, timing out or restarting a run waits for all its processes to exit, and kills what is left after `graceful_stop`.
- Lowering `instances` on a reload stops only the surplus ones, and a FATAL service is tried again when its command or environment changes.
- Restarting a crashing service starts it at once, and stopping and starting it adds no extra restarts.
- Long `restart_delay` and `retry_delay` values are used as configured.
- `runwisp logs --json` and the REST API give the time of every line, for runs started from this version on.
- Log line numbers stay right after `log_max_size` drops earlier lines, and output that starts with `[ERR]` or `[SYSTEM]` shows as it is.
- Killing an SDK app ends its runs as `crashed`, and tasks with no app to run them as `skipped`, not `failed`.
- The TUI's `failed` filter finds every kind of failure, and its dashboard marks tasks that wait for your approval with `?`.

### Security

- Every line of a multi-line secret, such as a private key, prints as `[redacted]` in run logs.

## [1.15.0] - 2026-12-24

### Added

- **Run Claude Code and Codex as tasks.** Set `agent` and `prompt`, and the agent runs on a schedule or after a command that succeeded. With `agent_when = "failure"`, it explains why the command failed. See [AI agents](https://docs.runwisp.com/recipes/ai-agents/).
- **Chat with your agents.** An agent's run opens as a chat you can reply to, in the web UI and the TUI. With `agent_permissions = "ask"`, you're notified when it needs your approval, and you allow or deny the action in the chat.
- **CPU and memory history.** The web UI's new Resources page charts the machine over the last hour to 30 days, split by task. Each `run` task and service keeps its own history too: click the CPU and RAM in a run's header. `GET /api/system/usage` and `GET /api/runs/{runId}/usage` return the same data.
- At most two agent runs work at the same time, replies aside; `max_agents` under `[daemon]` changes that. With `RUNWISP_AUTH=off`, replying over the network needs `RUNWISP_ALLOW=agent-replies`.
- `runwisp list` shows when each task runs next, or that it is paused (`nextRunAt` and `pausedAt` in `--json`), while a daemon runs.

### Changed

- **Less than half the memory.** On Linux, an idle daemon uses about 14 MB instead of 35 MB.
- **A much faster TUI.** Each frame draws several times faster, so scrolling and following a busy log use less CPU.
- **CPU use is a share of the whole machine.** 100% means every core is busy, not one core, for tasks and runs in the web UI, the TUI, the REST API (`cpuPercent`) and `runwisp_task_cpu_percent`.
  Migration: divide alert thresholds on `runwisp_task_cpu_percent` by the number of cores, and stop dividing `cpuPercent` by it.
- On Linux, the host CPU in the web UI, the TUI, `GET /api/system` and `runwisp_daemon_cpu_percent` is the CPU actually used, not the load average.
- `runwisp reload` exits with an error when no daemon is running.
- `exitCode` is left out of the REST API and `--json` output until a run has ended. It used to be `0`.
  Migration: in scripts, read a missing `exitCode` as a run that has not ended.
- The overview in the web UI and the TUI counts paused and stopped tasks apart from healthy ones.
- A `cron` range that starts with `*` or `?` (such as `*-5`) is rejected.
  Migration: write what you meant, such as `0-5`, or `*` for every value. `runwisp validate` finds such lines.

### Fixed

- A retry that is waiting when RunWisp stops or crashes still runs after the next start, and a run cut off by a crash no longer counts the time RunWisp was down.
- Stopping a service while it starts or restarts stops all its instances. One whose process can't start goes FATAL after `restart_attempts` retries, and `healthy_after = "0s"` counts it as healthy as soon as it starts.
- Param values reach your command when `run` ends with a comment or `;`. `runwisp validate` warns when they would go to the wrong one, such as the `echo` in `backup.sh && echo done`.
- `runwisp run` and `runwisp logs -f` no longer skip lines when a task prints a lot at once, and cursor moves to enormous coordinates no longer grow the daemon's memory.
- On Linux, live CPU use counts short-lived child processes, and light use shows one decimal instead of 0%.
- Tasks and crontabs can use accounts from LDAP or SSSD.
- `runwisp takeover` works with systemd-cron, vixie-cron and dcron, and on openSUSE. It stops with an explanation when cron runs outside systemd.
- `runwisp takeover` keeps cron when a running daemon can't take the new config, and puts it back when RunWisp crashes on start.
- Files and lines cron itself ignores no longer stop `runwisp takeover`. With dcron and systemd-cron they still do, as those may run them.
- `runwisp takeover` stops when `/etc/cron.d` has files your cron runs but RunWisp doesn't read, such as `backup.sh` on Fedora, and starts cron again when it could stop only part of it.
- `runwisp service uninstall` hands promoted crontab lines back to cron, and names the right data folder, also when the service runs with its own `--config`.
- After a take-over, ticks that cron already ran are not reported as missed or run again, and jobs in `/etc/anacrontab` no longer run twice on Fedora, RHEL, Amazon Linux and Arch.
- `runwisp takeover` and `runwisp service install` set up a service that also starts where SELinux is enforcing, keep your binary when `/usr/local/bin/runwisp` links to it, and print full paths where sudo doesn't find `runwisp`.
- Run again, `runwisp takeover` picks up crontab edits, and both it and `runwisp service install` put the version you run them from in place.
- `include_cron` and `runwisp import cron` read random ranges such as `0~30 4 * * *`, lines that start with `-`, and jobs that first test for a file or folder that is missing now. `include_cron` also reads symlinks in `/etc/cron.d` that root owns.
- `runwisp import` reads `%%` in systemd units as a plain `%` and points out placeholders such as `%h` that it can't fill in. Like `runwisp service uninstall`, it leaves a config file it can't read alone.
- Config files saved by a Windows editor with a byte order mark load, also in `runwisp promote` and `runwisp import`.
- Commands with `--url` use the password you give them, even if you logged in with another one before, and need none when the daemon runs with `RUNWISP_AUTH=off`.
- `runwisp stop`, `pause` and `resume` say when there was nothing to do. `runwisp list` shows when a `run_on_start` task runs and prints whole descriptions when piped.
- Commands that only read no longer create a `.runwisp` folder.
- Clearer errors for a value of the wrong type in `runwisp.toml` (with its key, line and what belongs there), a bad `cron` expression, a wrong service key, a `--url` without `http://`, and a daemon or config file that is missing.
- The REST API answers 404, 409 or 503 instead of 500 for a removed task, a stopped service or a daemon that is shutting down, and webhooks send `exit_code` only once a run has ended.
- Needs attention and notifications show the whole task name, what happened and when, and a failing task shows when it runs next.
- The overview counts every failing task and running run, not only the ones it lists. In the web UI it also shows a task's last run however old it is, and a task with a run in progress as running.
- A run that was missed or skipped says why it never ran, and a service that has been up for long is no longer marked as unusually slow.
- A next run names its time zone only when its clock differs from yours.
- In the web UI, a link to an older run opens it, and filtering the list while one is open works, instead of showing an error page.
- The web UI's search in run output finds matches in all of a task's runs, however old, and says when a search failed.
- In the web UI's log, long wrapped lines no longer overlap, turning wrap on or off keeps your place, and the view keeps following a run that prints quickly.
- Discord notifications show `*`, `_` and backticks in commands and output as they are.
- A reload while services are starting can't crash RunWisp.
- The TUI keeps up with reloaded tasks and with runs and notifications changed elsewhere, shows a failed stop, pause or resume as an error, and lets you type `j` and `k` in the log search.

### Security

- A new system service always runs a binary that only root can change, also when you moved `runwisp` to `/usr/local/bin` yourself. For an existing service, run `sudo chown root /usr/local/bin/runwisp`.
- A param value can't run as a command in a fish script that ends with `;` or a comment, or in a script RunWisp can't parse. Such a run fails and says why.

## [1.14.0] - 2026-12-15

### Added

- Secrets set in RunWisp Station reach a run's environment like `[tasks.*.secrets]` and print as `[redacted]` in its logs. HTTP tasks from Station can use `${NAME}` to put an env value or secret into the URL, a header or the body.
- In the TUI, the selected notification shows its whole text, and in the web UI **Show more** expands a long one.
- Tasks in the REST API carry `lastEndedRun`, their newest run that ended.

### Changed

- A Station runner in Docker boots with quieter logs: no "pass --no-tui" hint, and the generated Web UI password is logged as info, not a warning, while the Web UI only listens inside the container.
- The web UI login screen sits on runwisp.com's teal smoke field, which follows your cursor and bursts where you click.
- With an authenticated `gh` CLI, the TUI's Star button stars RunWisp on GitHub right away and its star turns yellow. If you've already starred it, the button is gone.
- Quitting `runwisp demo` kills its tasks at once instead of waiting for them to stop, and the demo removes its temp files even when interrupted while seeding. Each new demo also clears out temp dirs that earlier demos left behind.
- The TUI dashboard uses the whole terminal, and its chart always covers the last 24 hours. Needs attention, Running now and Up next list more when there's room, and **+N more ↓** opens the rest in the task list, on the first task the panel left out. Recent activity is gone from the TUI dashboard; Runs has the same runs. (thanks [@jniggemann](https://github.com/jniggemann))
- Needs attention lists unread notifications below the failing tasks, with **+N more** for the rest, in the TUI and the web UI.
- The TUI dashboard stops widening at 180 columns and centers on wider terminals. Pointing at a bar in its chart shows that hour's runs, and the arrow keys move to the row above, below or beside the one you're on.
- The TUI's Debug page leaves the sidebar and opens with the `` ` `` key.
- In-app notifications no longer repeat the full run ID in their text; the card already links the run.
- In the web UI, read notifications are plain rows with a hollow dot, so the unread ones stand out, and opening a notification marks it read.
- Run lists show when each run started as the date and clock and how long ago, like `Dec 12 23:10  1d ago`, in the TUI and the web UI. The TUI's Runs page used to show only the age for the last day, and its task page and the web UI only the clock. In the web UI, the Runs page and a run's details show what triggered the run as a small icon, and a run's details show how long ago it started. A day-old run or notification now reads `1d ago` instead of `yesterday`.
- The TUI's keyboard shortcuts help is easier to scan: it is wider, each key sits right next to its description, and keys are bold with their separators dimmed.

### Fixed

- A task whose last run failed stays in Needs attention while a new run of it is in progress.
- One click on a TUI dashboard filter tab or **+N more** link acts on it; it used to take two.
- The TUI shows an `@every` task's real next run; it used to keep sliding forward with the clock.
- Backspace edits the TUI's task search and sidebar filter in terminals that send it as `^H`, and on an empty search it closes the search.

## [1.13.0] - 2026-12-10

### Added

- **The TUI gets a dashboard.** Everything the web UI overview shows, now in your terminal: runs hour by hour, CPU and memory, what needs attention, what's running, what's next, and every task. The full run history moves to its own Runs page, and notifications get their own page with an unread count in the sidebar.
- **Compose tasks run on Podman.** No Docker on the host? `[compose.*]` tasks and imports run with `podman compose`, through either docker-compose or podman-compose.
- **"The container was down" is its own outcome.** A run whose `compose_service` container isn't running ends as `container_down`, so "nothing ran" stands apart from a failed command. It counts as a failure and is retried like one.
- `runwisp validate` suggests a `[compose.*]` block when a task's `run` calls `docker compose` itself.
- The daemon warns at startup when it runs as PID 1 in a container, since it doesn't reap orphaned processes; run the container with `--init`.
- `runwisp demo` shows a progress bar while it seeds its month of history.

### Changed

- **Shutdown is fast.** Running tasks get their stop signal right away, services stop alongside them (dependents first), and everything shares one `shutdown_timeout`, now 8s by default. A stuck run is killed and recorded before Docker's 10s `docker stop` grace period runs out.
- **The web UI turns to frosted glass.** Dialogs, drawers, the page header and the sidebar cards blur whatever scrolls under them, and buttons, chips and list entries read as embossed glass in light mode too. Cards trade their borders for a soft shadow, with edges and titles lined up across the page.
- In dark mode the log console and the sidebar cards share the teal of the rest of the page.

### Fixed

- Stopping or timing out a task that runs in an existing container now stops the command inside the container, along with everything it started.
- `runwisp demo` seeds its history in seconds again.
- The overview's task health ring counts paused and stopped tasks as healthy, so it is full when the count beside it says every task is.
- Scrolling up from the end of a run's output no longer folds the task strip before unfolding it.
- On the All Runs list, a retry chip no longer runs under the run's usage meter.

### Security

- Signing in with the read-only viewer password no longer sets the address used for notification links when `external_url` is unset. Only an operator sign-in does. (thanks [@droyti46](https://github.com/droyti46))
- A launch ticket's `redirect` that decodes to a control character, such as `/%09/example.com`, now falls back to `/` instead of redirecting off-site. (thanks [@droyti46](https://github.com/droyti46))

## [1.12.0] - 2026-12-05

### Added

- **Web UI log console has a light theme now** - yeah, that's it.
- **Your whole day on the overview.** A chart of the last 24 hours of runs, hour by hour and coloured by outcome, with rings for task health and today's success rate. `GET /api/runs/activity` returns the same hourly counts.
- **Fold task groups in the web UI sidebar.** Click a group's name to fold it; the browser remembers it, and a folded group still shows how many of its tasks failed. The overview's task list can show one group at a time, and the pick stays in the address bar (`/?group=Backups`). ([#504](https://github.com/runwisp/runwisp/issues/504), thanks [@marckilgore-beep](https://github.com/marckilgore-beep))
- The web UI shows consecutive skipped runs of a task as one entry, "skipped 58×", with each skip's time and reason a click away.
- New task key `keep_skips` sets how many skipped runs a task keeps.
- `runwisp demo` includes `analytics-export`, an hour-long task on a 15-minute schedule, so skipped runs show up.
- The Laravel adapter says which filter skipped a run, such as `outside between('09:00', '17:00')` or the file and line of a `when()` closure.

### Changed

- **A brand new web UI.** Every page is redesigned: the app is floating cards on a calm page tone, buttons and badges are soft bevels instead of flat fills, and menus, popovers and the page header are frosted glass.
- `keep_runs` no longer counts skipped runs, so a task that skips often keeps its real history. Skipped runs are kept as far back as the kept runs reach, up to 10 times `keep_runs`.
- The PHP and JavaScript SDKs print a plain `runwisp password` as the way to get the dashboard password when RunWisp finds the data directory on its own.
- Running runs in the web UI's run lists no longer show live CPU, memory and output text on their row; select the run to see them. A service's instance number shows as a small tag on the right of its row. A failed run's row shows its exit code as `#137`.
- The runs list, the overview, and their filters and sorts stay fast with millions of runs in the history. The first start after upgrading adds indexes to the database, which can take a little while on a large history.
- `runwisp demo` tasks run at realistic speeds (a health check takes seconds, a search reindex about two hours) and print realistic output. The sample config uses every scheduling, supervision and notification feature, and the demo starts with a month of history and a few notifications in the bell.

### Fixed

- The web UI no longer switches to a newer run on its own when a schedule or the CLI starts one. It only jumps to runs you trigger from the web UI.
- Select all in the web UI's run lists selects every matching run, not only the loaded ones, and the count says so. You can untick and retick runs after selecting all, and undoing a delete restores every deleted run. With an output search active, select all picks only the runs that matched.
- When you undo a run deletion, the restored run and its logs stay available even if cleanup was about to remove them.
- If automatic cleanup fails to remove a run or its logs, RunWisp retries later. Cleanup messages count only the runs it successfully removed.
- Queued JavaScript SDK tasks respect the limit you set on how many runs can be active at once.
- Accented letters, emoji, and other characters stay intact in long lines of PHP SDK output.
- Reloading while RunWisp checks whether system cron is running no longer causes imported jobs to be missed or run twice.
- The dashboard shows the new timezone and next-run times after a timezone change and reload, even while the page stays open.
- Signing out stops live system and notification updates, even while the dashboard is still loading.
- `arg` and `option` parameter values are quoted correctly for tasks whose `shell` is fish. With an interpreter RunWisp doesn't recognise as a shell, a run that gets such a value fails instead of passing it on.
- The CLI and TUI check a remote daemon's certificate against trusted CAs when `--url` points at one behind a TLS proxy, and pin only self-signed certificates.
- Log search keeps your place as new runs appear or old ones are deleted. Later pages of results load faster when searching a large log.

## [1.11.0] - 2026-11-25

### Added

- **Find in the run log.** Ctrl+F searches the log of the run you have open, in the web UI and the TUI, even while the run is still printing.
- **Select a range of runs** with shift+click in the web UI and shift+↑/↓ in the TUI.
- **Sort runs by duration**, longest or shortest first: from the sort menu in the web UI, and with `o` in the TUI, which also gets oldest first. ([#484](https://github.com/runwisp/runwisp/issues/484), thanks [@kzshantonu](https://github.com/kzshantonu))
- **RunWisp notices when you edit a crontab.** After `crontab -e`, `runwisp status`, `runwisp list`, the TUI and the notification bell name the crontab that changed and say to run `runwisp reload`.
- **`--no-http`** on `runwisp daemon`, `runwisp` and `runwisp demo` runs the daemon without the HTTP port, for servers you only manage from the TUI and the CLI. ([#494](https://github.com/runwisp/runwisp/issues/494), thanks [@jniggemann](https://github.com/jniggemann))
- A run with no output whose command redirects it (`>> /var/log/backup.log`) says where the output went, in the web UI and the TUI.
- The TUI lists config warnings in full when you click the header's warning notice or press `w` on Home.

### Changed

- **Readable names for `crontab` jobs.** A short comment above a job names it (`# nightly backup` becomes `nightly-backup`), and names look past `sleep`, a piped `echo` and a bare `env`. Tasks from user crontabs and `/etc/cron.d` carry their source in the name, such as `report-ops`, so adding a crontab never renames a job that already runs.
  Migration: these tasks get their new name once on upgrade, and earlier runs stay under the old name. A `[[route]]` that still names the old task gets a warning on load; change its `match.task` to the new name.
- **`runwisp restart` works in Docker.** A daemon that isn't installed as a service restarts in place, in the same process (`docker exec <container> runwisp restart`), and a foreground daemon stays in its terminal. `SIGUSR2` does the same.
- **Quitting the TUI stops the daemon `runwisp` started**, instead of asking whether to keep it running in the background. Quitting asks first only when runs are in progress. To keep RunWisp running, install it with `runwisp service install` or run it in Docker.
- Crontab jobs ending in `>/dev/null 2>&1` (or `&>/dev/null`) run without that redirect, so their output shows in the run's log. Cron needed it to stop mail, and RunWisp sends none. The `runwisp takeover` plan says how many jobs had it dropped and how many still send their output to a file.
- A service whose `docker run --name` finds the name taken by a container started outside RunWisp takes that container over instead of failing with exit 125 in a loop: it attaches to a running one, and removes a stopped one and starts again.
- The PHP and JavaScript SDKs put a `.gitignore` in their data directory (`storage/runwisp`, `.runwisp`), so `git add .` no longer commits RunWisp's database and logs.
- `runwisp import` exits 1 when the config it printed or wrote won't load until fixed, such as a crontab line with a bad schedule. The draft is still printed or written.
- `runwisp demo --no-tui` runs the demo in the foreground until Ctrl+C.
- The SDK startup line reads "get the password with:" before the command, and the PHP SDK quotes the path only when it needs quoting.

### Security

- **Harder to brute-force, harder to lock you out.** A browser that has signed in before has its wrong passwords counted on its own instead of per IP, so someone guessing from the same IP or proxy can't slow down your logins.
- The daemon checks at most 2 passwords at once from new browsers, plus 1 kept for browsers that signed in before, so a login flood from many IP addresses can't take all the CPU away from your tasks or keep you out. A login that waits more than 10 seconds for its turn gets 503 with `Retry-After`.
- Signing in with the read-only password no longer clears the count of wrong passwords, so it can't be used to keep guessing the operator password.
- Wrong API tokens sent in the session cookie to `/api/auth/status` count toward the API token lockout, like on every other route.
- The daemon warns at startup when `RUNWISP_PASSWORD` or `RUNWISP_VIEWER_PASSWORD` is shorter than 12 characters.

### Fixed

- **`runwisp takeover` works in containers and on Alpine.** Without systemd as PID 1, it stops before writing anything and lists the steps to do by hand, and the held-jobs banner, `runwisp status` and `runwisp import cron` say to drop `cron -f` or `crond` from the container's CMD. On Alpine and other BusyBox systems, `takeover` and `include_cron` find the crontabs in `/etc/crontabs`, and a symlinked directory on a crontab's path no longer counts as world-writable.
- **Imported cron jobs run as the right user.** `runwisp import cron` of a per-user spool crontab (`/var/spool/cron/crontabs/www-data`) sets `user` to its owner, so the jobs no longer run as root. A piped crontab gets a note that its owner is unknown.
- **"command not found" is spelled out.** A run that exits 127 says so next to the exit code, and `runwisp import cron` notes a job whose program isn't on cron's `PATH` (`php` in `/usr/local/bin` in the PHP images). A run that couldn't start shows "didn't start" instead of exit code -1.
- **Next run times name their zone.** The web UI shows "(14:00 UTC)" when the zone isn't the browser's, so a Laravel schedule in UTC, or a daemon in another zone, no longer looks hours off.
- **`runwisp service install` and `uninstall` re-run themselves with sudo**, like `runwisp takeover`, instead of stopping with a "needs root" error. The system service starts with its generated password already in place, and `sudo runwisp password` prints it.
- `runwisp takeover` no longer runs `@reboot` jobs a second time on a machine where cron already ran them.
- `runwisp takeover` over SSH prints the `ssh -L` command that opens the dashboard from your machine.
- A crontab job for a user whose home directory doesn't exist (`www-data`'s `/var/www`) runs in `/` as cron does, instead of failing to start. Other tasks with `working_dir = "~"` fail with an error that names the missing home directory.
- "Run now" on a running task with `on_overlap = "skip"`, or on a task whose queue is full, answers 409 with the reason instead of a 500.
- Log search finds text that colour codes split, such as a red `error:`, and picking a TUI search result older than the loaded part of the log scrolls to it.
- When the system service installs a copy of a binary from your home directory, the home copy becomes a link to it, so `runwisp` and `sudo runwisp` run the same version.
- `runwisp service uninstall` gives cron back even when removing the unit fails. `runwisp service status` checks against the unit's own settings, so it no longer reports a false mismatch or an unwritable data dir.
- Crontab import: the `# m h dom mon dow command` legend no longer becomes a description, a bare `%` gets a note to write `\%`, a README is rejected as not a crontab, `0=Sun` reads as a job line, and line numbers match `crontab -l` on Debian.
- Takeover wording: it lists every job with its task and source and says overlapping runs now queue, a blocked takeover prints only what stops it, without sudo it says to run as root, and `runwisp promote` prints only the steps for your machine.
- Quieter `status`, `reload` and `validate`: no warnings about cron task renames, an empty `MAILTO` or jobs starting at the same second.
- CLI commands run as a normal user say to use `sudo runwisp` when only the system service runs. Commands that need `--yes` without a terminal say so and change nothing. `runwisp logs` on a task that never ran says so.
- The web UI task panel points crontab tasks at the crontab and `sudo runwisp reload`, and the tab title follows the page you're on.
- The TUI Home page no longer shifts a row when a notice appears, `runwisp demo` starts without a config warning, and the install script points at `runwisp takeover` when the machine has cron jobs.

## [1.10.0] - 2026-11-15

### Added

- On a terminal 143 columns or wider, the TUI Home run list also shows CPU, RAM and OUTPUT, with live CPU, memory and output lines for running runs. Home and the Web UI's Runs page color each run against its own task's usual run, and the Runs page shows the CPU, RAM and output bars. Running runs in the Web UI's run lists show the same live values. ([#467](https://github.com/runwisp/runwisp/issues/467), thanks [@jniggemann](https://github.com/jniggemann))

### Fixed

- The TUI redraws at most 60 times a second while following a busy log or event stream, instead of once per line, so it uses far less CPU.
- Failure notifications include the last lines of the run's output again.
- Restarting the daemon after a DST fall-back no longer reports the repeated hour's ticks as missed or runs them again.
- `import systemd` reads weekday ranges written as `Mon-Fri` in `OnCalendar=`, which used to import as a daily schedule.
- `import supervisord` turns `%%` into a single `%` in `command`, `environment` and `directory`, as supervisord does.
- Run durations in the Web UI no longer go negative when the browser's clock is behind the daemon's.
- The TUI log view no longer draws a row one column too wide when a line is cut right after an accented character.

## [1.9.3] - 2026-11-12

### Changed

- `import --write` adds to `runwisp.d/imported.toml` instead of replacing it, so you can import a few jobs at a time or from several sources. A job staged under the same name is replaced, and the summary lists what was kept and replaced.
- `import systemd` ends with the exact `systemctl disable --now` command for the imported units, and `service install` names systemd units still enabled under the name of a task.
- The import summary says how many jobs need review and names the ones that stop the config from loading. A refused `--write` names them too, with the file they came from.
- `import systemd` notes `OnFailure=`, `Condition…=`, `SuccessExitStatus=`, `Nice=` and output sent to a file, instead of dropping them silently. The note for a unit with several commands lists the ones left out.

### Fixed

- `import systemd` applies drop-ins (`NAME.timer.d/*.conf`, what `systemctl edit` writes), so an overridden schedule or environment is imported as systemd runs it.
- `import systemd` reads every systemd time span, such as `1d`, `1w` and `1h 30min`, which made `systemd-tmpfiles-clean.timer` fail to import.
- `import systemd` maps `TimeoutStartSec=` on a `Type=oneshot` unit to `timeout`.
- `import systemd` flags a `.service` that a `.timer` starts, pointing at the timer, instead of quietly turning it into a run-at-boot task.
- `import systemd` skips a `NAME.d` drop-in directory matched by a glob instead of failing.
- `import` no longer creates a `.runwisp` data directory in the working directory.

## [1.9.2] - 2026-11-08

### Changed

- A negative `warn_after`, `restart_delay` or `graceful_stop` in `[defaults]` is rejected with an error naming `[defaults]` instead of loading and being ignored.
- A reload restarts a running service only when a change reaches its process (command, shell, working directory, environment, user, limits, instance count). Edits such as its description, retention or restart policy apply without a restart.
- `failures` output patterns match the text without colour codes, so `^ERROR` also matches a coloured line.

### Fixed

- A `failures` output pattern also matches lines printed after the log reached `log_max_size`, so a run that printed the error past the cap is marked failed.
- Retention and the trash purge delete more than 32,766 runs at once instead of failing on every pass.
- A notifier URL that redirects with 301, 302 or 303 is reported as a failed delivery naming the new address, instead of counting as delivered while the message was lost. 307 and 308 redirects are still followed.
- In-app notifications on a host outside UTC are kept for `keep_for` and grouped over the right window, instead of being shifted by the time zone offset.
- The log viewer numbers lines correctly when the rotated `.prev` log file is empty.
- Stopping a task, or removing it in a reload, cancels a retry still waiting out its delay.
- `[storage] max_size` no longer deletes all finished runs when the logs of active runs and stray files alone exceed it. It keeps the history and logs a warning instead.
- Deleting more than 32,766 selected runs at once works instead of failing.
- The web UI catches up after the daemon restarts, after a long disconnect, and when another tab takes over the live connection, instead of missing runs and notifications from the gap. The live event stream sends a new `resync` event when a client must refetch its state.
- After the daemon is killed outside a service manager (`kill -9` from a shell), the next start stops the runs it left running, using each task's `stop_signal` and `graceful_stop`, and notes this in the run's log. The next firing no longer starts a second copy next to them.

## [1.9.1] - 2026-11-06

### Fixed

- A run stopped or timed out before its process started is recorded as stopped or timed out instead of failed, so `retry` doesn't run it again.
- A reload that raises `max_concurrent` on an `on_overlap = "queue"` task starts the queued runs right away instead of waiting for a running one to finish.
- `runwisp import cron` imports a `! test -x FILE || cmd` job as written instead of dropping it when FILE exists.
- `runwisp import cron` keeps `%` as written in anacrontab commands. Only crontab lines treat it as a newline.
- `sudo` hints that `runwisp` prints quote arguments containing spaces, so you can paste them as they are.

### Security

- The lockout after 20 rejected API or hook tokens no longer lets attempts through uncounted just under the limit, and it also counts API tokens sent in the session cookie.

## [1.9.0] - 2026-11-04

### Added

- `runwisp reload` on a RunWisp an SDK app started asks the app to read its tasks again, so a deploy reaches the schedule without restarting the worker. The PHP SDK adds `runwisp:reload` for Laravel, Symfony and CodeIgniter (`php runwisp.php reload` for a plain script); a deploy that broke the app fails the reload with PHP's error and keeps the running schedule.
- `runwisp:work` and `runwisp:check` in Laravel warn when a crontab still runs `schedule:run` or `schedule:work`, since that runs every scheduled task twice.
- `[daemon] api_tokens` and `viewer_api_tokens` accept static bearer tokens for the REST API, full and read-only, so scripts and monitoring can call it without logging in. A reload applies changes.

### Changed

- A Laravel schedule entry whose `description()` is a sentence is now named after its command or job and keeps the sentence as its task description. Tasks that were named from such a description get new names, so their run history starts fresh.
- `runwisp status`, `password`, `reload` and the other commands that talk to a daemon find an SDK app's daemon from the app's root, in `storage/runwisp`, `var/runwisp` or `writable/runwisp`, without `--data`.
- When an app supplies the config, `runwisp list` shows the app's tasks, `runwisp validate` points to the app's own check command, and the TUI points to `runwisp status` for config warnings instead of `runwisp validate`.
- The same-second warning lists at most 5 task names, and for SDK tasks says to set `jitter` in each task's options.
- The PHP and JavaScript SDKs note "(listening on all interfaces)" in the dashboard line when the host is `0.0.0.0` or `::`, and `runwisp:check` prints warnings after the task list.
- `runwisp import cron` names a PHP framework line such as `php artisan payments:reconcile` after its subcommand (`payments-reconcile`) instead of `php`, and turns a leading `cd DIR &&` into the task's `working_dir`.

### Fixed

- Runs that Laravel skips (`when()`, `skip()`, `between()`, maintenance mode, `withoutOverlapping()`) are recorded as skipped, not succeeded.
- `config/runwisp.php` reads `RUNWISP_*` through `env()`, so the settings still apply after `php artisan config:cache`. If you published it before, republish it or wrap its values in `env()` the same way.
- The JavaScript SDK reports a daemon that resets the connection mid-answer as "RunWisp hung up during ...", not a bare `read ECONNRESET`.
- The PHP SDK reports a daemon that stops mid-answer as "RunWisp hung up during ...", instead of taking the cut-off body as the answer.
- A command run as a user that cannot open the daemon's socket says the daemon belongs to another user and names `sudo -u <owner> runwisp ...`, instead of suggesting you start a second daemon.
- `runwisp status` words the changed-config notice as an included or env file when an app supplies the config, since there is no `runwisp.toml`.
- `runwisp takeover --dry-run` run from a binary under `/tmp` prints the whole plan and lists the binary path as the blocker, instead of stopping before the plan. It still exits non-zero.
- On macOS, `runwisp service install` refuses a binary or data directory under `/tmp` or `/var/tmp` like it does on Linux, also when the path resolves to `/private/tmp`.
- `runwisp service uninstall` removes the password and environment drop-ins it saved beside the systemd unit, and prints the config and data paths it leaves in place.

## [1.8.0] - 2026-10-26

### Added

- PHP SDK, `runwisp/runwisp` on Packagist: define tasks in plain PHP, or run the Laravel, Symfony or CodeIgniter 4 scheduler under RunWisp with `runwisp:work`. `#[RunWisp\Task]` on a command, job or closure adds task keys such as `retry_attempts`, and `runwisp:check` lists the tasks with their next runs and validates the config before you deploy.
- `runwisp import systemd` reads `.timer` units and turns each timer and the service it starts into one scheduled task.
- A hook `run` takes `tail=N` and returns the last N lines of the run's log with the run, so a CI job holding only a hook token can show why a run failed.
- `runwisp start`, `stop` and `restart` take `--token` (or `RUNWISP_HOOK_TOKEN`) with `--url`, so a task that runs as another user can restart a service through its hook token.
- `runwisp status` and `runwisp list` take `--url` and `--password` to ask a remote daemon, and `RUNWISP_URL` now applies to them too.
- Runs record how many lines they printed. The TUI run list has an OUTPUT column and the Web UI's task page a third bar next to CPU and RAM, both amber when a run printed far more or far less than the task usually does, such as a silent backup that printed a warning. ([#436](https://github.com/runwisp/runwisp/issues/436), thanks [@jniggemann](https://github.com/jniggemann))
- A task's run durations are colored like CPU and RAM in the TUI run list and the Web UI's task page: amber from 1.5× the task's usual run, red from twice it. The TUI task details show the usual duration. ([#437](https://github.com/runwisp/runwisp/issues/437), thanks [@jniggemann](https://github.com/jniggemann))
- `[daemon] heartbeat_url` pings a dead man's switch such as healthchecks.io every minute, so you hear about it when the daemon itself is down.
- A `recovered` notification tells you when a task succeeds after a failed run. It goes wherever the task's failures go, the bell included.

### Changed

- `runwisp demo` starts on a free port when 9477 is taken, unless you passed `--port`.
- The Web UI shows times in 24-hour format everywhere, including cron schedules ("At 03:15") and run list dates.
- A service that exits 0 before `healthy_after` counts as a failed start, so a command that daemonizes goes FATAL instead of restarting forever. Its run log says a service must stay in the foreground.
- `runwisp service uninstall` lists the tasks and services that stop running before it asks, and puts back the crontab lines `runwisp promote` commented out.
- `runwisp takeover` saves a stable Web UI password the way `service install` does, instead of leaving one that changes on every restart.
- `runwisp run` ends with a line saying how the run ended, such as `Task failed reason=timeout duration=6s exit=1`.
- Tasks that start at the same second are reported in one warning line, and any notifier now answers the warning about a crontab's `MAILTO`.
- `runwisp import supervisord` with no file reads `/etc/supervisor/supervisord.conf` or `/etc/supervisord.conf`, and `runwisp import cron` with nothing on stdin says what to pipe in.
- `runwisp import cron` notes jobs that redirect their output to a file, since RunWisp can't show that output.
- `runwisp list` shows each service's live state, such as `FATAL`, and `runwisp status` lists the services that gave up restarting.
- The update check is skipped when the `CI` environment variable is set, so a daemon in a test pipeline never contacts concierge.runwisp.com.
- A compose service whose container already runs from `docker compose up` attaches to that container instead of starting a second one, and runs its own container from the next restart.
- A run killed by a signal RunWisp didn't send names the signal in its log, also when the shell reports it as exit 128+n (such as 137), and a `SIGKILL` points at the kernel's out-of-memory killer.
- `runwisp takeover` says to run `sudo runwisp reload` after `crontab -e`, since an edit waits for a reload.
- `runwisp import cron` suggests a `[services.*]` table for an `@reboot` job that never exits, and a job that writes its output to a file keeps a comment saying so above its table, also after `runwisp promote`.
- `runwisp import systemd` finds a unit by name, such as `backup.timer`, in the systemd unit directories, and with nothing on stdin it says what to pass instead of importing an empty service.
- An unknown key like `retrys` suggests the key you likely meant (`retry_attempts`).
- A service now tries 10 failed starts in a row before it goes FATAL, about 5 minutes with the default backoff, instead of 3. Set `restart_attempts = 3` to keep the old limit.

### Fixed

- Scheduled tasks run on time after the system clock jumps (`date -s`, an NTP step, a VM snapshot restore or a laptop waking up), instead of waiting out the old interval.
- `runwisp restart` and `runwisp service install` no longer count toward systemd's crash-loop limit, so restarting a few times in a row no longer hands the jobs back to cron.
- `@runwisp/js` in an Astro app under pnpm finds the runwisp binary in the built server instead of failing at startup with "could not run runwisp".
- `@runwisp/js` in a Nuxt app on the `node-cluster` preset stops its tasks on SIGTERM and lets running ones finish, instead of hanging for 30 seconds and killing them.
- `withRunWisp()` fails the build with `output: "export"`, where the tasks would never run.
- The "could not run runwisp" error says when `@runwisp/js` was bundled into the app and that it belongs under `dependencies`.
- `nuxi preview` keeps the data of a Nuxt app using `@runwisp/js` in the project's `.runwisp`, not in `.output`, which the next build deletes.
- `@runwisp/js` apps with many fast tasks no longer slow the daemon down: the app asks for next run times at most once a second instead of after every run.
- A task that throws a value that can't be printed (its `stack` or `message` getter throws) fails its run instead of crashing the app.
- A task that prints in a tight loop no longer takes down every run in the app. Output is sent in batches, and past 256 MB waiting to be sent, that task's lines are dropped with a note in its log.
- A task file's process (`schedule(cron, "./job.js")`) gets `SIGKILL` once `graceful_stop` runs out, stop signals reach the processes it started, and they all exit when the app dies.
- A run the app skips because the previous callback ignored its stop signal is recorded as `skipped`, not `failed`.
- Under Bun, an app crash from an unhandled promise rejection writes its stack trace into the logs of the runs in progress, as under Node.js.
- `task()` and `service()` reject a missing callback, `schedule()` rejects a task file that doesn't exist, and registering a task after `close()` throws instead of being silently ignored.
- `close()` logs what it is waiting for when a callback keeps running.
- The Overview no longer overflows the screen on phones when a task has a long name, and a long group name no longer spills out of its card.
- A long task name no longer squeezes the header search box until its shortcut hint overlaps the badges beside it.
- A timed-out run no longer shows "Exit -1" on the Overview, and its task reads "Last run timed out" instead of "Last run failed".
- Run lists show statuses like "Start failed" instead of "Start_failed".
- A filtered run list that matches nothing says so and offers to clear the filters, instead of "No runs yet".
- The "end of output" marker stays visible after a very long line, and a run that printed nothing says so instead of "Waiting for logs...".
- Dates in another year include the year, so a next run "in 1 year (Feb 29)" names which February.
- The Notifications page shows its name in the header.
- Notifications no longer say "exit -1" for a killed run or "after 0s" for a run under a second, and number service instances from #1.
- `runwisp service status` no longer reports a healthy system service as degraded with `Linger: OFF`; linger only applies to `--local` services.
- Importing a crontab installed with `crontab -` no longer turns cron's `# DO NOT EDIT THIS FILE` header into the first job's description.
- Importing a crontab no longer turns a commented-out job above a live one into its description, and `runwisp import cron` flags a missing user column only when the sixth field is a real account that isn't also a program (`find`, `rsync`, `certbot`).
- The Web UI no longer logs a blocked JavaScript `eval` in Firefox on first load.
- A task the kernel kills for running out of memory no longer stops the whole systemd service and every other task with it. Run `sudo runwisp service install` again to update an existing unit.
- `runwisp restart` checks the config first and leaves the daemon running when the config is invalid, instead of stopping it for one that can't start.
- Live logs and Web UI updates stream through nginx as they happen, instead of arriving in one burst.
- A non-root `runwisp list` or `runwisp run` on a box with the system service says to use sudo, instead of failing on a missing `runwisp.toml`.
- Opening a dropdown menu in the Web UI no longer scrolls the page. ([#435](https://github.com/runwisp/runwisp/pull/435), thanks [@dahool](https://github.com/dahool))
- A failure that comes back after a successful run alerts again and gets a new bell row, instead of being held in the earlier failure's `coalesce_window`.
- `runwisp takeover` ends with the upgrade command for the binary the service runs, not for the copy in your home directory.
- Errors from the daemon, like a rejected `runwisp reload`, print the reason instead of the raw JSON response.
- The Web UI shows a task's next run in the timezone its schedule uses, so "next run in 7 hours (02:30)" agrees with "At 02:30".
- `runwisp service install --local` no longer calls the password file it saved root-owned.
- `runwisp` without a terminal and without a `runwisp.toml` fails right away with a hint, instead of leaving an empty `.runwisp` directory behind.

## [1.7.1] - 2026-10-19

### Fixed

- `include_cron` reads `/etc/anacrontab`, so the `cron.daily`, `cron.weekly` and `cron.monthly` jobs anacron runs show up as tasks that catch up once after the machine was off. `runwisp takeover` reads it and retires anacron along with cron, and re-running it adds `/etc/anacrontab` to the `include_cron` an earlier take-over wrote.
- `runwisp takeover` run without root re-runs itself with sudo, and ends by printing the dashboard address and how to get the password.
- Crontab jobs get clearer task names: `run-parts /etc/cron.hourly` becomes `cron-hourly`, and `if …; then …` lines are named after the program they run instead of `if`. Tasks already read from a crontab may change name, starting a new run history.
- `runwisp takeover` without root no longer asks for a sudo password just to look around, and no longer reports "no cron jobs" on a box that has them.
- Hints to run `sudo runwisp …` name the full binary path when sudo can't find `runwisp` on its own (for example in `~/.local/bin`).
- `runwisp password` and other commands that can't reach a daemon say when RunWisp runs as the system service, and `runwisp password` no longer creates a `.runwisp` folder in the current directory.
- Distro cron lines that do nothing on the machine, like `test -x /usr/sbin/anacron || …` on a box with anacron, are no longer imported as tasks. `runwisp import cron` and `runwisp takeover` list them as left out.
- The daemon no longer warns on every start about Debian's `/etc/cron.d/.placeholder` or the `crontabs` directory under `/var/spool/cron`.

### Security

- A system service never runs a binary a normal user can replace: `takeover` and `service install` copy such a binary to `/usr/local/bin/runwisp` and run the copy.

## [1.7.0] - 2026-10-15

### Added

- **`@runwisp/js` for Node.js apps**: an npm package that runs your node-cron tasks under RunWisp, so every run is recorded with its output and exit code and shown in the Web UI. Swap the import and keep your `schedule()` calls, or define tasks and services with every `runwisp.toml` key. See [From node-cron](https://docs.runwisp.com/coming-from/node-cron/).
- `@runwisp/js` plugs into NestJS (replacing `@nestjs/schedule`), Nuxt and Next.js (running Nitro's `scheduledTasks` and Vercel Cron jobs), and Astro.
- Tasks and services take `sdk = true` to run inside an app that defines them through an SDK, and `runwisp daemon --app` reads its config from that app.
- **`runwisp upgrade`** updates RunWisp the way you installed it (Homebrew, apt, dnf, npm/bun/pnpm/yarn, or the install script) and can restart the daemon now, once it is idle, or later.
- **`.deb` and `.rpm` packages** for x64 and arm64. They add the RunWisp apt or dnf repository, so regular system updates keep RunWisp current.
- **Read-only access**: `RUNWISP_VIEWER_PASSWORD` adds a second password that can view tasks, runs and logs but can't trigger, start, stop, pause, delete or reload. The Web UI and TUI hide those controls for it, and `runwisp password --viewer` prints or generates it. See [Authentication](https://docs.runwisp.com/operations/auth/#read-only-access).
- **`warn_after`** on a task sends one notification when a run is still going after that long, without stopping it. It goes wherever failure alerts go, or to any `[[route]]` that lists `long_running`.
- **Docker-friendly by default**: `[daemon] log_output` (or `RUNWISP_LOG_OUTPUT`) prints task output to the daemon's stdout as `task | line`, and the Docker image turns it on, so `docker compose logs runwisp` shows your job output. The image also runs RunWisp under `tini` to reap processes tasks leave behind.
- A task with `compose_service` and `run` can leave out `compose_file` when RunWisp runs in the same compose project; it needs only the Docker socket.
- `runwisp` next to a compose file offers a starter that schedules jobs in the running stack, then one that imports its services.
- `runwisp import ofelia` converts Ofelia jobs, from an INI config or `ofelia.*` compose labels, into tasks.
- Cron expressions accept `L` (last day of the month), `LW`, `15W` (nearest weekday) and `FRI#3` / `FRI#L` (nth or last weekday).
- `runwisp validate --explain` describes each schedule in plain words and lists its next 3 firings in the scheduler's zone, marking times a daylight saving change moves or skips.
- `runwisp validate` and daemon startup suggest a `jitter` when three or more tasks would start at the same second.
- The TUI run list shows each run's CPU time and peak memory, colored by how it compares with the task's usual run, so an unusually heavy run stands out. ([#398](https://github.com/runwisp/runwisp/issues/398), thanks [@jniggemann](https://github.com/jniggemann))
- The TUI task info (`i`) shows the task's timeout, log limit, retention and usual CPU and memory, and opens with the first lines of its `run` command; press `c` for the whole command. ([#399](https://github.com/runwisp/runwisp/issues/399), thanks [@jniggemann](https://github.com/jniggemann))
- `runwisp import cron` names jobs that Bun's `Bun.cron()` wrote into a crontab after their title.

### Changed

- The TUI, `runwisp --help`, CLI messages, the startup banner and log lines share the Web UI's teal brand colors, readable on light and dark terminals.
- A finished run's header in the TUI reads `CPU 0.3s · RAM 3.3 MB`, and shows just the memory on a narrow terminal.
- A scheduled `compose_mode = "run"` job leaves the service's ports and network alias to the running stack, so it runs side by side with it.
- When a `compose_service` container isn't running, the run log names the compose project RunWisp searched and how to point it at the right one.
- `runwisp validate` checks that each task's `compose_service` exists in its `compose_file`.
- **Details** in the Web UI writes long durations in days: `keep_for = "120d"` rather than `"2880h"`.
- The **Star** button on the TUI Home screen works from the keyboard: press ↑ from the top row, then Enter.
- Builds from source skip the update check and `runwisp upgrade`.

### Fixed

- Tasks and services with `compose_file` run in the compose file's own project, like `docker compose up` in that directory, so a scheduled job joins the stack's network and named volumes and can reach `db` and its data. A `[compose.<alias>]` block does the same unless it sets `project_name`.
- The TUI log search (`/`) shows its results consistently and, like the shutdown spinner, uses the TUI's own colors.
- RunWisp is published to npm again with this release.
- `@every` takes whole seconds; an interval such as `1500ms` is reported as a config error.
- `runwisp validate` runs without creating a data directory.

### Security

- The login rate limit counts only wrong passwords: the first 5 are free, then the wait grows to at most 90 seconds, so signing in again, opening the Web UI from the TUI and remote CLI calls never get locked out.
- RunWisp warns in its log and in the notification bell when requests arrive through a reverse proxy that isn't in `[daemon] trusted_proxies`, with a link to the setup docs.

## [1.6.0] - 2026-10-10

### Added

- **A new Web UI task page**: a strip at the top tells you what the task is doing and what comes next, such as the next run, a failed last run, or which service instance gave up and why, with the task's actions right next to it.
- Each run in the Web UI run list shows small CPU and RAM bars, colored by how it compares with the task's usual run, so an unusually heavy run stands out.
- **Details** on the Web UI task page shows the task's configuration in `runwisp.toml` key names, including its `run` command and environment.
- Scrolling a run's output folds the task strip into the top bar to give the log more room. Scroll back up to bring it back.
- `[daemon] name` gives each daemon a name you recognize in the TUI, the Web UI, the browser tab title and notification footers, in place of the fingerprint. `name = "${HOSTNAME}"` uses the machine's hostname. ([#389](https://github.com/runwisp/runwisp/issues/389), thanks [@jniggemann](https://github.com/jniggemann))
- Notification links work out of the box: without `external_url`, RunWisp links to the address you last signed in to the Web UI from.
- Cron tasks accept `autostart = false`: the schedule starts paused until you resume it from the Web UI, the TUI or `runwisp resume`.
- Cron ranges can wrap around: `22-2` in the hour field runs from 22:00 to 02:00, and `FRI-MON` runs Friday to Monday.
- The TUI sidebar marks each task that is running, whose last run failed, or that is paused or stopped, and the run header shows a failed run's exit code.
- `GET /api/tasks` includes each task's newest run (`lastRun`), its `run` command, and for services the state of every instance with its failed starts and last exit code (`service`).
- The TUI Home screen has a small **Star** button that opens the GitHub repo.

### Changed

- Stop, Start and Pause are on the task header in the TUI and on the task strip in the Web UI, so you don't have to open a run first.
- Run usage reads `CPU 1m 52s · RAM 48 MB`: CPU time the run used, and its peak memory.
- A daemon bound to any loopback address, such as `127.0.0.2` or `::1`, is treated as local: it serves plain HTTP by default and skips the exposed-address warning.
- The Web UI dashboard shows a stopped service as **Stopped** instead of idle.
- The Web UI run header on the task page fits on one line. Facts that don't fit move into a ⋯ menu.
- The TUI run list is easier to scan: each run leads with its start time instead of repeating the task name, a successful run reads `success`, and long statuses use shorter words (`log full`, `start fail`, `shutdown`).
- The TUI shows run durations the same way notifications do (`3m 4s`, `12s`, `0.5s`), and runs started in the last 30 seconds read `just now`.
- The TUI quit dialog colors **Shut Down** as the destructive choice.
- Web UI and remote CLI sessions use a simpler signed token instead of a JWT. Browsers and `runwisp --url` clients sign in once more after upgrading.

### Fixed

- HTTP tasks connect through a host's other addresses when the first one is unreachable, such as a broken IPv6 route, instead of failing.
- `runwisp run --standalone` exits non-zero when the run failed on an output match, even if the process itself exited 0.
- Following a run's log with `runwisp run --url`, `logs -f` or `--attach` reconnects when the connection drops mid-stream instead of aborting while the task is still running.
- `runwisp list` and the TUI log search cut long text on characters, not bytes, so accented text is no longer shortened early or split mid-character.
- Importing a crontab with `HOME=` sets each job's `working_dir` to that directory.
- Importing supervisord `environment=` and `directory=` fills in `%(program_name)s` and flags expansions RunWisp can't resolve, as it already did for `command=`.
- The daemon stops promptly when a notifier is unreachable. A failing delivery gets its current attempt and is reported in the bell, instead of retrying until `shutdown_timeout` runs out.
- Services with `instances` get `RUNWISP_INSTANCE_INDEX` with every backend, not only with compose.
- Pressing Ctrl+C on `runwisp logs -f` or `--attach` stops cleanly instead of sometimes reporting `lost the connection to the daemon`.
- `runwisp demo` without a terminal stops right away and points at `--no-tui`, instead of leaving a demo daemon running in the background.
- The TUI fits narrow terminals: the help bar drops the least useful hints first and always keeps `? help` visible, and the run list drops the Trigger and Duration columns instead of cutting off their headers, with status badges lined up.
- TUI help and parameter dialogs wrap long descriptions under their text instead of at the left edge.
- The TUI notifications panel and the sidebar filter say so when they have nothing to show.
- Pressing Enter on a run in the Web UI runs list selects it once instead of twice.
- At boot, a service with `depends_on` starts as soon as its dependency has exited with no restart coming, instead of waiting out the full readiness window.
- Compose tasks and services no longer fail with `docker compose unavailable` when `docker compose version` takes more than 2 seconds to answer on a busy or slow machine.

## [1.5.1] - 2026-10-08

### Added

- **Homebrew**: `brew install runwisp/tap/runwisp` installs RunWisp on macOS and Linux, and the tap updates with every release. `runwisp service install` from a Homebrew install keeps working after `brew upgrade`.

### Fixed

- `runwisp restart --attach` follows only the new runs, and `runwisp logs` and `--attach` report a stopped run as `run ended` instead of `run failed`.
- The **Download log** button in the Web UI saves the run's log again instead of failing.
- Opening a link to an older run in the Web UI no longer adds one to the run count or skips a run when you scroll further down the list.
- A restart no longer reports missed runs and re-runs a cron task whose run history was deleted by `keep_runs`, `keep_for`, `max_size` or by hand.
- A cron task you remove from the config and later add back starts fresh, instead of reporting the time it was gone as missed runs and re-running them.
- Searching runs for a task name with `_` in it finds that task.
- `runwisp import systemd` skips a comment line inside a multi-line `ExecStart`, as systemd does, instead of adding it to the command.
- `runwisp import supervisord` reads keys indented under their section as separate keys, as supervisord does, instead of folding them into the previous value.
- `runwisp stop` and `runwisp restart` wait for the whole shutdown, services and then tasks, instead of reporting a still-exiting daemon as stuck.
- No new run starts while the daemon is stopping its services at shutdown, including cron, retries, queued runs and jittered runs.
- A daemon installed with `runwisp service install` is no longer killed by systemd or launchd partway through a long shutdown. Run `runwisp service install` again to update an existing install.
- A stopped service offers **Start** instead of **Restart** in the Web UI and the TUI after a page reload, in other tabs, and when you reopen one of its runs.
- `max_queued = 0` means no run waits in line, as documented, instead of quietly becoming the default of 100.
- Failed actions in the Web UI, such as a rejected config reload, show the daemon's reason instead of a bare status code.
- Tasks whose names differ only in punctuation, like `db-backup` and `db.backup`, no longer share a sidebar highlight or page header in the Web UI.
- Editing an `env_file` written as `~/...` marks the config as changed.
- The TUI opens a single-instance service's new run when it starts while you are viewing that task.
- The TUI colours run statuses the same everywhere: timeouts, start failures and unhealthy runs show as failures, and a status cut short in a narrow terminal keeps its colour.
- The TUI picks up a new `timezone` after `runwisp reload`.
- `runwisp stop` and `runwisp restart` no longer treat a daemon running as another user as already stopped.

### Security

- `runwisp tui --url` pins the daemon's TLS certificate on first connect, like `runwisp run --url`, and refuses to connect if it changes.
- Each GitHub release also carries its signed build provenance as `runwisp.intoto.jsonl`.

## [1.5.0] - 2026-10-07

### Added

- **The Web UI works on your phone**: check why a job failed without reaching for a laptop. Tap a run and its log fills the screen, the back arrow takes you to the list. On narrow windows the sidebar tucks into a menu, and up to 1600px wide you can fold the sidebar and run list away to give the log more room.
- The Web UI and the TUI show live CPU and memory use for running tasks and services, and each run records its peak memory and CPU time. Live use is also exported as the `runwisp_task_cpu_percent` and `runwisp_task_memory_bytes` metrics.
- The Docker image writes a starter `runwisp.toml` on first start when you mount an empty config directory at `/etc/runwisp`.
- `runwisp start`, `stop` and `restart` take `--attach` to follow the targets' logs right after, like `runwisp logs -f`. ([#345](https://github.com/runwisp/runwisp/issues/345), thanks [@hash-bang](https://github.com/hash-bang))

### Changed

- `runwisp reload` now applies notifiers, routes, `[notify]`, `[storage]`, and `[daemon]` settings including `timezone`, and lists them on `~ setting` lines. Only a few `[daemon]` keys, such as the TLS and metrics settings, still need `runwisp restart`.
- Single-instance services show their run history beside the log like every other task, and **Stop Service** is now **Stop**.
- The update check also reports how RunWisp was installed (`docker`, `npm`, `npx`, `script` or `other`), nothing else is added. `check_updates = false` still turns it off.
- A plain-HTTP request to the HTTPS port is redirected to the `https://` URL instead of getting "Client sent an HTTP request to an HTTPS server.".
- Quitting the `runwisp demo` TUI shuts the demo daemon down instead of asking whether to keep it running. Use `runwisp demo --no-tui` to keep it in the background.
- `runwisp import` maps systemd `Restart=` and supervisord `autorestart` onto the `restart` key (`on-failure` and `unexpected` become `on_failure`, `no` becomes `never`), and reads `no`, `off` and `0` as supervisord's "don't restart". `Restart=on-success` becomes `never`, since it never restarts after a failure.
- The "update available" release-notes link in the Web UI and the TUI opens [runwisp.com/releases](https://runwisp.com/releases/).
- When `runwisp.toml` has unapplied edits, `runwisp status` now points at `runwisp reload` instead of `runwisp restart`.

### Fixed

- The Web UI opens the login prompt when your session expires while a page is open, so run lists and notifications don't stop updating.
- The Web UI keeps a single live stream when a page subscribes during a reconnect.
- Log search paging moves past a hit on the first line of a log instead of returning it again.
- Line counts and tail views stay correct for running or killed runs whose log has a line of 64 KiB or more.
- A notification that groups repeated failures now links to the latest run.
- Copying a run ID in the Web UI works when the dashboard is served over plain HTTP.
- A search hit opened in a running run's log is scrolled to once, so new output doesn't pull the view back.
- `runwisp run` exits 1 when a run is marked failed but the process exited 0 or never started, such as a `failures` output pattern match, a timeout the task handled, or a skipped run.
- `runwisp import` reads supervisord configs the way supervisord does (inline `;` and `#` comments are dropped, and a comment or blank line doesn't end a multi-line value), keeps matched quote pairs in crontab environment values, writes control characters in commands as valid TOML, and reads systemd `ExecStart` arguments the way systemd does (quotes, escapes, `$$`, `%%`), quoting them so the shell passes them on unchanged while `$VAR` and `${VAR}` still expand.
- `runwisp import systemd` leaves out an `EnvironmentFile=-path` that doesn't exist yet (with a note), no longer turns `TimeoutStopSec=0` into an immediate kill, uses the last of `TimeoutSec=` and `TimeoutStopSec=`, and no longer lets a comment ending in `\` hide the next line.
- The systemd unit written by `runwisp service install` keeps a literal `$` in the binary, config or data path.
- Two daemons can no longer end up sharing a data dir when one starts as another stops.
- Failures held back by notification coalescing are sent as a summary when the daemon stops, instead of being dropped.
- RunWisp starts when the data dir belongs to another user (a Kubernetes `fsGroup` volume, a group-writable bind mount) and warns that its permissions are looser than 0700.
- `runwisp stop` and `restart` recognize a running daemon by its PID file lock, so a recycled PID or a renamed binary is no longer mistaken for the daemon.
- Schedules that can never fire, such as `0 0 30 2 *`, and `@every` intervals under one second are now rejected by `runwisp validate` and on load or reload. Day-of-week ranges like `sun-7` are accepted.
- On shutdown the daemon now waits until tasks that ignore the stop signal have been killed before it exits, so no child process is left running.
- A service reloaded into a plain task and back to a service is started again.
- A run refused for low disk space, or killed by a signal, now says so in its log.
- Overlapping runs of a compose task in run mode each get their own container, and one no longer removes the other's.
- A run no longer fails to start when a cleanup pass removes its log directory at the same moment.
- A queue-policy task that a reload removed and re-added while a run was still going could leave its queued runs waiting forever.

### Security

- HTTP task logs hide URL credentials and query values, and a redirect to another host no longer carries credential headers or the original URL along. SSRF checks also reject deprecated IPv4-compatible IPv6 addresses.
- Browser CSRF checks refuse a plain `http` page on the same host when the daemon is reached over HTTPS, and a non-Bearer `Authorization` header (such as a proxy's Basic auth) no longer exempts a request from them.
- When secret values overlap in run output, such as one being a prefix of another, each is now fully masked.
- Slack notifications escape `&`, `<` and `>` and keep task output inside its code block, so output can't produce `@channel` mentions or links.

## [1.4.0] - 2026-10-05

### Changed

- Quitting the TUI no longer asks about the daemon when it attached to one that was already running, such as a service or `runwisp tui`. The keep running / shut down choice only appears when the TUI started the daemon. ([#326](https://github.com/runwisp/runwisp/issues/326), thanks [@jniggemann](https://github.com/jniggemann))
- Release binaries and Docker images are now built with Go 1.27.1, and the bundled SQLite driver, Docker client and other dependencies are on their latest releases.

### Fixed

- Web UI pages now show loading skeletons while data arrives, instead of flashing a blank screen, a false "No runs yet", or the task you just left.
- The TUI shows run and next-run times in the daemon's timezone, even when it runs in a container or under a service user in another zone. ([#329](https://github.com/runwisp/runwisp/issues/329), thanks [@jniggemann](https://github.com/jniggemann))
- The TUI sorts task groups by group name and shows a task's `description` in its detail view (`i`). ([#327](https://github.com/runwisp/runwisp/issues/327), [#328](https://github.com/runwisp/runwisp/issues/328), thanks [@jniggemann](https://github.com/jniggemann))
- The TUI reconnects to the run-event stream when the daemon was not ready at the first retry, search results jump to the matching log line, and older log lines load when you scroll to the top with the mouse wheel or on a rotated log.
- Changing the run list's status filter in the TUI now clears the run selection, so bulk actions only touch runs you can see.
- Stopping a run, or a selection of runs, now follows `manual_trigger = false` the same way stopping its task does.
- `/metrics` follows `runwisp reload`, and answers `500` when the run totals can't be read instead of reporting zeros.
- A log or event stream past the connection limit now gets `503`, and a log stream for an unknown run gets `404`.
- Unknown `/api/` paths now return a JSON `404` instead of the web UI page.

### Security

- Behind `trusted_proxies`, the client IP is now the first address from the right of `X-Forwarded-For` that isn't a trusted proxy, so the login and hook rate limits apply per real client.
- With `RUNWISP_AUTH=off`, state-changing requests that a browser marks as coming from another origin are now refused.
- Compose-backed services no longer hang on start when the Docker engine stops responding; the leftover-container check now gives up after 10 seconds.

## [1.3.1] - 2026-10-01

### Security

- Release binaries and Docker images are now built with Go 1.26.8 and patched `golang.org/x` modules, which fixes known vulnerabilities in the standard library, including a critical `crypto/tls` certificate validation bug.

## [1.3.0] - 2026-09-30

### Added

- **Service health checks**: an optional `[services.<name>.health_check]` command decides when an instance is healthy and stops it as `unhealthy` when it keeps failing, so `restart` brings it back. It reuses task keys (`cron`, `timeout`, `failures`, `retry_*`).
- Release tarballs, checksums and Docker images now ship with signed build provenance you can check with `gh attestation verify`.
- **`failures` accepts `output:<regex>` tokens**: a run whose stdout or stderr matches the pattern is marked failed, even if it exits 0. For example, `failures = ["+output:(?i)error"]`.
- **Pause a cron task's schedule** from the schedule chip on its Web UI page, `p` in the TUI, `runwisp pause`/`resume`, or `POST /api/tasks/{task}/pause` and `.../resume`. Skipped ticks are not caught up, manual runs still work, and the pause survives reloads and restarts. Needs `manual_trigger = true`; `runwisp status` lists paused tasks.
- **`runwisp logs <target...>`** prints the output of tasks, services, and runs from the CLI (`-n N` for the last lines, `-n +N` for the first), or follows it live with `-f`. `--json` prints one record per line for scripts. ([#313](https://github.com/runwisp/runwisp/issues/313), thanks [@hash-bang](https://github.com/hash-bang))

### Changed

- TUI status messages now appear as a toast in the bottom-right corner, red for failures, instead of in the help bar.

### Fixed

- `runwisp run` no longer gives up on a task that prints nothing for hours and exits 0 while it is still running.
- After `runwisp takeover`, if systemd gives up restarting RunWisp, cron is unmasked and started again, so the box is never left without a scheduler.
- Uninstalling or rolling back a take-over restores cron to the state it was in before: a cron you had masked stays masked, and a stopped one is not started.
- The daemon now exits non-zero when it shuts down because of a fatal error (the server failing to start, a crash in a background worker), so systemd and launchd restart it. `runwisp stop` and SIGTERM still exit 0.
- Config and crontab edits (`import`, `takeover`, `promote`) are now power-loss safe, write through a symlinked `runwisp.toml` instead of replacing the link, and keep the file's owner when run as root.
- The headless startup warning about a generated password no longer claims the Web UI can't be logged into; it points to `runwisp password`.
- `runwisp takeover` now warns when a crontab sets `MAILTO` that cron mail stops, and points to notifications.
- The advice for held cron jobs now says to disable cron, not just stop it. A stopped cron that is still enabled kept the jobs held with nothing running them.
- On WSL and in containers where systemd isn't running, RunWisp no longer trusts `systemctl` to decide whether cron is live, so a running cron keeps its jobs held instead of both schedulers running them.
- The live event stream no longer drops an event published at the moment a web UI tab or the TUI connects, so a run starting right then shows up without a refresh.
- `run_on_start = "boot"` runs a task once per machine boot, or per container start, instead of on every daemon start. `true` keeps its current meaning.
- Cron `@reboot` jobs and systemd `Type=oneshot` units imported by `runwisp import`/`takeover` now use `run_on_start = "boot"`, so a daemon restart or update no longer runs them a second time in the same boot.
- `runwisp takeover` no longer says "Nothing to do" while the RunWisp service is stopped and cron is masked; it starts the service instead. `runwisp stop` now warns when stopping leaves cron masked by a take-over, so no jobs run.
- `runwisp import --write` no longer writes a config that fails to load. When a line can't be converted, it exits non-zero, names the line, and writes nothing.
- A cron expression with `*/N` in the day-of-month or day-of-week field now matches both day fields, as cron does: `0 0 */2 * 1` fires on odd days that are Mondays, not on every odd day plus every Monday. This affects `[tasks.*] cron` as well as imported crontabs.
- Crontabs read by `runwisp import cron` or `include_cron` no longer turn `TZ=` into the task's `timezone`; it goes into `env`, since cron only passes it to the job. `CRON_TZ=` is kept in `env` too, and sets `timezone` except on Debian/Ubuntu, whose cron ignores it.
- A cron job with the same command as a job in another crontab, or for another user, now runs as its own task (renamed, like `backup-zeta`) in `include_cron`, `runwisp takeover` and `runwisp import cron`.
- `runwisp takeover` now lists a symlink in `/etc/cron.d` as a job that won't run and stops on it, since RunWisp doesn't read cron sources through symlinks.
- The TUI now shows a Delete button on failed runs, next to Retry. ([#298](https://github.com/runwisp/runwisp/issues/298), thanks [@jniggemann](https://github.com/jniggemann))
- The TUI run header fits an 80-column terminal: its Stop, Retry, and Delete buttons were pushed off-screen.
- In the TUI, opening a notification whose run was deleted now says the run no longer exists, instead of closing the panel and showing nothing. ([#306](https://github.com/runwisp/runwisp/issues/306), thanks [@jniggemann](https://github.com/jniggemann))
- In the TUI, stopping a service from a run opened on the Home page now works.
- In the TUI, restarting a service now leaves the old run and opens the fresh instance (or returns to the task), instead of staying on the dead run with a Stop button.
- The Web UI task list now picks up `runwisp reload` without a page refresh.
- Long task names no longer wrap onto a second line in the Web UI top bar; they are cut short instead.
- Notifications for a run killed by `log_on_full = "kill"` now say so instead of reporting the kill signal's exit code.
- Jittered tasks that share a cron tick no longer start two at once at the tick. They now take turns whatever order the scheduler hands them over in.

## [1.2.0] - 2026-09-28

### Added

- **Hooks**: a task's or service's `hook_tokens` let CI or a webhook run, start, stop, or restart it via `POST /api/hooks/tasks/{name}/<action>` with a bearer header or `?token=`, without the dashboard password. A token can be limited to some actions; rejected tokens are rate-limited per IP; runs show up as triggered by `hook`.
- `POST /api/tasks/{task}/start`, `.../stop`, and `.../restart` accept `?wait=true`, returning once the run finishes (or, for stop, once every run has ended).
- **ntfy, Gotify, and Pushover notifiers**: new `type = "ntfy"`, `"gotify"`, and `"pushover"` send failure alerts to your phone with a couple of keys and a built-in message.

### Changed

- In the web UI, runs that start, finish or get deleted while you watch now animate in the run history and the overview's Recent activity: new runs slide in with a brief highlight, removed runs fade out, and the rest of the list slides to make room. Clicking through runs stays instant.
- The overview's Recent activity now lists finished runs only; queued runs no longer flash in and out of it.

### Fixed

- `@every` tasks no longer lose runs on the night the clocks go back. An interval that divides an hour evenly (`@every 5m`, `30m`, `1h`) had its runs in the repeated hour recorded as `dst_skipped` instead of executed.

## [1.1.0] - 2026-09-26

### Added

- **`runwisp start`**, plus `stop`/`restart` now also accept a task or service target: `runwisp start|stop|restart <target...>`. A target is a name, a shell-style glob (`'*'` for everything), or — for `stop` — a run ID. Multiple targets can be given at once. `--url`/`--password` (or `RUNWISP_URL`/`RUNWISP_PASSWORD`) dispatch to a remote daemon, same as `runwisp run`. ([#261](https://github.com/runwisp/runwisp/issues/261), thanks [@hash-bang](https://github.com/hash-bang))
- `start`/`stop`/`restart` now work on tasks, not just services: `start` triggers a run (no-op if one's already active or queued), `stop` cancels the active run and drops anything queued, `restart` does both in sequence. `manual_trigger = false` now locks all three verbs for tasks too, matching services.
- New `POST /api/tasks/{task}/start` endpoint.
- **The Web UI asks for quick feedback** after an hour of uptime, at most once a month: a one-tap rating plus an optional note, sent to the maintainers. It can be dismissed, and `check_updates = false` turns it off.

### Changed

- `POST /api/tasks/{task}/stop` and `.../restart` now act on plain tasks instead of returning 400 Bad Request.
- Notification emails now use RunWisp's colours instead of a generic blue theme.

### Fixed

- Subcommand `--help` output now ends with the pointer to the machine-readable agent docs when it isn't a terminal.
- A jittered crontab task that RunWisp takes over after the system cron daemon stops now keeps its `jitter` start-spread instead of firing at the raw tick until the next reload.
- A log stream requested with a negative `from` larger than the replay limit now replays the newest lines instead of the oldest, so no lines go missing before the live tail.
- Notification durations no longer render as "60s" or "59m 60s"; they round up to "1m" or "1h".
- `runwisp import cron` now warns about a user column on `@reboot`, `@daily` and other `@`-shorthand lines (suggesting `--system`) instead of importing the username as the command.
- Live output from programs that redraw the screen no longer marks every line after an over-long line as a continuation.

## [1.0.1] - 2026-09-23

### Added

- **`runwisp run` now accepts `--param key=value` (repeatable)** to supply task parameter values from the CLI, matching what the REST API, Web UI, and TUI already support.
- **The Web UI's stale-config banner now has a Reload button**, applying `runwisp.toml` changes without switching to the CLI or TUI.
- **`runwisp validate` and daemon startup now warn** when a `[compose.*]` block would import RunWisp's own service, or a bind-mount source that doesn't exist from RunWisp's point of view.

### Fixed

- Web UI login now works over plain HTTP on non-localhost addresses (e.g. a LAN IP), where browsers hide WebCrypto.
- The Web UI login screen no longer clears the password field when you're rate limited.
- The Web UI no longer flashes offline every few seconds when served over unsigned HTTPS.
- **Long group and service names in the TUI sidebar no longer overflow the panel** — they're truncated to fit. ([#267](https://github.com/runwisp/runwisp/pull/267), thanks [@hash-bang](https://github.com/hash-bang))
- `on_overlap = "kill"` with `max_concurrent > 1` now cancels only the excess runs instead of killing every live run when triggers arrive faster than runs stop.
- A day-of-week cron step like `1/2` now includes Sunday (matching vixie cron) instead of silently dropping it, so imported crontabs keep their full schedule.
- An explicit `timeout = "0s"` or `jitter = "0s"` on a task now opts out of an inherited `[defaults]` value (run with no timeout / no jitter) instead of being overridden by the default.
- Outbound notification retries now honor the retry budget when a channel keeps returning HTTP 429, instead of retrying forever and stalling that channel.
- The first failure after a coalesced window-close summary now pages immediately instead of being folded into the next summary.
- The in-app notification stream now drops its oldest buffered update under backpressure, keeping a busy client's unread count current.
- Age-based retention now evicts the oldest runs first when a task's expired backlog exceeds one cleanup batch.
- The daemon now refuses to start if it cannot mark crash-orphaned runs interrupted, instead of leaving them stuck as "running" forever.
- The Web UI login form now offers proper autofill/save hooks, so password managers (Firefox, Chrome, Bitwarden, 1Password) prompt to save and can autofill the password.
- `retry_attempts` and `restart = "on_failure"` now respect the unit's `failures` policy, so narrowing `failures` (an exit-code range, a dropped reason) narrows what gets automatically retried or restarted.

## [1.0.0] - 2026-09-20

### Added

- **Update check** — the daemon checks for a newer release and shows an amber indicator next to the version in the Web UI and TUI. Never auto-updates; opt out with `[daemon] check_updates = false`.
- **Per-service stop and restart from the CLI** — `runwisp stop <service>` stops one service and `runwisp restart <service>` restarts it (starting it if it was stopped), leaving the rest of the daemon running.
- **`[services.*]` can set `manual_trigger = false` to lock a service against manual stop, restart, and start**, from the CLI, REST API, Web UI, and TUI, until you edit `runwisp.toml` and reload.
- **`runwisp import systemd` converts systemd `.service` units into `runwisp.toml`** — a unit with `Restart=` becomes a service, a `Type=oneshot` unit a task — flagging anything it can't model (multiple `ExecStart`, `Type=notify`, sandboxing, socket activation) with inline `# TODO`s. See [From systemd](https://docs.runwisp.com/coming-from/systemd/).
- **`[daemon] trusted_proxies`** sets the reverse-proxy CIDR allowlist in TOML; the `RUNWISP_TRUSTED_PROXIES` env var still works and overrides it. Catch-all ranges (`0.0.0.0/0`, `::/0`) are rejected at config load.
- **`runwisp service install` now sets a stable Web UI password.** With auth on, it persists a password into a `0600` drop-in beside the unit — a freshly generated one (printed once), or your own `RUNWISP_PASSWORD` if you set it at install time — so a managed daemon no longer mints a new password — logging every session out — on each restart. Re-installing never rotates it.
- **`runwisp service install` now carries your `RUNWISP_*` environment into the service** — `RUNWISP_AUTH`, `RUNWISP_TLS`, `RUNWISP_PASSWORD`, and the rest, into a `0600` drop-in beside the unit, refreshed on every re-install. A systemd unit or launchd plist never inherited these before, so they were silently dropped. ([#251](https://github.com/runwisp/runwisp/issues/251), thanks [@hash-bang](https://github.com/hash-bang))
- **`[defaults]` now accepts `restart_delay`, `restart_backoff`, `catch_up`, and `graceful_stop`**, so you can set these fleet-wide once instead of repeating them on every unit.
- **Compose per-service overrides (`[compose.<alias>.<svc>]`) can now set `failures`**, matching what `[services.*]` already allows.

### Changed

- **The `agent-guide` subcommand is replaced by a machine-readable docs pointer.** Running `runwisp --help` in a non-interactive shell now appends a link to `https://docs.runwisp.com/llms.txt` for AI coding agents.
- **`runwisp reload` now warns when it leaves a service stopped whose definition has `autostart = true`**, pointing you at `runwisp restart <service>` — a reload reconciles definitions but never starts a stopped service.
- **The dashboard drops the runner-facts strip.** The instance fingerprint now sits in the sidebar footer beside the version, and uptime is now one of the overview stat panes.
- **The dashboard's "running now" stat pane is now "total runs"**, showing every run ever recorded with compact large numbers (e.g. `55.6k`, `1.4m`). The overview "Up next" list shows the next five upcoming tasks with a `+N more` footer for the rest.
- **`treat_missed_as_failure` and `exit_codes` are replaced by one `failures` key** on `[defaults]`, `[tasks.*]`, and `[services.*]`. List the outcomes that count as a failure — end-reason names (`failed`, `timeout`, `crashed`, `missed`, `stopped`, …) and exit codes or inclusive ranges (`"42"`, `"1-23"`) — to drive the failed stat, UI badges, the runs-browser **Failed** filter, and per-task `notify`. A bare list replaces the inherited set; prefix every token with `+`/`-` (`["-missed"]`, `["+stopped"]`) to add or drop a single outcome without restating the default. Exit `0` is always success and any non-zero exit is `failed`; there's no success-code allowlist anymore. See [What counts as a failure](https://docs.runwisp.com/configuration/tasks/#what-counts-as-a-failure).
- **`[compose.*]` `include` and `exclude` are replaced by one `services` key.** Bare or `+name` entries keep only those services; `-name` entries drop them; the two polarities are mutually exclusive.
- **`notify_on_failure` and `notify_on_success` are replaced by one `notify` key** on `[tasks.*]`, `[services.*]`, and compose overrides. It pages when the unit's `failures` policy classifies a run as failed; route any non-failure outcome (a success ping, a timeout-only escalation) with an explicit `[[route]]`. See [Per-task notifications](https://docs.runwisp.com/notifications/per-task/).
- **`restart` and `restart_attempts` are no longer accepted on `[tasks.*]`** — both are now rejected at load. A task re-runs a failed run with `retry_attempts`/`retry_delay`/`retry_backoff`, which are fully tunable; `restart` stays on `[services.*]` for instance supervision.
- **`[[route]]` `match.kinds` now speaks the same outcome vocabulary as `failures`** (`failed`, `timeout`, `crashed`, `log_overflow`, `stopped`, `missed`, … plus `service.fatal`, `log.disk_pressure`) instead of the `run.*` stream names, added a first-class `match.failure = true` that matches any run classified as a failure, and dropped the derived `match.severity` axis. See [Notification rules](https://docs.runwisp.com/notifications/routes/).
- **Run history now distinguishes `ui` (Web UI / TUI "Run Now") and `cli` (`runwisp run`) from a raw `api` REST call**, instead of tagging all three the same way.
- **`on_overlap` is now rejected on `[services.*]`** (and compose per-service overrides): it was a silent no-op there, since a service's concurrency is `instances`, not overlap.
- **`[scheduler] timezone` moved to `[daemon] timezone`.** The single-key `[scheduler]` table is gone; a config that still has one fails to load with a hint pointing at `[daemon]`.
- **Every task/service-only key now rejects with a pointer to the right section** (e.g. `restart` under `[tasks.*]`, `cron` under `[services.*]`), not just the handful that already did.
- **`[services.*]` can now set `restart`** (`never` / `on_failure` / `always`, default `always`), matching what a compose-imported service's per-service override already allowed.
- **Every duration field (`timeout`, `retry_delay`, `graceful_stop`, `jitter`, etc.) now accepts `d` (days) and `w` (weeks)**, not just `keep_for` — matching what the schema already advertised.
- **`GET /api/daemon`'s `tasks` list now returns the same full task shape as `GET /api/tasks`** (description, timeout, retry/restart settings, and more), instead of a separately-trimmed subset.
- **`GET /api/runs` gained an `isFailure` query parameter**, matching the `isFailure` field already accepted in bulk-operation request bodies.
- **`POST /api/runs/bulk/delete` now reports the runs it skipped for being active** in a `skipped` list, instead of silently dropping them from the `affected` count; deleting a single active run still returns a `409`.
- **The auth endpoints (`/api/auth/status`, `/api/auth/challenge`, `/api/auth/login`, `/api/auth/launch-ticket`) are now documented in the OpenAPI spec** (`runwisp openapi`), so API clients get generated request/response types instead of guessing the shape.
- **`GET /api/notifications/stream` has been removed.** Notification events already ride the unified `GET /api/events/stream`.
- **`GET /api/notifications/unreadCount` is renamed to `GET /api/notifications/unread-count`**, so every REST path uses kebab-case. The `unreadCount` JSON field is unchanged.
- **`catch_up` is now an integer and `max_catch_up_runs` is gone.** The value is how many missed cron ticks to re-fire on startup: `0` (was `"skip"`), `1` (was `"latest"`, the default), or `N` to replay up to `N` (replacing `"all"` + its separate cap). Anything above `1` still requires `on_overlap = "queue"`. See [Missed ticks](https://docs.runwisp.com/concepts/scheduling/#missed-ticks-catchup).
- **`notify.coalesce_outbound` is gone; `coalesce_window = "0s"` now disables outbound coalescing** (one message per event). The bell still coalesces on its default window.
- **`[notify] keep_occurrences` is renamed to `coalesce_limit`.** It also controls how often a suppressed event is force-forwarded to outbound channels, which is now documented.
- **`graceful_stop = "0s"` and `retry_delay = "0s"` are now honored literally** instead of silently falling back to the defaults — so `graceful_stop = "0s"` means kill immediately and `retry_delay = "0s"` means retry with no delay.
- **`stop_signal` now takes only the canonical `SIGxxx` spelling**; bare names like `TERM` are rejected. Use `SIGTERM`, `SIGINT`, etc.
- **Setting `[daemon] metrics_listen` now enables metrics on its own** — you no longer also need `metrics_enabled = true`.
- **`[notifiers.*]` now rejects fields that don't belong to the notifier's `type`** (e.g. `host`/`port` on a `type = "slack"` block) instead of silently ignoring them.
- **`GET /api/tasks/{taskName}/runs` has been removed.** Use `GET /api/runs?taskName=<name>`, which returns the same result.

### Fixed

- **A daemon crash no longer leaves an attached TUI's terminal filled with garbled escape sequences.** A panic in a daemon goroutine is now turned into a clean shutdown that restores the terminal instead of corrupting it.
- **Config validation errors for `[services.*]` entries now say "service"** instead of mislabeling the entry as a "task".
- **The dashboard System resources chart now backfills its history on load** instead of only drawing new samples as they stream in.
- **An ad-hoc dispatch request can no longer trigger a `[services.*]` entry**, which could have reserved it an extra instance outside its restart policy — it only checked `manual_trigger` (always true internally for services), the same gate the REST/UI/CLI trigger paths already close with a service-kind check.
- **A remote `service:remove` request could delete a TOML-defined `[services.*]` entry**, desyncing the running task set from `runwisp.toml` with no way back short of a daemon restart. It now only removes services that were remotely declared in the first place.
- **`runwisp run --standalone` now honors `manual_trigger = false` and refuses to run a `[services.*]` entry**, matching the guard the daemon already enforces.
- **`tls = "off"` is now rejected when `tls_cert`/`tls_key` are also set**, instead of being silently overridden into HTTPS.
- **The failure badge and "Failed" filter could go stale for a run updated live over SSE**, since the push validation was silently dropping the run's failure classification. Fixed by validating the full run shape.
- **A transient database error while marking crashed runs at boot is now retried** a few times before giving up, instead of silently skipping crash recovery for that boot.
- **Cron jitter for a task without its own `timezone` was placed using the host OS's timezone instead of `[daemon] timezone`.** The two now agree, so jittered tasks land on the intended point of the schedule.
- **Run filters and retention cutoffs compared timestamps as text instead of as time.** A run created in a timezone other than the daemon's own could sort or filter incorrectly around a `createdAfter`/`createdBefore` boundary, or near the host's own DST transition. Timestamps are now normalized to UTC before being stored or compared.
- **Retention pruning a run now publishes `run.deleted`**, so an open dashboard reflects the deletion live instead of only after a refresh.
- **`GET /api/runs/{runId}/log/raw` no longer buffers the whole log in memory before responding**, closing off a memory-exhaustion risk on very large logs.
- **Daemon shutdown now closes open SSE connections** (`/api/events/stream` and the log streams) instead of leaving their handlers running past the shutdown deadline while other subsystems tear down.
- **`runwisp import supervisord` could write an invalid `stop_signal`** (e.g. from `stopsignal=CONT`) with no warning, instead of flagging it like every other field it can't map.
- **A run rejected for a full queue (`queue_full`) no longer offers a "Rerun" action in the TUI.** Like a skipped or missed run, it was never actually executed.
- **The TUI now shows an error when a service stop or restart is rejected**, instead of silently dropping it into the debug log.
- **Status labels for underscore end reasons (e.g. `log_overflow`) rendered as one unbroken word.** They're now humanized the same as every other status.

### Security

- **Secret values (`secrets` / `secrets_file`) are now redacted from a run's captured output** before it's persisted or streamed over the API, swapping the literal value for `[redacted]`. Best-effort: a secret the process transforms or splits across lines before printing can still slip through.

## [0.16.4] - 2026-09-09

### Fixed

- **A shell or compose task whose backgrounded child escapes the process group (e.g. via `setsid`) could hang a stopped or timed-out run forever**, holding its output pipes open past the tracked process's own exit. They're now force-closed after a bounded grace period.
- **A log rotation failure (e.g. a filesystem error) now stops output capture and marks it in the run's log**, instead of silently letting the log keep growing past the configured `log_max_size`.
- **A task removed by `reload` while a run was still draining could be resurrected and re-triggered by a restart racing the drain window.** Removal now evicts the task from lookup immediately; the drain no longer leaves a window where the old task is both "gone" and still reachable by name.
- **A service-definition update racing a concurrent reload could silently discard one of the two changes** (last write wins on a stale read). The update is now applied atomically against the task's current definition.
- **A crash landing between a run starting and its "running" status reaching disk could cause the run to execute twice on restart**, instead of being correctly marked crashed. The status write is now durable before the process is allowed to spawn.
- **`catch_up = "all"` combined with `on_overlap = "skip"` or `"kill"` is now rejected at config load.** That combination silently replayed only the first missed tick (or repeatedly killed and restarted the replay) instead of running every missed tick as documented; use `on_overlap = "queue"`.
- **A `[tasks.*]` entry with `restart = "on_failure"` that keeps failing immediately now gives up after `restart_attempts` consecutive failures** (new task-level key, default 3, same as services) instead of restarting forever; the last run is recorded `start_failed`.
- **`max_catch_up_runs` now has an upper bound (10000)** instead of accepting any value, which could try to fire tens of thousands of catch-up runs back-to-back after a long outage.
- **A `[[route]]` rule with `match.kinds = ["notify.delivery_failed"]` is now rejected at config load**, instead of silently accepting a rule that can never fire — that event always bypasses routing and goes straight to the in-app bell.
- **Explicit `restart_attempts = 0`, `healthy_after = "0s"`, or `restart_delay = "0s"` were silently overridden back to the built-in defaults instead of being honored.** All three now keep the literal value you set.
- **`import supervisord` now explains an omitted `autorestart` the same way it already explained an explicit `autorestart=unexpected`** — both default to an always-on RunWisp service that restarts on any exit, not just unexpected ones, and previously only the explicit form got a note.
- **Secret files (PID file, JWT secrets, self-signed TLS cert/key) are now written atomically**, so a crash mid-write can no longer leave a corrupted secret on disk; a mismatched TLS cert/key pair from an interrupted regeneration is now detected and regenerated automatically.
- **`keep_for`/`keep_runs` retention and soft-delete purging now remove a run's log file before deleting its database row**, matching the existing storage-cap cleanup path. A crash between the two steps can no longer leak an orphaned log file that nothing will ever clean up.
- **`runwisp service install` on systemd now warns instead of claiming success when the daemon crash-loops immediately after start.** `enable --now` returns as soon as the process forks, so a config that fails only at runtime used to print a plain "Installed and started." either way; it now polls `is-active` first and points you at `journalctl` when the unit isn't actually up.
- **A run's log file failing to fsync on close is now logged instead of discarded**, and `POST /api/notifications/{notificationId}/{read,unread}` now rejects a malformed ID with `422` instead of forwarding it to storage, matching every other ID path parameter.
- **A run status update racing a deleted row (e.g. a manual delete mid-run) now surfaces as a logged persistence failure** instead of silently no-oping, so the in-memory and on-disk state can no longer diverge without a trace.
- **Two runs of the same task landing in the same wall-clock second (concurrent `instances`, or a retrigger a moment after a scheduled fire) could resolve to the same log file path and silently corrupt or lose one run's output.** Log filenames now use the full run ID instead of a 4-character suffix, which can no longer collide.

## [0.16.3] - 2026-09-02

### Fixed

- **A run that finishes during a clean daemon shutdown now always has its final status and exit code persisted to run history.**
- **`import supervisord` now correctly parses an `environment=` value where whitespace separates `=` from the opening quote** (e.g. `FOO= "bar,baz"`).
- **The TUI's event stream now resumes from where it left off on reconnect** (daemon restart, network blip).
- **A container task that finishes cleanly no longer sometimes logs a spurious "failed to stop container gracefully" warning.**
- **A run ended by daemon shutdown, or skipped by the DST fall-back dedup, no longer triggers a false "run failed" notification**, and a daemon-shutdown stop is now described as such in the notification body instead of always reading "Stopped manually."
- **A queued run under `on_overlap = "queue"` now keeps its restart attempt count when it restarts from the queue**, instead of resetting to attempt zero and skipping the configured backoff escalation.
- **A run left queued when its task is removed, redefined, or the daemon restarts now always gets a final `run.failed` event and a terminal status in run history**, instead of sometimes vanishing from the live view with no end state recorded.
- **Missed-run catch-up across a DST fall-back no longer double-counts the repeated wall-clock hour as extra missed runs.**
- **A run search filter longer than the length cap no longer risks splitting a multi-byte character mid-codepoint when truncating.**
- **A genuine disk error while capturing a task's output now stops the writer and marks where output was lost**, instead of silently dropping output line by line for the rest of the run.
- **Fixed two log-rendering bugs affecting tasks with progress bars/redraws or a pager-style alternate screen (`less`, `htop`, `vim`): a cursor-down move no longer reorders surrounding lines, and exiting the alternate screen no longer leaves later output stuck as ephemeral and never saved to the log.**

## [0.16.2] - 2026-08-29

### Fixed

- **A task removed by `reload` and then re-added by a later `reload` now resumes as a normal running service**, instead of coming back with all instances stopped.
- **Log rotation no longer deletes the previous rotated segment (`.log.prev`) when the rename that replaces it fails**, and a failed write to the active log file no longer advances its line/byte counters as though it had succeeded.
- **A notifier's `retry_budget` now applies to SMTP and sendmail notifiers too**, not just Slack, Discord, Telegram, and webhook.
- **The unread-notification badge no longer overcounts after a failed "mark read" action**, even if a newer update for that notification had arrived while the request was in flight.
- **Local CLI/TUI streaming connections (log tail, event stream) are no longer subject to the same per-IP cap as remote clients** — only the overall connection limit still applies to them.
- **`reload` no longer silently restarts a service the operator had stopped (or that had exhausted its retry budget) when only its config changed.** A changed service now recycles its running instances in place, leaving a stopped or fatally-failed service exactly as it was.
- **Killing a task's Docker/Podman container during shutdown or a `graceful_stop` no longer hangs indefinitely if the container engine itself stops responding.**
- **Fetching a run's log or searching logs now returns a proper error instead of a misleading "not found" when the underlying storage lookup itself fails.**
- **A rejected config write (failed validation on `reload`) now rolls back through the same crash-safe atomic write every config write uses**, instead of a plain in-place write that could leave the file corrupted if interrupted mid-rollback.
- **A notifier's `retry_budget` is now honoured even when a single delivery attempt hangs**, by capping the HTTP client's own timeout to the configured budget.
- **Redefining a plain task as a service on `reload` now starts the new service like any newly-added one and lets the in-flight run finish under its old definition**, instead of cancelling that still-draining run.
- **A coalesced notification now states how many repeats it stands in for** (`×N`), so a folded burst of failures no longer reads as a single occurrence.
- **A hung (not merely down) Docker/Podman engine no longer blocks container-task startup indefinitely** — the first-connect probe is now time-bounded, so one wedged engine can't stall every other container task's start.
- **`import supervisord` now merges a `[program]` that appears in more than one included file** (last value wins, as supervisord itself assembles it), instead of importing it twice as `web` and `web-2`.

## [0.16.1] - 2026-08-28

### Fixed

- **Missed-run catch-up no longer misses gaps on tasks with `run_on_start`.** The daemon now anchors catch-up detection to the last run recorded before boot, rather than a run created during startup.
- **`reload` and `SIGHUP` now apply a task's `treat_missed_as_failure` change immediately**, instead of requiring a full daemon restart.
- **Fixed line numbering on `.log.prev` after 2+ log rotations**, once the run had finished.
- **`import cron`/`import supervisord` no longer drop or corrupt data on plausible input.** A supervisord `environment=` value containing an apostrophe or stray quote (an English contraction, `O'Brien`) no longer swallows every subsequent `KEY=value` pair; a system crontab's user column now accepts uppercase account names (`Deploy`, not just `deploy`).
- **A jittered task with `on_overlap = "queue"` no longer leaks a stale in-flight slot when its queued run is orphaned by a `reload`** that removes or reconfigures the task.
- **Fixed the runs list occasionally showing a duplicate or skipping a row** when a run started, finished, or was deleted live while the list was loading its next page.

## [0.16.0] - 2026-08-23

### Added

- **`GET /api/tasks/{taskName}` returns a single task** without paging through the full task list.

### Changed

- **The CLI command that runs a task once is now `runwisp run <task>`** (was `runwisp exec`), matching the `run =` config key and freeing `exec` from colliding with `compose_mode = "exec"`.
- **Disable authentication with `RUNWISP_AUTH=off`** (was `RUNWISP_NO_AUTH=1`), matching the `tls = "off"` convention. `RUNWISP_AUTH` and `RUNWISP_PASSWORD` remain mutually exclusive.
- **`[notify]` retention keys are now `keep_notifications` and `keep_for`** (were `history_keep` and `history_keep_for`), matching the `keep_runs` / `keep_for` vocabulary tasks already use.
- **`[notify]` knobs `retry_budget` and `keep_occurrences`** (were `default_timeout` and `occurrence_ring`) name the outbound retry cap and the coalesce-occurrence count by what they do rather than by their implementation.
- **A compose block's import strategy is now `import = "services" | "stack"`** (was `mode`), so it reads distinctly from a task's `compose_mode`.
- **Run timestamps on the API are now `startedAt` / `endedAt`** (were `startAt` / `endAt`), including the `?sortField=startedAt` value — matching the database columns and the neighbouring `createdAt`.
- **The task parameter field is `allowCustom` on the REST API** (was `allow_custom`), matching the API's camelCase convention. The TOML key stays `allow_custom`.
- **`nextRunAt` on the tasks API is an RFC3339 timestamp** (was a pre-formatted string), like every other timestamp field.
- **Metrics samples use `timestamp` / `cpuUsage` / `memUsage`** (were `ts` / `cpu` / `mem`), matching the system-stats fields.
- **The unread-count stream event is `notification.unreadCountChanged`** (was `notifications.unread_count_changed`), matching the other `notification.*` events.
- **List endpoints share one `{ items, … }` envelope** — `GET /api/tasks`, `/api/runs`, `/api/system/metrics`, and log search (was `runs` / `hits` / bare arrays).
- **Per-run REST endpoints are addressed by run ID alone** — `/api/runs/{runId}` and its `/stop`, `/log`, `/log/raw`, `/log/stream`, and `/log/line/{lineNumber}/history` sub-paths (were nested under `/api/tasks/{taskName}/runs/{runId}`); `/api/tasks/{taskName}/runs` still lists a task's runs. The daemon log stream moves to `/api/daemon/log/stream`.
- **Hard-kill is spelled `kill` in both policies** — `on_overlap = "kill"` (was `terminate`) and `log_on_full = "kill"` (was `kill_task`).
- **Auth endpoints use one noun per concept** — login is `POST /api/auth/login` (was `POST /api/auth`), and a launch ticket is both minted (`POST`) and redeemed (`GET`) at `/api/auth/launch-ticket` (redeem was `GET /api/auth/launch`).
- **Daemon-identity endpoints are grouped under `/api/daemon`** — the daemon overview is `GET /api/daemon` (was `/api/info`) and the local identity probe is `GET /api/daemon/identity` (was `/api/instance`); host resource stats stay at `/api/system`.
- **A run's end reason is `succeeded`** (was `success`), matching the past-tense form of every other end reason.
- **The concurrency queue cap is `max_queued`** (was `queue_max`).
- **The manual-trigger gate is `manual_trigger`** (was `api_trigger`), since it also gates the CLI and web UI, not just the REST API.
- **A notifier's TLS setting is `tls_mode`** (was `tls`), naming the handshake mode it picks rather than just "on/off".
- **Notification routes are `[[route]]` blocks with a `notifiers` list** (were `[[notification_route]]` with `notify`), and notifiers are declared as `[notifiers.<id>]` tables keyed by id (was `[[notifier]]` blocks with an `id` field).
- **Config reload is `POST /api/daemon/reload`** (was `/api/reload`), grouped with the other daemon-lifecycle endpoints.
- **The app event stream is `GET /api/events/stream`** (was `/api/stream`).
- **The system metrics endpoint is `GET /api/system/metrics`** (was `/api/system/history`), matching its `MetricsSample` payload.
- **The unread-notification-count endpoint is `/api/notifications/unreadCount`** (was `/unread-count`), matching the API's camelCase convention.
- **`runOnStart` is always present on the tasks API** (previously omitted when `false`), matching `manualTrigger` and `autostart`.

### Fixed

- **`env_file` and `secrets_file` values are read literally**, so passwords and tokens containing `$`, `${...}`, or `#` are passed to the task exactly as written.
- **A log stream resumed after a disconnect replays the most recent missed lines**, keeping a reconnecting browser continuous with the live tail even across a large gap.
- **Outbound notification channels (Slack, Telegram) send periodic check-ins during a sustained incident** on the default `keep_occurrences` cadence.
- **`storage.max_size` enforcement accounts for rotated log segments** when trimming run history to the configured cap.
- **Starting the daemon no longer reprints the startup log a second time after a successful start.** The log was already streamed live during startup; only a failed or timed-out start now prints the tail for diagnosis.
- **Running `runwisp` non-interactively with no `runwisp.toml` in the current directory now fails immediately with a clear error**.
- **The config JSON Schema for `stop_signal` now accepts the short forms** (`TERM`, `INT`, `KILL`, ...) the daemon already did, so editor validation stops flagging configs that were always valid.
- **The unread notification badge now updates across other open tabs/sessions** when a mutation (e.g. mark-all-read) changes the count without shipping a notification.
- **`POST /api/tasks/{taskName}/run?wait=true`'s `waitTimeout` now maxes out at 240s (default 120s)** so it can no longer exceed the server's write timeout and drop the response after the run had already finished.
- **Sorting runs by duration (`sortField=duration`) now returns them in the correct order** instead of leaving them unsorted.
- **Two `runwisp daemon` processes started against the same data dir can no longer both proceed** — ownership of the data dir is now claimed atomically.
- **A cron day-of-week field using a bare `7` with a step (e.g. `7/2`) now always means Sunday alone**, instead of the step wrapping into other days.
- **Daemon shutdown no longer hangs on an unresponsive Docker/Podman engine** during container or compose task cleanup.
- **A run's log output from just before a rotation is no longer deleted the instant the run ends** — it stays available until the run itself is purged by retention.
- **Viewing log lines from before a run's most recent log rotation now returns their actual content** instead of coming back empty.
- **The unread notification count no longer drifts out of sync** — it's taken directly from the server on every event instead of computed from local deltas.
- **A failed log fetch now shows as an error in the log viewer** instead of silently rendering as if the run produced no output.
- **Logging out mid-session now disconnects the live event stream immediately** instead of letting it keep applying pushed updates behind the login screen.
- **Reloading a task away from `on_overlap = "queue"` no longer leaves its already-queued runs stuck pending forever.**
- **The daemon's identity fingerprint no longer changes when the binary is moved or the hostname changes** — only the machine ID and working directory are hashed.
- **The daemon's live log/event streams no longer have a narrow gap where a line or notification published right as a client (re)connects could be delivered to nobody.**
- **Reconnecting to the app after a dropped connection now resyncs notifications from the server** instead of silently missing anything that happened during the gap.
- **Marking all notifications read no longer discounts a notification that was created while the request was still in flight.**
- **The runs list sorted oldest-first no longer undercounts newly arrived runs against the list's total.**
- **A cron task reclaimed by the system's own crond while queued in the daemon's start-spread window could still fire once more** — it's now dropped instead of double-running for that tick.
- **A run stopped because its log hit the disk free-space guard is now recorded as a policy-initiated stop** instead of looking like a crash.
- **A log rotation that fails immediately after freeing the old segment no longer risks silently destroying already-captured output on the next write.**
- **A run's output capture that stops due to a real I/O error is now logged and noted in the run's own log** instead of looking like the process simply exited.
- **A container-execution task's own `RUNWISP_`-prefixed environment variables are no longer silently dropped** when the task also had other env vars or secrets configured.
- **A notification delivery that timed out is no longer silently dropped without a retry or failure record** — only a real daemon shutdown is now treated as a shutdown.
- **The TUI no longer freezes while confirming an action** (restart/stop/trigger/retry a run) if the daemon is slow to respond.
- **Switching between runs' logs in the TUI no longer occasionally drops or misattributes lines** from the run you just left.
- **Jumping to a log search result in the TUI no longer highlights the wrong run's line** if you navigated away before it finished opening.
- **Browsers without the Web Locks API (but with `BroadcastChannel`) no longer open a duplicate SSE connection per tab** instead of sharing one.
- **The run picker's select-all checkbox no longer shows "all selected" after paging or filtering changed which rows were visible.**
- **The run filter popover's exit-code field no longer shows a stale value** after the filter was cleared elsewhere (e.g. removing its chip).
- **The notification bell's error indicator no longer lights up for unrelated unread notifications** when an actual error notification had already been read.
- **Modal and Drawer dialogs now trap keyboard focus while open and restore it on close**, instead of letting Tab escape to the page behind them.
- **Select, Dropdown, and Popover menus now keep keyboard focus inside them while open** instead of letting Tab jump to an unrelated part of the page.

### Security

- **Hardened `service install` unit generation, task-process environment isolation, config-file trust checks, privilege dropping, and outbound-request address filtering.** Internal safeguards with no configuration changes.
- **HTTP-task run logs redact request/response credentials** — `Authorization`, `Cookie`, API-key headers, and URL passwords are shown as `[redacted]` instead of being persisted to disk.
- **Log search runs under a request deadline.** Internal safeguard with no configuration changes.
- **A shutdown race and a panic risk in the notification retry/coalescing path are fixed.** Internal safeguard with no configuration changes.
- **`RUNWISP_TRUSTED_PROXIES` rejects an IPv4-mapped IPv6 range that would cover every IPv4 address** (e.g. `::ffff:0:0/96`), closing a gap that let a peer spoof `X-Forwarded-For`/`X-Forwarded-Proto` past the trusted-proxy check.

## [0.15.1] - 2026-08-12

### Fixed

- **The live web UI no longer drifts out of sync after a service restart or a brief disconnect.** The event stream now numbers each event and replays what a reconnecting browser missed (across a dropped connection or a background-tab handoff), instead of silently losing updates until a manual refresh. See [Web UI](https://docs.runwisp.com/getting-started/web-ui-tour/).
- **Restarting a running service now cancels and respawns its instances** regardless of restart policy, instead of only stopping the ones with an `on_failure` policy (which every compose-imported service uses). See [Services](https://docs.runwisp.com/configuration/services/).
- **Restarting or stopping a service no longer waits the `restart_delay` backoff** before the instance comes back — that throttle now applies only to crash restarts, so the Restart button acts immediately. See [Services](https://docs.runwisp.com/configuration/services/).
- **The TUI and web execution logs now open scrolled to the newest output** instead of loading from the top and visibly scrolling down to reach the end.
- **TUI home-screen scrolling stays smooth under rapid mouse/trackpad input.** Bursts of motion and wheel events are coalesced into at most one redraw per frame, so hover feedback is kept without the lag.
- **Captured ANSI colours in a run's log no longer bleed the viewer background.** A reset in the middle of a line now returns to the log pane's own colours instead of the terminal default.
- **The TUI run-parameters dialog is now mouse-operable** — click a field to focus it, click a flag or selector to change it, and scroll to move between fields.
- **Clicking the already-selected task in the TUI sidebar while a run's log is open now returns to the task detail view.**
- **The TUI "Stop Service" confirmation text now wraps cleanly within the dialog.**

## [0.15.0] - 2026-08-10

### Added

- **The official Docker image now includes `bash` and `tzdata` on both the `alpine` and `debian` variants.**
- **New `-docker` image tags (`latest-docker`, `latest-alpine-docker`, `latest-debian-docker`, and the versioned equivalents) add a Docker CLI with the Compose plugin.** For tasks that shell out to `docker`/`docker compose` from inside the RunWisp container itself — e.g. to manage sibling containers over a mounted Docker socket. See [Docker](https://docs.runwisp.com/getting-started/docker/#run-the-task-in-another-container).

### Changed

- **The run detail header now leads with the outcome** — a verdict line (`succeeded in 933ms`) over one fact line with the time, date, trigger, queue wait, retries and parameters. Queue wait, retries and parameters appear only when they apply, and a failing run colours the verdict and tints the header.

### Fixed

- **`npm install -g runwisp`, `bun add -g runwisp`, and `npx runwisp` now install and run the `runwisp` command.** The npm package now ships a small launcher that execs the bundled platform binary directly (no resident wrapper process), so every documented install path works — not just `bunx`.
- **A task removed by `runwisp reload` now finalizes any run still waiting in its queue**, recording it with a terminal status so the run history and API never show it as perpetually pending.
- **`min_free_space` keeps enforcing free-disk headroom across log rotations**, so the safeguard stays active for the full duration of a long-running task whose output rotates. See [`min_free_space`](https://docs.runwisp.com/configuration/storage/#what-min_free_space-actually-does).
- **Log line numbers stay continuous after a run's output rotates more than once**, keeping log-search results and paging anchors pointing at the right lines.
- **The data directory is always created with `0700` permissions**, including when it already exists (for example a pre-created Docker volume), so its contents stay private to the daemon's user.
- **Notification log excerpts are always valid UTF-8** — trimming a captured-output tail to fit a message no longer cuts through a multi-byte character.
- **Release tarballs now package `runwisp` as an executable (mode 0755).**
- **CPU and memory stats now report real host values on macOS.** The system-resource collector only understood Linux `/proc`, so on macOS the dashboard, TUI, `/api/system` and `/metrics` showed the daemon's own Go heap as "total memory" with CPU stuck at 0%. macOS now reads host RAM and load average directly (via `sysctl` and a mach VM-statistics call), matching the Linux figures.
- **The TUI's shutdown command now targets the daemon it's connected to via `--socket`, and surfaces an error if the shutdown fails.**
- **The web UI no longer shows connection status twice.** The header's connection pip and timezone badge are gone; the sidebar footer is now the one place for both, with the timezone's source (config vs. detected) moved into a tooltip instead of sitting in the label.
- **The dashboard now seeds `/api/system` and `/api/info` once per session** instead of re-fetching them on every auth state change; live values already stream over `/api/stream`.
- **Multiple open dashboard tabs no longer stall each other's live updates.** The tab holding the shared event stream now hands it off when it's backgrounded, so a visible tab always keeps the connection.
- **A cron schedule with more than one tick per hour (e.g. `0,30 2 * * *`) no longer re-fires on the DST fall-back day.** The dedup only remembered the single most recent firing, so the second tick of the rewound hour slipped past as a "new" one.
- **A restart shortly after a large missed-run backlog no longer re-alerts on the same gap.** When the backlog was capped by `max_catch_up_runs`, the next restart re-counted from the same anchor and reported the gap again.
- **`overlap = "queue"` no longer lets a fresh trigger start ahead of runs already waiting.** A trigger arriving in the brief window after a slot frees but before the queue drains now joins the back of the queue instead of racing ahead.
- **`overlap = "terminate"` no longer lets active runs exceed `max_concurrent` under rapid triggers.** Repeated triggers could re-cancel the same already-dying run instead of picking a fresh victim, letting the active set grow unbounded.
- **`runwisp reload` now gives newly added or rescheduled jittered tasks their start-spread immediately**, instead of firing at the raw tick until the next restart.
- **Fixed a race where a task's live run state could be read while still being mutated**, surfacing torn or stale values in `GetActiveRuns` callers.
- **Fixed a race that let a single-use login token or launch ticket be redeemed twice** when two requests presented it at the same moment.
- **Coalesced notifications now keep the first occurrence's timestamp and run ID** instead of overwriting them with the latest occurrence's.
- **`runwisp promote` on a live cron-sourced task now comments out the crontab line it came from**, instead of leaving it live. Previously a promoted task lost its "held" status the moment it became native, so if a system cron daemon was still running unmasked, both it and RunWisp would fire the job. The line is commented, not deleted — it stays visible with a note pointing at your `runwisp.toml`. Promote refuses, writing nothing, if that line has changed or gone missing since the config was loaded. See [CLI](https://docs.runwisp.com/operations/cli/#take-ownership-of-a-task-with-promote).

## [0.14.0] - 2026-08-04

### Added

- **`sudo runwisp takeover` retires cron in one command** — imports your crontabs, installs RunWisp as a service, and disables cron, with `--dry-run` and `--yes` available. See [Retiring cron](https://docs.runwisp.com/replacing-cron/take-over-from-cron/).
- **First run on a root Linux box can now do the full cron cutover in one prompt.** See [Retiring cron](https://docs.runwisp.com/replacing-cron/take-over-from-cron/#the-first-run-prompt).
- **`[daemon] include_cron` turns your existing crontabs into live RunWisp tasks** — with captured output, history, and notifications, nothing rewritten. See [`include_cron`](https://docs.runwisp.com/configuration/daemon/#include_cron).
- **First run now detects an existing crontab and offers to import it**, alongside the existing docker-compose detection. See [Take over from cron](https://docs.runwisp.com/replacing-cron/take-over-from-cron/).
- **`sudo runwisp service install` now flags a still-running cron** and points you to `takeover`. See [Retiring cron](https://docs.runwisp.com/replacing-cron/take-over-from-cron/).
- **`[compose.<alias>.defaults]`**: a reserved sub-table whose policy keys (`restart`, `restart_attempts`, `exit_codes`, `notify_on_*`, …) apply to every imported compose service, with per-service overrides still winning — set a whole worker pool's `restart = "always"` in one line. See [Block defaults](https://docs.runwisp.com/configuration/compose/#block-defaults).
- **`runwisp import` now reports every job in the crontab** — mapped cleanly, changed, needs a fix, or already yours — with `--dry-run` to preview first. See [Converting crontabs](https://docs.runwisp.com/replacing-cron/converting-crontabs/#the-one-liner).
- **`runwisp import --write`** keeps imported jobs in their own file, separate from your hand-written config. See [Converting crontabs](https://docs.runwisp.com/replacing-cron/converting-crontabs/).
- **`runwisp promote`** moves an imported or crontab-sourced task into your own `runwisp.toml`. See [CLI](https://docs.runwisp.com/operations/cli/#take-ownership-of-a-task-with-promote).
- **Official Docker images** on Docker Hub: `runwisp/runwisp` (Alpine + Debian, amd64/arm64). See [Docker](https://docs.runwisp.com/getting-started/docker/).
- **`scripts/install.sh`**, the script behind `curl -fsSL https://get.runwisp.com | sh`: detects your OS/arch, verifies the download, and installs the binary. See [Quick start](https://docs.runwisp.com/getting-started/quick-start/).
- **New `sendmail` notifier** sends email through the machine's own mail server — no relay host or credentials needed. See [Email (local MTA)](https://docs.runwisp.com/notifications/providers/sendmail/).
- **Tasks now show where they came from** — your own TOML, an import, or a crontab — in `runwisp list`, `status --json`, the API, dashboard, and TUI.
- **Config warnings now show up live** in `runwisp reload`, `status`, `/api/info`, and the TUI, not just at boot. See [Reload](https://docs.runwisp.com/operations/reload/).
- **`compose_mode`**: run a task's command inside an already-running Compose service, or start a fresh one. See [`compose_mode`](https://docs.runwisp.com/configuration/compose/#running-a-command-in-a-service-compose_mode).
- **`RUNWISP_CONFIG`, `RUNWISP_DATA`, `RUNWISP_HOST`, `RUNWISP_PORT`, `RUNWISP_TLS` environment variables** for the matching CLI flags and TOML settings. See [`[daemon]`](https://docs.runwisp.com/configuration/daemon/).
- **`env_base = "clean"`** starts a task with a minimal environment instead of inheriting your shell's. See [Tasks](https://docs.runwisp.com/configuration/tasks/#working-directory--shell).
- **`working_dir = "~"`** resolves to the home directory of whoever runs the task. See [Tasks](https://docs.runwisp.com/configuration/tasks/#working-directory--shell).
- **Running as root now defaults to system paths** (`/etc/runwisp/runwisp.toml`, `/var/lib/runwisp`). See [CLI](https://docs.runwisp.com/operations/cli/#global-flags).

### Changed

- **Jobs already running under a live system cron are now held, not double-scheduled**, until cron is retired — visible in `status`, `validate`, the TUI, and the dashboard. See [Held jobs](https://docs.runwisp.com/replacing-cron/held-jobs/).
- **Multi-line `run` scripts now stop at their first failing command** instead of finishing and reporting success anyway. Opt out with `set +e`. See [Fail-fast](https://docs.runwisp.com/configuration/tasks/#fail-fast).
- **New "runbook" visual design across the web UI and docs**: monospace headings, hairline borders, teal accent, flat dark mode. No behavior changes.
- **Redesigned login screen**, with the RunWisp brand, a cleaner password field, and a "Where's my password?" popover.
- **`runwisp service install` now installs system-wide by default**; use `--local` for a per-user install. See [Autostart](https://docs.runwisp.com/operations/autostart/).
- **The daemon and web UI are now licensed GPL-3.0-or-later** (previously Apache-2.0); shared libraries stay Apache-2.0. See [LICENSE](LICENSE).
- **Removed most hover/focus/state animations** — the UI now responds instantly. Motion stays only where it's meaningful (spinners, live-run pulse, progress bars).
- **Geist Mono now ships embedded in the binary**, so identifiers (task names, run IDs, exit codes) render in the same monospace font everywhere.
- **`run` can now be combined with `compose_file`**, running inside the service's existing container. See [`compose_mode`](https://docs.runwisp.com/configuration/compose/#running-a-command-in-a-service-compose_mode).
- **`runwisp import cron` now scopes a crontab's settings to that crontab's own tasks**, instead of applying them globally. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#the-mapping-table).
- **Imported jobs skip catch-up runs, like cron did** — a missed run is still recorded, just not re-fired. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#the-mapping-table).
- **`runwisp import --quiet` now only silences clean imports** — jobs that need a fix are still listed. See [CLI](https://docs.runwisp.com/operations/cli/#migrate-an-existing-setup).
- **`[daemon] tls` now defaults to `"off"`.** A non-loopback bind used to self-sign a certificate and serve HTTPS automatically; it now serves plain HTTP unless you opt in with `tls = "auto"` (self-signed HTTPS) or supply `tls_cert`/`tls_key`. See [`[daemon]`](https://docs.runwisp.com/configuration/daemon/#tls-tls_cert-tls_key).
- **Several `runwisp.toml` keys were renamed for consistency.** Service `start_retries` → `restart_attempts` (matching `restart_delay`/`restart_backoff`); the missed-run toggle `notify_on_missed` → `treat_missed_as_failure` (a missed scheduled run is a failure that rides `notify_on_failure`'s channels — it was never its own channel list); the notification-route `match.kind` → `match.kinds` (it takes an array); and SMTP `tls = "none"` → `tls = "off"` (matching `[daemon] tls`). The redundant param key `desc` was removed — use `description`. See [Configuration](https://docs.runwisp.com/configuration/).
- **`keep_runs = 0` now means "keep no completed runs" instead of "inherit the default".** Omit the key to inherit from `[defaults]`; set `0` to retain nothing. The accepted range is now `0`–1 000 000. See [Logs & retention](https://docs.runwisp.com/concepts/logs/#retention-keep_runs-and-keep_for).
- **The REST API and SSE event payloads are now camelCase throughout.** Every JSON body field, query parameter, and streamed field uses camelCase (`task_name` → `taskName`, `exit_code` → `exitCode`, …); `runwisp.toml` keys are unchanged and stay snake_case, and `runwisp … --json` output follows the API. Operation IDs were normalized (`getTasks`/`getAllRuns` → `listTasks`/`listRuns`, `restartService`/`stopService` → `restartTask`/`stopTask`, `bulkCancelRuns` → `bulkStopRuns`); the redundant task-scoped `GET /api/tasks/{taskName}/runs/{runId}` was dropped in favour of `GET /api/runs/{runId}`; `POST /api/runs/bulk/cancel` became `POST /api/runs/bulk/stop`; and the run stop/restart endpoints now return `204 No Content`.
- **`RUNWISP_TRUST_PROXY` was renamed `RUNWISP_TRUSTED_PROXIES`** to match the `trusted_proxies` config key. See [Reverse proxies](https://docs.runwisp.com/operations/auth/#reverse-proxies).

### Fixed

- **`runwisp exec` no longer reports success for a run that failed within milliseconds.** See [CLI](https://docs.runwisp.com/operations/cli/#run-a-task-now).
- **A cron day-of-week of `7` (Sunday) is now accepted**, fixing skipped weekly jobs on stock Debian/Ubuntu boxes. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#the-mapping-table).
- **`runwisp status` and the TUI header now show the live task set**, not the one from when the daemon started.
- **`runwisp service install --dry-run` now runs its checks before reporting success.** See [Autostart](https://docs.runwisp.com/operations/autostart/#flag-reference).
- **`runwisp service` commands now respect `--config`/`--data` and their environment-variable equivalents.** See [Autostart](https://docs.runwisp.com/operations/autostart/#resolving-paths).

### Security

- **Compose task secrets are now passed via environment variables, never on the command line.** See [Compose](https://docs.runwisp.com/configuration/compose/).
- **`/api/instance` no longer responds to requests via a reverse proxy**, keeping local paths private. See [Reverse proxies](https://docs.runwisp.com/operations/auth/#reverse-proxies).

## [0.13.2] - 2026-07-26

### Fixed

- **`runwisp import cron` reads the user column off a system crontab's `@reboot` line.** A `@reboot root /usr/bin/warmup` in `/etc/crontab` imported the whole `root /usr/bin/warmup` as the command; the descriptor form now splits the user column the same way the five-field form does. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#the-mapping-table).
- **`runwisp import cron` applies cron's `%` rules instead of copying the command verbatim.** An unescaped `%` ends a crontab command and pipes the rest to the job on stdin, and `\%` is a literal `%` — neither means that to a shell, so a verbatim import ran a command cron never ran. Commands are now imported as cron would run them; where that loses stdin input RunWisp can't express, the input is quoted in a `# TODO` on the `run` line. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#the-mapping-table).
- **`runwisp import cron` reproduces cron's working directory.** Cron runs a job in the home directory of the user running it; RunWisp defaults to the daemon's, so a `run` script using relative paths silently wrote somewhere else. Every imported job now gets `working_dir = "~"`, which resolves to the home of whoever the job runs as — including a system crontab's user column. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#the-mapping-table).
- **`runwisp import cron` no longer invents a user for a system crontab line that has none.** A `/etc/cron.d` line written without its user column split six ways anyway, so `/usr/bin/foo` landed in `user =` and the rest of the line in `run =`. The config loaded, the summary said the job was clean, and it then failed once per firing as `unknown user "/usr/bin/foo"`. Such a line is now skipped — as cron itself skips it — and reported as needing a fix. See [How cron maps to TOML](https://docs.runwisp.com/replacing-cron/cron-mapping/#what-needs-a-human).
- **`runwisp import` no longer turns a `${VAR}` in your old config into a RunWisp substitution.** Neither cron nor supervisord expands `${...}`, but RunWisp's config loader does — so a `${DB}` in a crontab comment or a `VAR=${OTHER}` line imported as a config the daemon refused to load, or, if that variable happened to exist in whatever shell launched the daemon, as a value the old scheduler would never have produced. Imported text is now escaped so it arrives verbatim. See [Substitution](https://docs.runwisp.com/configuration/substitution/).
- **`runwisp import cron` no longer writes a timezone it can't use.** A crontab whose `CRON_TZ` names a zone that doesn't exist produced a config that looked fine in the summary and then failed to load; the affected jobs are now flagged with a `# TODO` and reported as needing a fix.
- **A supervisord key the importer doesn't recognise is named in the summary** instead of being dropped without a word.
- **`runwisp import supervisord --write` dedupes against your config like `import cron` does.** Re-importing a supervisord config after promoting one of its programs into your root TOML now skips the program you already own instead of failing the whole import on a duplicate name. See [Converting crontabs](https://docs.runwisp.com/replacing-cron/converting-crontabs/).
- **An import into an already-broken config says so** instead of reporting it as a conflict with the incoming jobs. When nothing is written, the message points at the pre-existing problem rather than at a clash that doesn't exist; and when the import keeps its files because its own content carries a `# TODO`, the summary now names the config's separate breakage too — otherwise you'd fix every TODO, run `runwisp validate`, and be told about something you never touched.
- **Wiring `[daemon].include` is not fooled by a `[daemon]` line inside a multi-line `run` script**, and rewriting a config keeps the file's existing permissions rather than widening them to the default.
- **Reload no longer treats a task moving between config files as a change.** A task's provenance (whether it lives in the import staging file) is derived, not part of its definition, so a reload after `runwisp promote` reports no task changes, leaves a promoted service running instead of recycling it, and still refreshes the provenance the UI reports. See [Reload](https://docs.runwisp.com/operations/reload/#what-reloads-live-and-what-needs-a-restart).

- **A second daemon started against a data dir already owned by a live daemon refuses to start**, and PID-file cleanup removes the file only while it still holds that daemon's own PID, so a running daemon stays managable via `stop`/`restart`/`reload`.
- **`stop` and `restart` confirm the recorded PID still belongs to a RunWisp daemon before signalling it**, so a recycled stale PID leaves an unrelated process untouched.
- **The background daemon spawned by the launcher (and `runwisp demo`) inherits the launcher's `--host` and `--socket`**, binding where the operator probed instead of defaulting to loopback and the default socket path.
- **TUI log search opens the highlighted result on Enter** and scrolls the result list to keep the selected hit in view when there are more matches than fit the window.
- **The TUI notification panel keeps its cursor on the highlighted notification** when a newer one streams in above it, so open and mark-read act on the intended row; the collapsed summary truncates by display width so styled output stays intact on narrow terminals.
- **The web UI run count decrements once per deletion**, keeping the total accurate when the optimistic removal and the `run.deleted` event both fire for the same run.
- **The web UI overview merges snapshot fetches through the same phase-order guard as live updates**, so a finished run keeps its final status when a fetch resolves with an older view.
- **The web UI keeps the freshest data when overlapping fetches resolve out of order.**
- **The SSE log-stream drop counter is guarded against concurrent access** between the publishing goroutine and the stream handler.

## [0.13.1] - 2026-07-24

### Fixed

- **Compose per-service `notify_on_failure`/`notify_on_success` overrides now reach notifications.** A `[compose.<alias>.<svc>]` notify list was parsed and discarded; it now desugars into a notify route keyed by the imported service's task name, exactly like `[services.*]`. See [Compose](https://docs.runwisp.com/configuration/compose/#per-service-overrides).
- **Retention skips non-terminal runs.** Age- and count-based cleanup now only prunes runs that have ended, so a run still pending or running is never removed while in flight. See [Retention](https://docs.runwisp.com/configuration/tasks/#retention).
- **Catch-up honors a task's timezone.** Missed-tick detection at startup evaluates each task's schedule in its own timezone (or the scheduler default) instead of the host's local zone. See [Missed runs](https://docs.runwisp.com/configuration/scheduling/#missed-runs).
- **Non-service `restart` backoff now escalates.** Consecutive restarts of a non-service task apply the configured `restart_backoff` curve instead of repeating at the flat base delay. See [Tasks](https://docs.runwisp.com/configuration/tasks/).
- **Negative `timeout`, `retry_delay`, and `restart_delay` are rejected at config load** instead of being silently ignored. See [Tasks](https://docs.runwisp.com/configuration/tasks/).
- **`docker compose` availability is re-probed after a transient failure**, so a task using compose is no longer disabled for the daemon's lifetime when the first probe fails while Docker is still starting.
- **A malformed Docker build response stream now fails the build** rather than spinning on the undecodable bytes.
- **A container start cancelled mid-flight no longer leaks its container or image** — cleanup runs on a context detached from the cancelled run.
- **Terminal events for runs that never execute are published off the runtime lock**, removing a re-entrancy deadlock reachable on skip-overlap, queue-full, catch-up, and DST-fallback paths.
- **Assorted concurrency fixes** in run event publishing, the notification ingress path, and outbound coalescer shutdown.
- **Log search now handles non-ASCII task output correctly**, and the cursor-based result window advances past the first 50 runs.
- **Shell tasks no longer receive the daemon's own internal environment variables** (`RUNWISP_*`), matching the container and compose backends.
- **An unrecognized system timezone now falls back to UTC** instead of failing daemon startup.
- **Byte-size parsing now rejects non-finite and overflowing values.**
- **Rate-limited notification channels now clamp their `Retry-After` wait to the backoff budget.**
- **Concurrent notification publish and unsubscribe no longer race.**
- **Restoring soft-deleted runs by filter now returns only the rows it restored.**

## [0.13.0] - 2026-07-21

### Added

- **`--json` output for `runwisp status`, `list`, and `validate`.** A schema-versioned, machine-readable document on stdout for headless and agent-driven use; failures still exit non-zero and emit JSON. See [CLI](https://docs.runwisp.com/operations/cli/#machine-readable-output-json).
- **JSON Schema for `runwisp.toml`.** `runwisp schema` prints it (also published at `https://docs.runwisp.com/config.schema.json`); scaffolded and imported configs carry a `#:schema` line so editors validate and autocomplete them. See [Driving with an AI agent](https://docs.runwisp.com/operations/agents/).
- **`runwisp exec --json`** prints a run's outcome (run id, status, exit code, duration, failed) as one JSON document on stdout, diverting log lines to stderr; a run that can't start (unknown task, unreachable daemon) emits an `error` document instead of nothing. See [CLI](https://docs.runwisp.com/operations/cli/).
- **`runwisp agent-guide`** prints a paste-ready snippet for your project's `AGENTS.md`/`CLAUDE.md` so an AI coding agent knows how to drive RunWisp. See [Driving with an AI agent](https://docs.runwisp.com/operations/agents/).

### Changed

- **`runwisp validate --json` errors now carry a structured location** (`key`, `line`, `column`) for parse-time failures, so tooling can point at the offending site without parsing the message. See [CLI](https://docs.runwisp.com/operations/cli/#machine-readable-output-json).
- **Readable daemon logs.** Log lines now render as `2026-05-27 14:03:01 [INFO] message key=value` — colored on an interactive terminal, plain otherwise — instead of Go's terse `level=INFO msg=…` logfmt. `--log-format=json` is unchanged for pipelines. See [Logging](https://docs.runwisp.com/operations/logging/).
- **Colored, readable `--help` and errors.** Help pages are styled in the RunWisp brand palette, and every error — a typo like `runwisp install`, a bad config, a failed `runwisp password` — shares one branded `ERROR` block instead of a raw log line; plain text when piped or under `NO_COLOR`. See [CLI](https://docs.runwisp.com/operations/cli/).
- **`runwisp service install --data .` installs into the current directory.** A relative `--data` is resolved to its absolute path and baked into the unit instead of being rejected, and declining the suggested data location now offers the current directory rather than erroring out. See [Autostart](https://docs.runwisp.com/operations/autostart/).

### Fixed

- **Deep-linking to a deleted or unknown run now shows a "Run not found" state** instead of silently displaying a different run under the dead URL. See [Web UI tour](https://docs.runwisp.com/getting-started/web-ui-tour/).
- **The Web UI header no longer pushes the theme toggle and notification bell off-screen** on phone-width viewports; informational chips collapse and the controls stay reachable. See [Web UI tour](https://docs.runwisp.com/getting-started/web-ui-tour/).
- **The login screen distinguishes rate-limiting from a wrong password** — after too many attempts it tells you to wait instead of reporting "Invalid password". See [Auth](https://docs.runwisp.com/operations/auth/).
- **The TUI's quick status filter (`f`) now also reaches Skipped and Stopped**, matching the Web UI's status buckets. See [the TUI tour](https://docs.runwisp.com/getting-started/tui-tour/).
- **`runwisp demo` rejects `--config`/`--data` it can't honor** instead of silently discarding them; use `--seed-only` to seed your own paths. See [CLI](https://docs.runwisp.com/operations/cli/).
- **Task run-parameter form labels are wired to their inputs**, so clicking a label focuses its field and screen readers associate the two. See [Parameters](https://docs.runwisp.com/configuration/tasks/#parameters).
- **`runwisp exec` no longer exits before a just-triggered run's output appears.** A freshly triggered run is handed back before its record is durably persisted, so the log stream could momentarily find no run and close empty; `exec` treated that as "the run produced nothing" and exited without printing its output. It now retries until the run becomes streamable.
- **A plain `runwisp daemon` is no longer misreported as service-managed.** Detection dropped the unreliable systemd `INVOCATION_ID` heuristic (inherited by every process in a desktop terminal) and keys solely on the marker our generated units set, so the TUI quit dialog no longer treats a hand-launched daemon as init-managed. See [Autostart](https://docs.runwisp.com/operations/autostart/).
- **Container tasks honor `graceful_stop` and `stop_signal` on stop.** A stopping container is sent its configured signal and given the grace window before being force-killed, matching shell and compose tasks. See [Tasks](https://docs.runwisp.com/configuration/tasks/).
- **Reloading to drop then re-add a task while a run is still draining no longer deletes the revived task or stalls its queue.** See [Reload](https://docs.runwisp.com/operations/reload/).
- **Untrusted values in the daemon log can't inject terminal escape sequences** — control bytes in a logged field (e.g. a task name from an HTTP body) render as visible escapes rather than raw bytes. See [Logging](https://docs.runwisp.com/operations/logging/).
- **A coalesced notification that fails at its window-close flush now raises an in-app alert**, matching uncoalesced failures, instead of failing silently. See [Notifications](https://docs.runwisp.com/notifications/model/).
- **The failed-run summary no longer omits `start_failed` runs**, so the metrics counter and the TUI "Failed" tally agree. See [Metrics](https://docs.runwisp.com/operations/metrics/).
- **Opening a data directory written by a newer RunWisp fails with a clear error** instead of silently running an older binary against a schema it doesn't understand.
- **`runwisp validate --json` reports every configuration problem in one pass**, each with its own location, instead of stopping at the first. See [CLI](https://docs.runwisp.com/operations/cli/#machine-readable-output-json).
- **`runwisp list --json` emits `tasks: []` (never `null`) on a config-load error**, matching `status` and `validate`. See [CLI](https://docs.runwisp.com/operations/cli/#machine-readable-output-json).
- **`runwisp exec --json` keeps a run's real exit code when the trailing status fetch fails** — the outcome captured during the follow is reused instead of being masked as a failure. See [CLI](https://docs.runwisp.com/operations/cli/).

## [0.12.0] - 2026-07-08

### Added

- **`runwisp tui --url` connects to a remote daemon over HTTP.** Attach the TUI to a daemon on another host or in a container — it logs in with the daemon's password (no `--password` flag; prompted without echo or read from `RUNWISP_PASSWORD`, then cached) and "Open Web UI" works against it too. See [the TUI tour](https://docs.runwisp.com/getting-started/tui-tour/#authentication-briefly).
- **HTTPS by default off loopback.** Binding beyond `127.0.0.1` now self-signs a certificate and serves TLS automatically — no setup, no proxy required; the CLI/TUI pin the cert on first use and the startup log prints its fingerprint. Bring your own cert with `tls_cert`/`tls_key`, or opt out with `tls = "off"`. See [`[daemon]`](https://docs.runwisp.com/configuration/daemon/#tls-tls_cert-tls_key).

### Changed

- **Restart a running service in one click.** A running service now shows a direct **Restart** button (alongside **Stop**) instead of only revealing it after a stop — restarting is one confirmed action, not stop-then-restart. See [Web UI tour](https://docs.runwisp.com/getting-started/web-ui-tour/).
- **Selecting a run scrolls its row into view.** Opening a run from a deep link or the detail panel now brings its row on screen in the (virtualized) run list, so the highlight is always visible; an already-visible selection doesn't move. See [Web UI tour](https://docs.runwisp.com/getting-started/web-ui-tour/).
- **Login hardened with PBKDF2.** The password challenge-response now derives its answer with PBKDF2-HMAC-SHA256 (600,000 rounds) instead of a single hash, making a captured login transcript far costlier to brute-force offline. See [Auth](https://docs.runwisp.com/operations/auth/#network-clients-web-ui-remote-rest).
- **Auth rate limiting keys off the real TCP peer.** The per-IP throttle on the login endpoints ignores client-supplied `X-Forwarded-For`/`X-Real-IP` headers, so it can't be sidestepped by rotating them; real client IPs behind a configured trusted proxy (`RUNWISP_TRUST_PROXY`) are still honored. See [Auth](https://docs.runwisp.com/operations/auth/).
- **HTTP-task SSRF guard covers Alibaba Cloud and Oracle Cloud metadata.** Alongside private, loopback, and link-local targets (including the `169.254.169.254` metadata IP shared by AWS/Azure/GCP), the guard now also rejects `100.100.100.200` and `192.0.0.192`, which sit in otherwise-routable ranges. See [HTTP tasks](https://docs.runwisp.com/configuration/tasks/).
- **Session key derivation is as costly as the login itself.** The JWT signing key is now derived from the password with PBKDF2-HMAC-SHA256 (600,000 rounds) instead of a single fast hash, so a captured session token is no cheaper to brute-force offline than a login transcript — closing a shortcut around the login's PBKDF2 hardening on TLS-less deployments. Upgrading rotates the key, so existing browser sessions must log in once more. See [Auth](https://docs.runwisp.com/operations/auth/).
- **Launch-ticket redirect rejects backslash open-redirects.** The optional post-login `redirect` target now drops paths containing a backslash (e.g. `/\evil.com`), which browsers normalize into a scheme-relative `//evil.com`; only genuine same-origin paths are honored.
- **A running execution's duration ticks every second.** The "Ran for" readout in the Web UI run detail now counts up live while a run is in-flight (optimistic, client-side) and freezes at the wall-clock total when it ends, instead of only updating on the next event. See [Web UI tour](https://docs.runwisp.com/getting-started/web-ui-tour/).
- **Web UI is push-driven, over one SSE connection shared across all tabs.** A single `/api/stream` feed (run lifecycle, system samples, config-staleness, notifications) replaces timer polling and the stream-per-concern model; an elected leader tab holds the one connection and rebroadcasts to the rest, so any number of open tabs can't exhaust the browser's per-origin connection limit. If live updates ever do stall, the UI flags it ("Updates paused") and recovers on its own.

## [0.11.0] - 2026-06-26

### Added

- **TUI task & run inspector (`i`).** An on-demand panel showing a task's definition and recent health (success rate, last failure), or a run's full facts (exit code, trigger, retry lineage) in a log view — surfaced on a keypress instead of crowding the header. See [the TUI tour](https://docs.runwisp.com/getting-started/tui-tour/).
- **Bulk run cleanup in the TUI.** Multi-select runs with `space` (or `a` to select every run matching the current filter), then delete, cancel, or re-run them at once; the delete is undoable.
- **Reload `runwisp.toml` from the TUI (`R`).** The same validate-first reload as `runwisp reload`, without leaving the TUI. See [Reload](https://docs.runwisp.com/operations/reload/).
- **Progress bars and live redraws render cleanly.** Carriage-return progress bars and multi-line ANSI redraws are now interpreted as a terminal would: the log keeps the finished frame instead of raw `\r`/escape soup, and live viewers (Web UI and TUI) watch the active region update in place. See [Logs](https://docs.runwisp.com/concepts/logs/#progress-bars--live-redraws).
- **Rewind a settled redraw's frames.** A finished progress bar or redraw keeps a sampled, best-effort history you can scrub back to — click the line in the Web UI, use `[`/`]` then `enter` in the TUI, or `GET …/log/line/{n}/history`. See [Logs](https://docs.runwisp.com/concepts/logs/#rewinding-the-frames).
- **`runwisp demo --no-tui`.** Leaves the demo daemon running in the background and prints its Web UI password to stdout instead of opening the TUI — usable over SSH or in scripts. See [CLI](https://docs.runwisp.com/operations/cli/#station-and-demo).
- **Linkable executions.** Picking a run in the Web UI now puts its ID in the URL path (`/tasks/<name>/<id>` and `/runs/<id>`) — on a task's page and the All Runs page — so an individual execution can be bookmarked or shared; a new task-agnostic `GET /api/runs/{runId}` restores a shared link to any run.
- **Filter runs in the Web UI.** A filter popover on the run list narrows by status (five outcome buckets — Running, Succeeded, Failed, Skipped, Stopped — with an Advanced expander for exact statuses), a From/To date range, task, trigger, an exit-code expression (`137`, `>100`, `>100 <150`), and retries — all applied server-side and mirrored as `GET /api/runs` query parameters. It opens over the run detail (a bottom sheet on phones), leaving the list visible. See [Web UI tour](https://docs.runwisp.com/getting-started/web-ui-tour/#filtering).

### Changed

- **Lower idle memory.** RSS now settles toward the daemon's working set instead of camping at its high-water mark after a spike.
- **TUI run list filters; the sidebar filters as you type.** `f` filters runs by outcome, with a banner under the column header naming the active filter so the narrowed view is obvious; `/` on the sidebar filters tasks by name (it's an explicit mode, so `q` types into the filter instead of quitting). The run list is always newest-first — page it with `Home`/`End`/`PgUp`/`PgDn`. See [the TUI tour](https://docs.runwisp.com/getting-started/tui-tour/).
- **Destructive TUI actions confirm; deletes are undoable.** Trigger, re-run, stop, and restart ask before they act; deleting runs (single or bulk) acts immediately and offers a `u` undo toast instead. Mark every notification read with `a` in the notifications panel.
- **Tidier log directories.** Each run's index, timestamp, rotation, and frame-history sidecars are now consolidated into a single hidden `.log.meta` container, so an `ls` of a log directory shows only the `.log` files. See [Logs](https://docs.runwisp.com/concepts/logs/#the-sidecar-container-logmeta).
- **Service instances are labelled 1-based.** A multi-instance service now shows every run as `name#1`, `name#2`, `name#3` in the Web UI and TUI instead of `name`, `name#1`, `name#2`; a single-instance service stays just `name`. See [Services](https://docs.runwisp.com/configuration/services/).
- **TUI Run Now dialog tells you how to toggle a flag.** A focused flag shows an inline cue, the key legend names the action for whatever field is focused, and `←/→` toggle a flag alongside `space`/`x`. See [Parameters](https://docs.runwisp.com/configuration/tasks/#parameters).
- **Port already taken by another RunWisp daemon.** Launching `runwisp` when a daemon from a _different_ data directory holds the port now names that daemon's datadir and config and offers to connect to it or stop it and launch here, instead of the generic "another process" error. A new local-only `GET /api/instance` (loopback/socket; 403 over the network) backs the discovery.
- **Responsive TUI execution table.** Column widths now flex with the terminal — columns grow proportionally up to a per-column maximum and shrink toward sensible floors, and the main panel is capped to a readable max width so it stays left-aligned instead of stretching edge-to-edge on wide terminals.
- **Web UI visual identity: teal brand, slate neutrals.** The dashboard now reads in a deep-teal brand accent over cool slate neutrals, with an instrument-style execution detail and a black-box console. Light and dark both retuned.
- **Task view rebuilt around the run history.** The history rail and run detail now fill the page edge-to-edge as one card-less surface, divided by a single spine. Run controls live in the detail header: a split Run button triggers with defaults (and queues at max concurrency) with a dropdown to re-run a selected run pre-filled with its inputs; services show Stop/Restart in the same spot. Search moved into a single field in the app header — centered between the breadcrumb and status chips (⌘K focuses it) — that searches run output on a task and filters the run list elsewhere, and the All Runs page adopts the same card-less surface, instrument-style detail, dense status-led rows, and hover-revealed row selection.

### Fixed

- **TUI help overlay (`?`) scrolls.** The keyboard-shortcut reference is taller than most terminals and was cut off at the bottom; it now scrolls with `↑/↓`, `PgUp`/`PgDn`, `g`/`G`, and the mouse wheel. See [the TUI tour](https://docs.runwisp.com/getting-started/tui-tour/).
- **Maximized log console showed nothing until you scrolled.** Expanding the console on a long run rendered a blank viewport until the first scroll event; it now re-syncs its scroll position on resize so lines appear immediately.
- **Run-list sort toggle had no effect.** `GET /api/runs?sort_direction=…` (and the per-task runs list) ignored the direction unless a `sort_field` was also given, so the Web UI's sort button never reordered anything; the default column now honors an explicit direction.
- **TUI run-detail Delete button.** Clicking 🗑 Delete with the mouse now opens the confirm dialog, and keyboard focus reaches the action button from both header rows.
- **Empty TUI run list no longer collapses.** A list with no runs (or a filter that matched nothing) now fills the panel with its footer pinned to the bottom, instead of bunching up under the header.
- **Fatal boot errors are no longer silent in TUI mode.** `runwisp` died with exit 1 and no output when startup failed before the TUI attached (e.g. a config parse error); the error now reaches stderr.
- **`runwisp exec` no longer drops output if its log stream blips.** When the live stream ended without a completion event (a transport hiccup under load), the command could exit having printed none of the run's captured output; it now reconnects from the last line it saw and prints the persisted tail.
- **A cancelled request no longer looks like a server error.** When a client disconnects mid-query (a browser aborting a superseded fetch), the interrupted read now returns `408` instead of a `500`, and genuine `500`s log their underlying cause instead of discarding it.

## [0.10.0] - 2026-06-18

### Added

- **`params` on `[tasks.*]`.** Let a task take inputs — env vars, arguments, options, and flags — that you fill in when you trigger it by hand from the UI, TUI, or REST; scheduled runs fall back to the defaults you declare. Clearing a value omits the parameter entirely (the default is not re-applied), and you can pass an explicit empty string when you mean one. Values are passed safely as arguments and env (never pasted into the shell) and saved with the run so you can see what it ran with. See [Parameters](https://docs.runwisp.com/configuration/tasks/#parameters).
- **Configurable control socket (`--socket` / `RUNWISP_SOCKET`).** Set the daemon's socket path explicitly so a bind-mounted `--data` can't break it and CLI commands can reach a daemon without restating `--data`. See [Daemon](https://docs.runwisp.com/configuration/daemon/#control-socket).
- **Bundled tzdata.** IANA time zones now resolve on slim images (Alpine/distroless) without installing `tzdata`.
- **`runwisp exec --url`.** Trigger a task on a remote daemon over the network: it logs in (CHAP), follows the live log stream, and exits with the task's exit code, caching the session token so repeated calls don't re-authenticate. Add `--detach` to fire-and-forget. See [Triggering a task remotely](https://docs.runwisp.com/recipes/remote-trigger/).
- **`POST /api/tasks/{name}/run?wait=true`.** Block the trigger request until the run finishes and get the completed run (with `exit_code`) back in one call — no trigger-then-poll loop. Bound the hold with `wait_timeout` (seconds). See [Triggering a task remotely](https://docs.runwisp.com/recipes/remote-trigger/).

### Changed

- **Runs are identified by when they ran.** The Web UI's run lists and detail header now lead with the run's start time, outcome, trigger, and a retry badge instead of an opaque ULID suffix (`Run #52TNPQK0`); the full run ID stays visible and copyable in the detail panel.
- **Daemon-owned compose containers.** Services-mode containers are labelled, reclaimed before launch, and removed on exit, so a daemon restart or `kill -9` no longer collides with its own leftover container and drives the service FATAL. See [Compose profiles](https://docs.runwisp.com/configuration/compose/#profiles).
- **Clearer startup/shutdown logs.** A fatal server error logs its real cause instead of a phantom `signal=terminated`, the stale-socket message says a daemon may already be running, and a slow listener bind no longer emits a spurious health-check warning.
- **Section-aware config errors.** A misplaced `on_overlap`/`timezone`/`host`/`port` now hints at the correct section in the unknown-key error.

### Fixed

- **Skipped runs now show up live.** A run dropped by an `on_overlap = "skip"` policy emits a terminal event, so it reaches the Web UI as `skipped` over SSE instead of appearing stuck in `pending` until a page reload.
- **Spring-forward cron ticks no longer vanish.** A cron like `0 2 * * *` whose time falls in the DST gap now fires once at the gap end (the next valid instant). See [DST behaviour](https://docs.runwisp.com/concepts/scheduling/#dst-behaviour).
- **Horizontal scrolling in the log viewer** has the line-number gutter pinned.
- **Control socket on bind mounts.** A socket whose filesystem rejects `chmod` (Docker Desktop bind mounts, some network FS) is tolerated with a warning now.

## [0.9.0] - 2026-06-12

### Added

- **`runwisp import cron` / `runwisp import supervisord`.** Convert an existing crontab or supervisord config into an annotated `runwisp.toml`, with inline `# TODO`s for anything that needs a human. See [Converting crontabs](https://docs.runwisp.com/replacing-cron/converting-crontabs/) and [Migrating from supervisord](https://docs.runwisp.com/recipes/migrating-from-supervisord/).
- **`depends_on` on `[services.*]`.** Gate a service's boot on other services becoming healthy, with reverse-order teardown on shutdown — boot ordering only, never a workflow DAG, and it never deadlocks (a dependency that won't come up starts the dependent anyway with a warning). See [Boot order with `depends_on`](https://docs.runwisp.com/configuration/services/#boot-order-with-depends_on).
- **`include` on `[daemon]`.** Glob extra TOML files (e.g. `conf.d/*.toml`) into the config so tasks can be split across files; collections accumulate, names stay unique across files, and singleton tables stay in the root. See [Splitting config across files](https://docs.runwisp.com/configuration/daemon/#include).
- **`runwisp reload` (and `SIGHUP`) for explicit, validated config reload.** Pick up `runwisp.toml` task add/change/remove edits in a running daemon without a restart; validate-first, so a bad edit or a restart-only change is rejected and the live set is untouched. See [Reload](https://docs.runwisp.com/operations/reload/).
- **`jitter` on `[tasks.*]` / `[defaults]`.** Pace cron tasks that share a fire time through a daemon-wide one-at-a-time gate so they take turns instead of stampeding — each runs as soon as the gate frees and slips up to its window only under contention. See [jitter](https://docs.runwisp.com/configuration/tasks/#jitter).
- **Missed-run alerts.** A scheduled run skipped because the daemon was down is detected on restart, recorded as a browsable `missed` run, and raised as a failure-level alert — silence it per task or globally with `notify_on_missed`. See [Missed ticks](https://docs.runwisp.com/concepts/scheduling/#missed-ticks-catchup).
- **`working_dir` and `shell` on `[tasks.*]` / `[services.*]`.** Run a command in a specific directory and under a chosen interpreter (e.g. `/bin/bash`); `shell` also takes a `[defaults]` value. See [Working directory & shell](https://docs.runwisp.com/configuration/tasks/#working-directory--shell).
- **`exit_codes` on `[tasks.*]` / `[services.*]` / `[defaults]`.** List the exit codes treated as success (default `[0]`) so a non-zero "nothing to do" code doesn't trip retries or alerts. See [Retries & timeout](https://docs.runwisp.com/configuration/tasks/#retries--timeout).
- **`stop_signal` on `[tasks.*]` / `[services.*]` / `[defaults]`.** Choose the signal that opens the stop ladder before SIGKILL (default `SIGTERM`); `SIGKILL` skips the grace window. See [Retries & timeout](https://docs.runwisp.com/configuration/tasks/#retries--timeout).
- **`priority` and `autostart` on `[services.*]`.** `priority` fixes the boot start order (lowest first, deterministic — not a dependency); `autostart = false` defines a service that boots stopped until you start it from the UI/API. See [Startup](https://docs.runwisp.com/configuration/services/#startup).
- **`umask` on `[tasks.*]` / `[services.*]`.** Set the octal file-creation mask for a run (e.g. `"027"`); applied per-process so concurrent runs never affect each other. See [Working directory & shell](https://docs.runwisp.com/configuration/tasks/#working-directory--shell).
- **`run_on_start` on `[tasks.*]`.** Fire a task once at daemon boot, on top of any `cron` — the `@reboot` equivalent, tagged `triggered_by = startup`. See [Scheduling](https://docs.runwisp.com/configuration/tasks/#scheduling).
- **`user` on `[tasks.*]` / `[services.*]`.** Run as another OS user (`user` or `user:group`, name or numeric id) when the daemon runs as root. See [Working directory & shell](https://docs.runwisp.com/configuration/tasks/#working-directory--shell).
- **`restart_attempts` on `[services.*]` / `[defaults]`, plus FATAL services.** A service that keeps fast-failing (exits below `healthy_after`) now tolerates `restart_attempts` failed starts in a row before going FATAL — it stops restarting, records a `start_failed` run, and rings the bell instead of flapping forever. See [When a service can't start](https://docs.runwisp.com/configuration/services/#when-a-service-cant-start-fatal).
- **Six-field cron with second precision.** `cron` now accepts an optional leading seconds field, so `*/30 * * * * *` fires every 30 seconds aligned to the wall clock. Existing 5-field specs are unchanged. See [Scheduling](https://docs.runwisp.com/configuration/tasks/#scheduling).

### Changed

- **`backoff_reset_after` renamed to `healthy_after`**, which now governs both the restart-backoff reset and the failed-start/FATAL threshold. See [Healthy threshold](https://docs.runwisp.com/concepts/retries/#healthy-threshold-healthy_after).
- **`keep_for` is now capped at ~100 years** to catch typos at config load. See [Logs & retention](https://docs.runwisp.com/configuration/tasks/#logs--retention).

### Fixed

- **Spurious "managed by systemd" quit prompt.** A daemon spawned by `runwisp` / `runwisp demo` from a systemd-scoped terminal no longer inherits `INVOCATION_ID` and falsely self-reports as service-managed, so the TUI's quit dialog offers "Shut Down" again.

## [0.8.0] - 2026-06-09

### Added

- **Passwordless mode.** Opt-in `RUNWISP_NO_AUTH=1` disables the login boundary for local dev / trusted networks, with a startup banner and a persistent Web UI badge. See [Auth](https://docs.runwisp.com/operations/auth/#running-without-a-password).
- **Discord notifications.** New `type = "discord"` notifier — color-coded embeds posted to a Discord channel webhook. See [Discord provider](https://docs.runwisp.com/notifications/providers/discord/).
- **Webhook notifications.** New `type = "webhook"` notifier — POSTs structured JSON to any URL with optional custom headers. See [Webhook provider](https://docs.runwisp.com/notifications/providers/webhook/).
- **`${VAR}` / `${file:path}` substitution in `runwisp.toml`.** Any string value can pull from the daemon's environment or a file at config load; `run` is left to the shell. See [Substitution](https://docs.runwisp.com/configuration/substitution/).
- **`secrets` and `secrets_file` on `[tasks.*]` / `[services.*]` / `[defaults]`.** Same mechanics as `env`, but keys and values never leave the daemon. See [Environment & secrets](https://docs.runwisp.com/configuration/tasks/#environment--secrets).
- **`runwisp stop` and `runwisp restart`.** Service-aware: they delegate to systemd / launchd when the daemon runs under a managed unit, and fall back to SIGTERM + wait otherwise. See [Autostart / Stop & restart](https://docs.runwisp.com/operations/autostart/#stop--restart).
- **Stale-config notice.** When `runwisp.toml` (or an `env_file`) changes after boot, `runwisp status`, the TUI header, and a dismissible Web UI banner all point at `runwisp restart`.
- **Config errors that explain themselves.** Bad cron expressions fail at load with the expected grammar, unknown TOML keys suggest the closest valid one, and bad durations show the accepted syntax — same checks in `runwisp validate`, which now also prints advisory warnings. See [Tasks / Scheduling](https://docs.runwisp.com/configuration/tasks/#scheduling).
- **Plain-English schedules and status tooltips in the Web UI.** Cron renders humanized ("Every 5 minutes") with the raw expression in a tooltip, every run-status badge explains itself on hover, and empty states and the login modal say where to go next.
- **`?` help overlay in the TUI.** Every keyboard shortcut, grouped by context.
- **`runwisp demo`.** Boots a throwaway instance with a realistic config and hundreds of pre-seeded historical runs (with real on-disk logs) so you can explore the TUI and Web UI without writing a `runwisp.toml`. Everything lives in a temp directory that's deleted when the daemon stops. See [Quick start](https://docs.runwisp.com/getting-started/quick-start/).
- **Structured daemon logging.** `runwisp daemon` logs every run start, success, and failure with exit code, end reason, and duration. New `--log-level` / `--log-format` flags and `RUNWISP_LOG_LEVEL` / `RUNWISP_LOG_FORMAT` env vars; JSON output for log pipelines. See [Operations / Logging](https://docs.runwisp.com/operations/logging/).

### Changed

- **Task and service names may now contain `:`** (e.g. `[tasks."db:backup"]` — TOML needs the quotes). See [\[tasks.\*\]](https://docs.runwisp.com/configuration/tasks/).
- **Log console matches the app theme.** ANSI colors in run output now map to the RunWisp palette, and the console chrome uses the design-system grays.
- **Breaking: `env_file` values are now visible in the API/UI** — use `secrets_file` for credentials.
- **Breaking: notifier `*_env` / `*_file` keys are gone.** Set `webhook_url`, `bot_token`, `password` directly, with `${...}` substitution for env vars and files.
- **CLI dead ends now point somewhere.** `runwisp exec <typo>` suggests matching task names, unreachable-daemon errors say how to start one, and first-run output links the docs.
- **Quieter daemon output.** HTTP access lines share the slog shape and destination; routine 200/401 traffic (health, SSE keepalives, anonymous polling) moves to `debug`; startup banner absorbs init warnings; redundant post-banner lines are gone; data-directory section collapses to one absolute `Data` line; Ctrl+C-triggered failures no longer surface as `WARN`/`ERROR`.

### Fixed

- **Run detail stats no longer overlap at narrow widths.** The Started / Duration / Exited box now reflows with the panel width instead of letting the date spill into the duration.
- **Refreshing the Web UI on a task whose name contains a dot no longer 404s.** The daemon mistook `/tasks/backup.daily` for a missing static asset instead of serving the dashboard.
- **The dashboard's "Up next" panel no longer goes stale.** Next-run times refresh when a scheduled run fires, and relative timestamps keep ticking while the page sits open.
- **`runwisp status` now talks to the daemon over the local Unix socket.** It works without a password and actually prints version/uptime — the old TCP path silently dropped the system-stats call as unauthorized.
- **Scroll-to-top in the log viewer no longer spins forever.** The first log page (`from=0`) was mistaken for an unset anchor and served the tail instead, so the top of a multi-thousand-line run never loaded.
- **The in-app notification stream no longer panics when notifications fail to initialize.** A nil hub leaked through as a non-nil interface and crashed `/api/notifications/stream`; it now falls back to a keepalive-only stream.

## [0.7.0] - 2026-05-27

### Added

- **Dark mode in the Web UI.** Header theme switch with Auto / Light / Dark; Auto follows the OS and updates live. Choice is remembered and applied before paint — no flash on load.
- **Full-text log search across a task's runs.** Press <kbd>/</kbd> in the TUI or <kbd>⌘K</kbd> / <kbd>Ctrl K</kbd> in the Web UI; also at `GET /api/tasks/{name}/log/search`. See [Logs / Search](https://docs.runwisp.com/concepts/logs/#full-text-search).
- **Docker Compose services.** Drop a `[compose.*]` table next to a `docker-compose.yml` and every service becomes a supervised, observable RunWisp service. See [`[compose.*]`](https://docs.runwisp.com/configuration/compose/) and the [migration guide](https://docs.runwisp.com/recipes/migrating-from-docker-compose/).

## [0.6.0] - 2026-05-22

### Added

- **Email (SMTP) notifications.** New `type = "smtp"` notifier with STARTTLS, implicit TLS, optional auth, and inline recipient overrides. See [Notifications / Email](https://docs.runwisp.com/notifications/providers/smtp/).
- **`runwisp service install` for systemd / launchd autostart.** Companions: `service uninstall`, `service status`, `--print` to emit the unit. See [Operations / Autostart](https://docs.runwisp.com/operations/autostart/).
- **Per-task `env` and `env_file`.** Inline values on `[tasks.*]` / `[services.*]` / `[defaults]` or dotenv from disk. `env_file` contents never leave the daemon — API and UI only show the path.
- **Prometheus `/metrics` endpoint (opt-in).** OpenMetrics 1.0 covering run counters, last-failure, active-run gauges, and daemon resource usage. See [Operations / Metrics](https://docs.runwisp.com/operations/metrics/).
- **Bulk run actions in the Web UI with undo.** Re-run, Cancel, Delete across selected rows; 5-second undo toast.
- **Delete a run from the Web UI and TUI.** Trash button on the run detail panel; <kbd>D</kbd> in the TUI exec view.
- **`[daemon] external_url` for notification deep-links.** Slack and Telegram messages include a direct link to the run.
- **Web UI sidebar collapses on narrow viewports.** Hamburger menu on phones and tablets.
- **Trigger-type icons next to every task.** Server (service), clock (cron), hand (manual).
- **Notification "View run →" chip.** Run-scoped in-app notifications carry a chip with the short run ID.

### Changed

- **Web UI design refresh.** Unified radius, tone, and shadow across panels; topbar connection pip on every page; runs list is server-paginated and virtualized.
- **Slack and Telegram messages got a facelift.** Headline with emoji + verb, exit code, duration, last 3 lines of output on failure, deep-link when [`[daemon] external_url`](https://docs.runwisp.com/configuration/daemon/#external_url) is set.
- **Default data directory is now `./.runwisp/`** (was `./data/`). Pass `--data data` to restore the old path; absolute paths are unaffected.
- **System resources panel shows live memory bytes.** `used / total` alongside the percentage.
- **OpenAPI exposes `EndReason` as a named schema.** Single shared enum instead of inline per call site.

### Fixed

- **Service runs no longer claim to be API-triggered.** Boot, crash, and slot-refill runs show **Service**; operator-initiated REST restarts still show **API**.
- **Graceful shutdown is instant when idle.** The retention ticker no longer holds the daemon open for the full `shutdown_timeout`.

## [0.5.0] - 2026-05-13

### Added

- **Local CLI/TUI connects over a Unix socket — no password needed.** `0600` socket in the data dir bypasses the password/JWT flow for local clients; remote clients still authenticate.
- **`runwisp password` prints the ephemeral boot password.** For a second-device Web UI login. Unix-socket only; operator-supplied passwords are never disclosed.
- **Download a run's full log from the Web UI and TUI.** Rotated + current segments delivered as one `text/plain` file. TUI keybinding: <kbd>d</kbd>.
- **`runwisp validate <path>` now uses the daemon's loader.** Same parser, same errors, same hints.
- **Resolved scheduler timezone visible in both UIs and `/health`.**
- **Inline notification targets in `notify_on_failure` / `notify_on_success`.** Use `"<id>:<target>"` to override a notifier's channel or `chat_id` per route.

### Removed

- **Password and JWT secret no longer written to disk (BREAKING).** Password comes from `RUNWISP_PASSWORD` or is regenerated each boot; the JWT key is derived via HKDF.
- **`data/password` file gone.**
- **`runwisp init` gone.** Running `runwisp` in an empty directory now scaffolds a starter file and launches the TUI in one step.
- **`runwisp run-task` gone.** `runwisp exec <task>` handles both daemon-dispatch and in-process modes.
- **`runwisp.example.toml` gone.** Starter `runwisp.toml` and the docs site are the single reference.

### Changed

- **`replica_index` → `instance_index` everywhere.** API, SQL, Web UI, TUI.
- **`append_notifiers` → `global_notifiers`.** Same precedence, clearer name.
- **`queue_size` removed from `[notify]`.** Fixed internal defaults.
- **`history_keep` defaults to `1024`; `history_keep_for` defaults to `90d`.**
- **Services can be permanently stopped from the Web UI and TUI.** Stop Service / Restart Service buttons control supervisor refill.
- **Run / Stop / Restart buttons are contextual** and disable when not applicable, with a tooltip.
- **`max_catch_up_runs` no longer capped at 10 000.**
- **Run log file paths use UTC timestamps.** DST flips no longer shift placement.
- **`parallelism` → `max_concurrent` on `[tasks.*]` (BREAKING).** Removed from `[services.*]`; replica count is `instances`.
- **`graceful_stop` governs every kill path.** Per-task field (default `"5s"`): SIGTERM, wait, SIGKILL — across timeouts, overlap, manual stop, and shutdown.
- **Daemon shutdown bounded by `[daemon] shutdown_timeout`** (default `"10s"`). Unfinished runs record `end_reason = "daemon_stopped"`.
- **Service restart backoff is configurable** via `[defaults] backoff_reset_after = "60s"` plus per-service override.
- **DST fall-back days no longer double-fire.** Suppressed firing records `end_reason = "dst_skipped"`.
- **`[scheduler] timezone` defaults to the host system timezone.** Falls back to `UTC` if undetectable.
- **Numeric config fields take literal values (BREAKING).** `"unlimited"`, `"inherit"`, `0`, and `-1` are gone; omit to inherit.
- **`log_on_full = "kill_task"` records killed runs as `log_overflow`.**
- **No log-index sidecars (`.idx`, `.tidx`) for runs under 1 024 lines.**
- **Pre-1.0 rename pass (BREAKING).** `retry_backoff` and `restart_backoff` share one enum (`constant` / `linear` / `exponential`); `runwisp exec` replaces `trigger`, `run`, and `run-task`; `[notify] disable_inapp` replaced by `[notify] append_notifiers`.
- **Log streaming redesigned around absolute line numbers (BREAKING).** `GET /log` paginates `{n, ts, stream, text}`; `GET /log/raw` concatenates segments; `GET /log/stream` emits `line | rotated | dropped | done` SSE events; native `Last-Event-ID` resume; tail-from-end via `?from=-1000`.

### Fixed

- **Outbound notifiers coalesce by default.** One Slack/Telegram message per failure burst plus a window-close summary. Opt out with `[notify] coalesce_outbound = false`.
- **Skipped runs record `end_reason = "skipped"`.** `on_overlap = "skip"` rejections no longer count as failures.
- **`RUNWISP_PASSWORD` no longer written back to `data/password`.**
- **`notify.history_keep_for` accepts day/week units** (`"30d"`, `"4w"`).
- **`min_free_space` honours `log_on_full = "kill_task"`** and fires a `log.disk_pressure` notification once per run.
- **SSE log stream drains large outputs.** >1 MB of un-emitted log data flushes fully before completion.
- **TUI and Web UI open long logs at the tail** in a single round-trip; older content loads on scroll-up.

## [0.4.0] - 2026-05-06

### Added

- **Notifications.** In-app alerts on every failed, timed-out, or crashed run; add a `[[notifier]]` block to route the same events to Slack or Telegram.

### Changed

- **Default HTTP port `8080` → `9477`.** Pass `--port 8080` to restore.

### Fixed

- **Version reported correctly everywhere.** CLI, TUI, and Web UI no longer show `0.0.0-dev` on released builds.
- **Durations and sizes serialise as integers.** `timeout`, `restart_delay`, `retry_delay`, `keep_for` are nanoseconds; `log_max_size` is bytes. Malformed values rejected at startup.

## [0.3.0] - 2026-04-29

### Added

- **Always-on services with `[services.NAME]`.** A new top-level section for long-lived processes; RunWisp keeps `instances` replicas alive and restarts each with exponential backoff.
- **Configurable restart backoff.** Per-service `restart_delay` and `restart_backoff`; replicas that run at least 60 s reset their backoff.
- **`POST /api/tasks/{name}/restart`.** Cancels every active replica; supervisor refills each slot. Restart Service buttons in Web UI and TUI.
- **`replica_index` on every run.** Persisted and surfaced in the API; multi-replica services suffix with `#N`.

### Changed

- **`restart = "always"` on `[tasks.NAME]` is now rejected.** Always-on belongs in `[services.NAME]`.
- **`runwisp list` shows `(service xN)`** alongside cron expressions and `(manual)`.

### Fixed

- **Services self-heal after manual stop or service-restart.** Supervisor refills each freed slot at its original replica index.
- **Hardened defaults for public deployments.** Owner-only data-dir perms, symlink-safe writes, explicit issuer/audience JWT claims, `Secure` cookie only on real TLS or trusted proxy; open `RUNWISP_TRUST_PROXY` ranges (`0.0.0.0/0`, `::/0`) are a startup error.
- **Noisy clients can't starve the daemon.** API request body cap 1 MiB, headers 64 KiB, log streams 64 global / 8 per IP, enforced against the real TCP peer.

## [0.2.0] - 2026-04-25

### Improved

- **Config format moved from YAML to TOML.** `runwisp.yaml` is no longer read; per-task fields flattened and renamed. `runwisp add` / `runwisp edit` are gone — edit the TOML file directly.
- **Shorter launch-ticket URLs.** 43 base62 chars instead of 64 hex — same ~256 bits of entropy.

### Added

- **Fullscreen log streaming in the TUI.** Press <kbd>f</kbd> to expand; line numbers disappear and text selection works with the mouse.

### Fixed

- **TUI sidebar navigation while viewing a run.** Enter on a sidebar item now consistently switches view.

## [0.1.2] - 2026-04-23

### Improved

- **Friendlier CLI error messages.** Login rejections, retry exhaustion, port conflicts, and rate-limits print formatted, coloured errors with concrete next steps.
- **Smaller footprint.** ~20% less idle memory (27 MB → 22 MB), ~22% smaller binary (23 MB → 18 MB), default `GOMEMLIMIT` of 128 MiB.
- **Faster, more reliable daemon startup.** Simplified coordination between health poller, log tailer, and PID watcher; fatal log lines abort startup immediately.
- **`runwisp add` / `runwisp edit` share one save path.**
- **Consistent SSE reconnect behaviour across UI streams.**

## [0.1.1] - 2026-04-22

### Added

- WebUI shows a "Connection Lost" panel with live downtime, retry countdown, and manual retry when the daemon is unreachable.
- Sidebar shows a live connection status indicator; clicking it when offline triggers an immediate reconnect.

### Fixed

- Port conflicts on daemon startup now name what's blocking the port instead of silently timing out.
- Daemon startup failures always print the log tail, regardless of how the process failed.
- Startup-time process exit is now distinguished from a runtime exit in error messages.

## [0.1.0] - 2026-04-20

### Added

- Initial public release of RunWisp — open-source cron replacement and process supervisor.
- Single binary daemon with embedded SQLite, REST API, and SSE log streaming.
- Embedded Svelte 5 web dashboard served directly by the daemon.
- CLI commands: `run`, `trigger`, `status`, `list`, `add`, `edit`, `validate`, `tui`, `daemon`, `openapi`.
- Bubbletea terminal UI (`tui` command) with home view, exec list, log pane, and dialogs.
- Task scheduler with concurrency, restart, missed-run, and retention policies.
- CHAP authentication for the HTTP API.
- Deterministic human-readable instance fingerprint based on machine-id and working directory.

[Unreleased]: https://github.com/runwisp/runwisp/compare/v1.16.0...main
[1.16.0]: https://github.com/runwisp/runwisp/compare/v1.15.0...v1.16.0
[1.15.0]: https://github.com/runwisp/runwisp/compare/v1.14.0...v1.15.0
[1.14.0]: https://github.com/runwisp/runwisp/compare/v1.13.0...v1.14.0
[1.13.0]: https://github.com/runwisp/runwisp/compare/v1.12.0...v1.13.0
[1.12.0]: https://github.com/runwisp/runwisp/compare/v1.11.0...v1.12.0
[1.11.0]: https://github.com/runwisp/runwisp/compare/v1.10.0...v1.11.0
[1.10.0]: https://github.com/runwisp/runwisp/compare/v1.9.3...v1.10.0
[1.9.3]: https://github.com/runwisp/runwisp/compare/v1.9.2...v1.9.3
[1.9.2]: https://github.com/runwisp/runwisp/compare/v1.9.1...v1.9.2
[1.9.1]: https://github.com/runwisp/runwisp/compare/v1.9.0...v1.9.1
[1.9.0]: https://github.com/runwisp/runwisp/compare/v1.8.0...v1.9.0
[1.8.0]: https://github.com/runwisp/runwisp/compare/v1.7.1...v1.8.0
[1.7.1]: https://github.com/runwisp/runwisp/compare/v1.7.0...v1.7.1
[1.7.0]: https://github.com/runwisp/runwisp/compare/v1.6.0...v1.7.0
[1.6.0]: https://github.com/runwisp/runwisp/compare/v1.5.1...v1.6.0
[1.5.1]: https://github.com/runwisp/runwisp/compare/v1.5.0...v1.5.1
[1.5.0]: https://github.com/runwisp/runwisp/compare/v1.4.0...v1.5.0
[1.4.0]: https://github.com/runwisp/runwisp/compare/v1.3.1...v1.4.0
[1.3.1]: https://github.com/runwisp/runwisp/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/runwisp/runwisp/compare/v1.2.0...v1.3.0
[1.2.0]: https://github.com/runwisp/runwisp/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/runwisp/runwisp/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/runwisp/runwisp/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/runwisp/runwisp/compare/v0.16.4...v1.0.0
[0.16.4]: https://github.com/runwisp/runwisp/compare/v0.16.3...v0.16.4
[0.16.3]: https://github.com/runwisp/runwisp/compare/v0.16.2...v0.16.3
[0.16.2]: https://github.com/runwisp/runwisp/compare/v0.16.1...v0.16.2
[0.16.1]: https://github.com/runwisp/runwisp/compare/v0.16.0...v0.16.1
[0.16.0]: https://github.com/runwisp/runwisp/compare/v0.15.1...v0.16.0
[0.15.1]: https://github.com/runwisp/runwisp/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/runwisp/runwisp/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/runwisp/runwisp/compare/v0.13.2...v0.14.0
[0.13.2]: https://github.com/runwisp/runwisp/compare/v0.13.1...v0.13.2
[0.13.1]: https://github.com/runwisp/runwisp/compare/v0.13.0...v0.13.1
[0.13.0]: https://github.com/runwisp/runwisp/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/runwisp/runwisp/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/runwisp/runwisp/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/runwisp/runwisp/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/runwisp/runwisp/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/runwisp/runwisp/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/runwisp/runwisp/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/runwisp/runwisp/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/runwisp/runwisp/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/runwisp/runwisp/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/runwisp/runwisp/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/runwisp/runwisp/compare/v0.1.2...v0.2.0
[0.1.2]: https://github.com/runwisp/runwisp/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/runwisp/runwisp/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/runwisp/runwisp/releases/tag/v0.1.0
