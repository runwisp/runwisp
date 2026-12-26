<?php

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

declare(strict_types=1);

namespace RunWisp\Tests\E2E;

use PHPUnit\Framework\TestCase;
use RunWisp\Daemon;
use RunWisp\Settings;
use Symfony\Component\Process\Process;

/**
 * A worker without ext-pcntl, as in the php:cli images: Ctrl-C ends it at once,
 * and the run it started goes on with the worker's socket still open.
 */
final class KilledWorkerTest extends TestCase
{
    private string $data;
    private string $port;
    private Daemon $daemon;
    /** @var list<Process> */
    private array $workers = [];

    protected function setUp(): void
    {
        $this->data = sys_get_temp_dir() . '/rwp-kill-' . bin2hex(random_bytes(4));
        $server = stream_socket_server('tcp://127.0.0.1:0');
        self::assertNotFalse($server);
        $this->port = substr((string) strrchr((string) stream_socket_get_name($server, false), ':'), 1);
        fclose($server);
        $this->daemon = new Daemon(Settings::resolve(['data' => $this->data, 'binary' => 'runwisp', 'app' => 'e2e']));
    }

    protected function tearDown(): void
    {
        foreach ($this->workers as $worker) {
            $worker->stop(0);
        }
        $this->daemon->stop();
        exec('rm -rf ' . escapeshellarg($this->data));
    }

    public function testRunWispSeesTheWorkerIsGoneWhileItsRunGoesOn(): void
    {
        $worker = $this->work();
        $this->waitFor(fn (): bool => $this->daemon->healthy(), 'the daemon to start');
        self::assertSame(201, $this->daemon->call('POST', '/api/tasks/outlast/run')['status']);
        $this->waitFor(fn (): bool => $this->daemon->call('GET', "/api/runs/{$this->runs('outlast')[0]['id']}/log/raw")['body'] === "started\n", 'the run to start');

        $worker->signal(2);
        $this->waitFor(fn (): bool => !$worker->isRunning(), 'the worker to exit');
        self::assertStringContainsString("ext-pcntl is not installed, so stopping this worker can't wait for running tasks", $worker->getErrorOutput());

        // Well before the run's process ends on its own.
        $this->waitFor(fn (): bool => $this->runs('outlast')[0]['status'] === 'ended', 'the run to end');
        self::assertSame('crashed', $this->runs('outlast')[0]['endReason']);

        // A worker started now runs the schedule, rather than standing by.
        $newest = $this->runs('tick')[0]['id'];
        $this->work();
        $this->waitFor(function () use ($newest): bool {
            foreach ($this->runs('tick') as $run) {
                if ($run['id'] > $newest && ($run['endReason'] ?? null) === 'succeeded') {
                    return true;
                }
            }

            return false;
        }, 'the new worker to run the schedule');
        self::assertNotContains('failed', array_column([...$this->runs('tick'), ...$this->runs('outlast')], 'endReason'));
    }

    private function work(): Process
    {
        $worker = new Process([PHP_BINARY, '-d', 'disable_functions=pcntl_signal', __DIR__ . '/fixtures/killed.php'], null, [
            'RUNWISP_DATA' => $this->data,
            'RUNWISP_PORT' => $this->port,
            'RUNWISP_PHP_TEST_BINARY' => getenv('RUNWISP_PHP_TEST_BINARY') ?: 'runwisp',
        ]);
        $worker->start();

        return $this->workers[] = $worker;
    }

    /** @return list<array<string, mixed>> newest first */
    private function runs(string $task): array
    {
        $body = $this->daemon->call('GET', "/api/runs?limit=200&taskName=$task")['body'];

        return is_array($body) ? $body['items'] : [];
    }

    private function waitFor(callable $done, string $what): void
    {
        for ($deadline = microtime(true) + 15; microtime(true) < $deadline; usleep(100_000)) {
            if ($done()) {
                return;
            }
        }
        self::fail("timed out waiting for $what\nworker stderr:\n" . $this->workers[0]->getErrorOutput());
    }
}
