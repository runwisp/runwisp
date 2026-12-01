<?php

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

declare(strict_types=1);

namespace RunWisp\Tests\Unit\Laravel;

use Illuminate\Console\Command;
use Illuminate\Console\Scheduling\Schedule;
use Illuminate\Foundation\Application;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Orchestra\Testbench\TestCase;
use RunWisp\Laravel\RunWispServiceProvider;
use RunWisp\Laravel\ScheduleUnits;
use RunWisp\Names;
use RunWisp\Run;
use RunWisp\Task;

final class LaravelTest extends TestCase
{
    protected function getPackageProviders($app): array
    {
        return [RunWispServiceProvider::class];
    }

    private function laravel(): Application
    {
        self::assertNotNull($this->app);

        return $this->app;
    }

    private function schedule(): Schedule
    {
        return $this->laravel()->make(Schedule::class);
    }

    public function testRunIsListedSinceTheDocsSayToRunItByHand(): void
    {
        self::assertFalse(Artisan::all()['runwisp:run']->isHidden());
    }

    public function testReloadIsACommandForDeployScripts(): void
    {
        self::assertArrayHasKey('runwisp:reload', Artisan::all());
    }

    public function testMapsEventsToTasks(): void
    {
        $schedule = $this->schedule();
        $schedule->command('inspire --quiet')->dailyAt('03:00')->timezone('Europe/Bratislava');
        $schedule->call(#[Task(retry_attempts: 2)] static fn () => null)->name('cleanup')->everyTenSeconds()->withoutOverlapping();
        $schedule->exec('echo hi')->hourly();
        $schedule->call(static fn () => null)->hourly()->environments(['production']);
        $warnings = [];

        $units = ScheduleUnits::map($schedule, $this->laravel(), static function (string $m) use (&$warnings): void {
            $warnings[] = $m;
        });

        self::assertSame(['inspire', 'cleanup', 'echo-hi'], array_keys($units));
        self::assertSame(['cron' => '0 3 * * *', 'timezone' => 'Europe/Bratislava'], $units['inspire'][0]->options);
        // Laravel gives every event the app's schedule timezone, so it fires as schedule:run would.
        self::assertSame(['cron' => '*/10 * * * * *', 'timezone' => 'UTC', 'on_overlap' => 'skip', 'retry_attempts' => 2], $units['cleanup'][0]->options);
        self::assertSame([PHP_BINARY, $this->laravel()->basePath('artisan'), 'runwisp:run', 'cleanup'], $units['cleanup'][0]->argv);
        self::assertSame([], $warnings);
    }

    public function testCommandsAndJobsTakeTheirNameAndKeysFromTheirClass(): void
    {
        Artisan::registerCommand(new SendReports());
        $schedule = $this->schedule();
        // By class, Laravel gives the event the command's description: that is no name.
        $schedule->command(SendReports::class)->daily();
        $schedule->command('inspire')->hourly();
        $schedule->job(new PruneUsers())->daily();
        $schedule->call([new Reports(), 'weekly'])->weekly();

        $units = ScheduleUnits::map($schedule, $this->laravel());

        self::assertSame(['reports', 'inspire', 'PruneUsers', 'Reports.weekly'], array_keys($units));
        self::assertSame(['cron' => '0 0 * * *', 'timezone' => 'UTC', 'description' => 'Send the daily reports', 'timeout' => '10m'], $units['reports'][0]->options);
        self::assertSame(['cron' => '0 0 * * *', 'timezone' => 'UTC', 'retry_attempts' => 1], $units['PruneUsers'][0]->options);
    }

    public function testNameNamesTheTask(): void
    {
        Artisan::registerCommand(new SendReports());
        $schedule = $this->schedule();
        $schedule->command(SendReports::class)->name('nightly-reports')->daily();
        $schedule->command('inspire')->name('quote')->hourly();
        $schedule->job(new PruneUsers())->name('prune')->daily();
        $schedule->call(#[Task('ignored')] static fn () => null)->name('clean.up')->hourly();
        $warnings = [];

        $units = ScheduleUnits::map($schedule, $this->laravel(), static function (string $m) use (&$warnings): void {
            $warnings[] = $m;
        });

        self::assertSame(['nightly-reports', 'quote', 'prune', 'clean.up'], array_keys($units));
        // The class's #[Task] keys still apply under the name() name, and its own description stays the description.
        self::assertSame(['cron' => '0 0 * * *', 'timezone' => 'UTC', 'description' => 'Send the daily reports', 'timeout' => '10m'], $units['nightly-reports'][0]->options);
        self::assertArrayNotHasKey('description', $units['quote'][0]->options);
        self::assertArrayNotHasKey('description', $units['clean.up'][0]->options);
        self::assertSame([], $warnings);
    }

    public function testASentenceIsTheDescriptionAndTheCommandOrJobNamesTheTask(): void
    {
        Artisan::registerCommand(new SendReports());
        $schedule = $this->schedule();
        $schedule->command('reports:send')->description('Email the daily sales digest (production only)')->daily();
        $schedule->job(new PruneUsers())->name('Remove stale users')->daily();
        $schedule->call(#[Task('closure-task')] static fn () => null)->description('Clean up the cache')->hourly();
        $schedule->call(static fn () => null)->name('Clean up old files')->hourly();
        $warnings = [];

        $units = ScheduleUnits::map($schedule, $this->laravel(), static function (string $m) use (&$warnings): void {
            $warnings[] = $m;
        });

        // The closure with only a sentence keeps its slug: that beats its file and line.
        self::assertSame(['reports', 'PruneUsers', 'closure-task', 'Clean-up-old-files'], array_keys($units));
        self::assertSame('Email the daily sales digest (production only)', $units['reports'][0]->options['description']);
        self::assertSame('Remove stale users', $units['PruneUsers'][0]->options['description']);
        self::assertSame('Clean up the cache', $units['closure-task'][0]->options['description']);
        self::assertSame('Clean up old files', $units['Clean-up-old-files'][0]->options['description']);
        self::assertSame([], $warnings);
    }

    public function testATaskAttributeDescriptionWins(): void
    {
        $schedule = $this->schedule();
        $schedule->call(#[Task(description: 'From the attribute')] static fn () => null)->description('A sentence about it')->hourly();

        $units = ScheduleUnits::map($schedule, $this->laravel());

        self::assertSame('From the attribute', array_values($units)[0][0]->options['description']);
    }

    public function testUnnamedClosuresAreNamedByTheirLineAndWarn(): void
    {
        $schedule = $this->schedule();
        $line = __LINE__ + 1;
        $schedule->call(static fn () => null)->hourly();
        $schedule->command('inspire')->hourly();
        $schedule->command('inspire')->daily();
        $warnings = [];

        $units = ScheduleUnits::map($schedule, $this->laravel(), static function (string $m) use (&$warnings): void {
            $warnings[] = $m;
        });

        $names = array_keys($units);
        self::assertSame(Names::slug(__FILE__ . ":$line"), $names[0]);
        self::assertSame(['inspire', 'inspire-2'], array_slice($names, 1));
        self::assertCount(2, $warnings);
        self::assertStringContainsString("has no name, so its run history is lost when that line moves; name it with ->name() or #[RunWisp\\Task('name')]", $warnings[0]);
        self::assertStringContainsString('"inspire-2"', $warnings[1]);
    }

    public function testRunsAClosure(): void
    {
        $this->schedule()->call(#[Task('cleanup')] static function (): void {
            echo "cleaned\n";
        });

        self::assertSame(0, $this->runTask('cleanup', $output));
        self::assertStringContainsString('cleaned', $output);
    }

    public function testAThrowingClosureFailsTheRun(): void
    {
        $this->schedule()->call(#[Task('broken')] static function (): void {
            throw new \RuntimeException('boom');
        });

        self::assertSame(1, $this->runTask('broken', $output));
    }

    public function testRunsACommandWithItsOutputAndCallbacks(): void
    {
        $after = null;
        $this->schedule()->exec('echo from-the-shell; exit 3')
            ->after(static function () use (&$after): void {
                $after = 'called';
            });

        self::assertSame(3, $this->runTask('echo-from-the-shell-exit-3', $output));
        self::assertStringContainsString('from-the-shell', $output);
        self::assertSame('called', $after);
    }

    public function testFiltersSkipTheRun(): void
    {
        $this->schedule()->call(#[Task('filtered')] static function (): void {
            echo "ran\n";
        })->when(false);

        self::assertSame(0, $this->runTask('filtered', $output));
        self::assertStringNotContainsString('ran', $output);
        self::assertStringContainsString("runwisp: skipped: when(false)\n", $output);
    }

    /** @return iterable<string, array{\Closure(\Illuminate\Console\Scheduling\Event): mixed, string}> */
    public static function filters(): iterable
    {
        yield 'skip(true)' => [static fn ($e) => $e->skip(true), 'skip(true)'];
        yield 'between()' => [static fn ($e) => $e->between('09:00', '17:00'), "outside between('09:00', '17:00')"];
        yield 'unlessBetween()' => [static fn ($e) => $e->unlessBetween('22:00', '06:00'), "inside unlessBetween('22:00', '06:00')"];
        yield 'invokable' => [static fn ($e) => $e->when(new Closed()), 'the when() callback ' . Closed::class . ' returned false'];
    }

    /** @param \Closure(\Illuminate\Console\Scheduling\Event): mixed $filter */
    #[\PHPUnit\Framework\Attributes\DataProvider('filters')]
    public function testASkipSaysWhichFilterSaidNo(\Closure $filter, string $why): void
    {
        Carbon::setTestNow('2026-12-01 23:30:00');
        try {
            $filter($this->schedule()->call(#[Task('filtered')] static fn () => null));
            self::assertSame(0, $this->runTask('filtered', $output));
            self::assertStringContainsString("runwisp: skipped: $why\n", $output);
        } finally {
            Carbon::setTestNow();
        }
    }

    public function testASkipPointsAtTheClosureThatSaidNo(): void
    {
        $this->laravel()->setBasePath(dirname(__DIR__, 3));
        $this->schedule()->call(#[Task('filtered')] static fn () => null)->skip(static fn () => true);
        $line = __LINE__ - 1;

        self::assertSame(0, $this->runTask('filtered', $output));
        self::assertStringContainsString("runwisp: skipped: the skip() at tests/Unit/Laravel/LaravelTest.php:$line returned true\n", $output);
    }

    public function testFiltersRunOnceInLaravelsOrderAndStopAtTheFirstNo(): void
    {
        $calls = [];
        $this->schedule()->call(#[Task('filtered')] static fn () => null)
            ->when(static function () use (&$calls): bool {
                $calls[] = 'first';

                return true;
            })
            ->when(static function () use (&$calls): bool {
                $calls[] = 'second';

                return false;
            })
            ->skip(static function () use (&$calls): bool {
                $calls[] = 'reject';

                return true;
            });

        self::assertSame(0, $this->runTask('filtered', $output));
        self::assertSame(['first', 'second'], $calls);
        self::assertMatchesRegularExpression('/runwisp: skipped: the when\(\) at .+:\d+ returned false/', $output);
    }

    public function testAnEventWhoseFiltersPassRuns(): void
    {
        Carbon::setTestNow('2026-12-01 10:00:00');
        try {
            $this->schedule()->call(#[Task('open')] static function (): void {
                echo "ran\n";
            })->between('09:00', '17:00')->when(true)->skip(false);
            self::assertSame(0, $this->runTask('open', $output));
            self::assertStringContainsString('ran', $output);
        } finally {
            Carbon::setTestNow();
        }
    }

    public function testASkippedRunTellsTheWorker(): void
    {
        $file = sys_get_temp_dir() . '/rwp-skip-' . bin2hex(random_bytes(4));
        putenv(Run::ENV . '=' . Run::payload('01RUN', 'filtered', [], [], null, $file));
        try {
            $this->schedule()->call(#[Task('filtered')] static fn () => null)->when(false);
            self::assertSame(0, $this->runTask('filtered', $output));
            self::assertFileExists($file);
        } finally {
            putenv(Run::ENV);
            @unlink($file);
        }
    }

    public function testAnEventThatRanLeavesNoSkipFile(): void
    {
        $file = sys_get_temp_dir() . '/rwp-skip-' . bin2hex(random_bytes(4));
        putenv(Run::ENV . '=' . Run::payload('01RUN', 'ok', [], [], null, $file));
        try {
            $this->schedule()->call(#[Task('ok')] static fn () => null);
            self::assertSame(0, $this->runTask('ok', $output));
            self::assertFileDoesNotExist($file);
        } finally {
            putenv(Run::ENV);
        }
    }

    public function testConfigReadsTheEnvSoConfigCacheKeepsIt(): void
    {
        self::assertNull(config('runwisp.port'));
        putenv('RUNWISP_PORT=9555');
        try {
            $this->refreshApplication();
            self::assertSame('9555', config('runwisp.port'));
        } finally {
            putenv('RUNWISP_PORT');
        }
    }

    public function testConfigCacheKeepsTheLoginOff(): void
    {
        self::assertNull(config('runwisp.auth'));
        putenv('RUNWISP_AUTH=off');
        try {
            $this->refreshApplication();
            self::assertFalse(config('runwisp.auth'));
        } finally {
            putenv('RUNWISP_AUTH');
        }
    }

    public function testUnknownTaskFails(): void
    {
        self::assertSame(1, $this->runTask('nope', $output));
    }

    /**
     * Runs `runwisp:run name` and returns its exit code; passthru and echo go through PHP's output.
     *
     * @param-out string $output
     */
    private function runTask(string $name, ?string &$output): int
    {
        ob_start();
        try {
            $code = Artisan::call('runwisp:run', ['name' => $name]);
        } finally {
            $output = ob_get_clean() . Artisan::output();
        }

        return $code;
    }
}

#[Task('reports', timeout: '10m')]
final class SendReports extends Command
{
    protected $signature = 'reports:send';
    protected $description = 'Send the daily reports';

    public function handle(): void
    {
    }
}

#[Task(retry_attempts: 1)]
final class PruneUsers
{
    public function handle(): void
    {
    }
}

final class Reports
{
    public function weekly(): void
    {
    }
}

final class Closed
{
    public function __invoke(): bool
    {
        return false;
    }
}
