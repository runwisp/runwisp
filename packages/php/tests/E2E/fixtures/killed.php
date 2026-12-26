<?php

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

// The app KilledWorkerTest drives: data dir, port and binary come from the env.

declare(strict_types=1);

require __DIR__ . '/../../../vendor/autoload.php';

use RunWisp\RunWisp;

$runwisp = new RunWisp([
    'auth' => false,
    'binary' => (string) getenv('RUNWISP_PHP_TEST_BINARY') ?: 'runwisp',
]);

$runwisp->task('tick', ['cron' => '* * * * * *'], function (): void {
    echo "tick\n";
});
$runwisp->task('outlast', [], function (): void {
    echo "started\n";
    // Longer than KilledWorkerTest needs to see that the run already ended.
    sleep(30);
});

exit($runwisp->main());
