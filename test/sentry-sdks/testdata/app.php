<?php
require __DIR__ . '/vendor/autoload.php';

use Sentry\Breadcrumb;
use Sentry\MonitorConfig;
use Sentry\MonitorSchedule;
use Sentry\Tracing\SpanContext;
use Sentry\Tracing\TransactionContext;

Sentry\init([
    'dsn' => getenv('SENTRY_DSN'),
    'release' => getenv('SENTRY_RELEASE'),
    'environment' => getenv('SENTRY_ENVIRONMENT'),
    'traces_sample_rate' => 1.0,
    'context_lines' => 0,
]);
Sentry\configureIsolationScope(function ($scope): void {
    $scope->setUser(['id' => 'probe-user', 'email' => 'probe@example.test', 'username' => 'probe-name']);
    $scope->setTag('probe', 'green');
    $scope->setExtra('marker', 'probe-extra');
});
Sentry\addBreadcrumb(new Breadcrumb(Breadcrumb::LEVEL_INFO, Breadcrumb::TYPE_DEFAULT, 'check', 'probe crumb probe@example.test'));

function report(): void {
    try {
        throw new RuntimeException('probe failure', 0, new Exception('probe cause'));
    } catch (RuntimeException $error) {
        Sentry\captureException($error);
    }
}
report();
Sentry\captureMessage('probe message', Sentry\Severity::info());

$context = new TransactionContext();
$context->setName('probe transaction');
$context->setOp('task');
$transaction = Sentry\startTransaction($context);
$span = new SpanContext();
$span->setOp('probe.child');
$child = $transaction->startChild($span);
usleep(20000);
$child->finish();
$transaction->finish();
Sentry\logger()->info('probe log');

$config = new MonitorConfig(MonitorSchedule::crontab('0 2 * * *'));
Sentry\withMonitor(getenv('MONITOR'), function () { usleep(20000); }, $config);
Sentry\flush();
