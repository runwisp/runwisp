<?php

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

declare(strict_types=1);

namespace RunWisp\Laravel;

use Illuminate\Console\Command;
use Illuminate\Console\Scheduling\CallbackEvent;
use Illuminate\Console\Scheduling\Event;
use Illuminate\Console\Scheduling\Schedule;
use Illuminate\Contracts\Foundation\Application;
use Illuminate\Support\Facades\Date;
use RunWisp\Run;

/** One run of a scheduled task: what `runwisp:work` starts for each run. */
final class RunCommand extends Command
{
    /** @var string */
    protected $signature = 'runwisp:run {name : The task name in RunWisp}';

    /** @var string */
    protected $description = 'Run one scheduled task now, as RunWisp does';

    public function handle(Schedule $schedule): int
    {
        $name = $this->argument('name');
        $name = is_string($name) ? $name : '';
        $event = (ScheduleUnits::map($schedule, $this->laravel)[$name] ?? [])[1] ?? null;
        if ($event === null) {
            $this->error("runwisp: no scheduled task is named \"$name\"");

            return 1;
        }
        $run = Run::current() ?? Run::manual($name);
        if (!$event->runsInMaintenanceMode() && $this->laravel->isDownForMaintenance()) {
            return $run->skip('the app is in maintenance mode');
        }
        $why = self::whyNot($event, $this->laravel);
        if ($why !== null) {
            return $run->skip($why);
        }

        return $run->execute(fn (): int => self::runEvent($event, $this->laravel, $run));
    }

    /**
     * Laravel's Event::filtersPass(), but says which filter said no; null when
     * they all pass. Same order and short-circuit, so no filter runs more
     * often than Laravel would run it: filters can have side effects.
     */
    private static function whyNot(Event $event, Application $app): ?string
    {
        $generic = 'a when(), skip() or between() filter said no';
        $read = static fn (string $name): mixed => property_exists($event, $name) ? (new \ReflectionProperty($event, $name))->getValue($event) : null;
        $filters = $read('filters');
        $rejects = $read('rejects');
        if (!is_array($filters) || !is_array($rejects)) {
            // A Laravel without them: it still knows whether to run.
            return $event->filtersPass($app) ? null : $generic;
        }
        (new \ReflectionProperty($event, 'lastChecked'))->setValue($event, Date::now());
        // Laravel 13 passes the event's parameters to them; 11 and 12 call them plainly.
        $call = (new \ReflectionClass($event))->hasMethod('callEventCallback')
            ? static fn (callable $callback): mixed => (new \ReflectionMethod($event, 'callEventCallback'))->invoke($event, $app, $callback)
            : static fn (callable $callback): mixed => $app->call($callback);
        $no = null;
        foreach ($filters as $callback) {
            if (is_callable($callback) && !$call($callback)) {
                $no = ['when', $callback];
                break;
            }
        }
        foreach ($no === null ? $rejects : [] as $callback) {
            if (is_callable($callback) && $call($callback)) {
                $no = ['skip', $callback];
                break;
            }
        }
        if ($no === null) {
            return null;
        }
        try {
            return self::describe($no[0], $no[1], $app->basePath());
        } catch (\ReflectionException) {
            return $generic;
        }
    }

    /** What the when() or skip() callback that said no is, in the words the schedule used. */
    private static function describe(string $kind, callable $callback, string $base): string
    {
        $returned = $kind === 'when' ? 'false' : 'true';
        if (!$callback instanceof \Closure) {
            $name = match (true) {
                is_object($callback) => $callback::class,
                is_array($callback) => implode('::', array_map(static fn (object|string $p): string => is_object($p) ? $p::class : $p, $callback)),
                is_string($callback) => $callback,
                default => '?',
            };

            return "the $kind() callback $name returned $returned";
        }
        $function = new \ReflectionFunction($callback);
        $file = (string) $function->getFileName();
        $vars = $function->getClosureUsedVariables();
        $scheduling = 'Scheduling' . DIRECTORY_SEPARATOR;
        if (str_ends_with($file, $scheduling . 'ManagesFrequencies.php') && isset($vars['startTime'], $vars['endTime'])) {
            // Laravel 13 keeps the times as written; 11 and 12 parse them first.
            [$start, $end] = array_map(static fn (mixed $t): string => $t instanceof \DateTimeInterface ? $t->format('H:i') : (is_scalar($t) ? (string) $t : '?'), [$vars['startTime'], $vars['endTime']]);

            return $kind === 'when' ? "outside between('$start', '$end')" : "inside unlessBetween('$start', '$end')";
        }
        if (str_ends_with($file, $scheduling . 'ManagesAttributes.php')) {
            if (array_key_exists('callback', $vars)) {
                // when(false), skip(true): Laravel wraps a value that isn't callable.
                return "$kind(" . json_encode($vars['callback'], JSON_UNESCAPED_SLASHES) . ')';
            }

            return 'withoutOverlapping() found it still running';
        }
        $prefix = rtrim($base, DIRECTORY_SEPARATOR) . DIRECTORY_SEPARATOR;
        $where = str_starts_with($file, $prefix) ? substr($file, strlen($prefix)) : $file;

        return "the $kind() at $where:{$function->getStartLine()} returned $returned";
    }

    /** Laravel's Event::run(), but a command's output goes to the run's log, not /dev/null. */
    private static function runEvent(Event $event, Application $app, Run $run): int
    {
        if ($event instanceof CallbackEvent) {
            $event->run($app);
        } elseif (!$event->shouldSkipDueToOverlapping()) {
            $event->callBeforeCallbacks($app);
            $cwd = getcwd();
            chdir($app->basePath());
            passthru((string) $event->command, $code);
            if ($cwd !== false) {
                chdir($cwd);
            }
            $event->finish($app, $code);
        } else {
            $event->skippedBecauseOverlapping = true;
        }
        if ($event->skippedBecauseOverlapping) {
            return $run->skip('withoutOverlapping() found it still running');
        }

        return (int) $event->exitCode;
    }
}
