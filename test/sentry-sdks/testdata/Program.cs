using Sentry;

using var client = SentrySdk.Init(options =>
{
    options.Dsn = Environment.GetEnvironmentVariable("SENTRY_DSN");
    options.Release = Environment.GetEnvironmentVariable("SENTRY_RELEASE");
    options.Environment = Environment.GetEnvironmentVariable("SENTRY_ENVIRONMENT");
    options.TracesSampleRate = 1;
    options.AutoSessionTracking = false;
});

SentrySdk.StartSession();
SentrySdk.ConfigureScope(scope =>
{
    scope.User = new SentryUser { Id = "probe-user", Email = "probe@example.test", Username = "probe-name" };
    scope.SetTag("probe", "green");
    scope.SetExtra("marker", "probe-extra");
});
SentrySdk.AddBreadcrumb("probe crumb probe@example.test");
try
{
    try { throw new ArgumentException("probe cause"); }
    catch (ArgumentException cause) { throw new InvalidOperationException("probe failure", cause); }
}
catch (InvalidOperationException error)
{
    SentrySdk.CaptureException(error);
}
SentrySdk.CaptureMessage("probe message", SentryLevel.Info);

var transaction = SentrySdk.StartTransaction("probe transaction", "task");
var child = transaction.StartChild("probe.child", "work");
await Task.Delay(20);
child.Finish();
transaction.Finish();
SentrySdk.Logger.LogInfo("probe log");

var slug = Environment.GetEnvironmentVariable("MONITOR")!;
var id = SentrySdk.CaptureCheckIn(slug, CheckInStatus.InProgress,
    configureMonitorOptions: options => options.Interval("0 2 * * *"));
SentrySdk.CaptureCheckIn(slug, CheckInStatus.Ok, id);
SentrySdk.EndSession();
await SentrySdk.FlushAsync(TimeSpan.FromSeconds(20)).WaitAsync(TimeSpan.FromSeconds(15));
