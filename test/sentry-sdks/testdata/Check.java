import io.sentry.*;
import io.sentry.protocol.User;

public class Check {
    static void report() {
        try {
            throw new IllegalStateException("probe failure", new Exception("probe cause"));
        } catch (IllegalStateException error) {
            Sentry.captureException(error);
        }
    }

    public static void main(String[] args) throws InterruptedException {
        Sentry.init(options -> {
            options.setDsn(System.getenv("SENTRY_DSN"));
            options.setRelease(System.getenv("SENTRY_RELEASE"));
            options.setEnvironment(System.getenv("SENTRY_ENVIRONMENT"));
            options.setTracesSampleRate(1.0);
            options.getLogs().setEnabled(true);
            options.setEnableAutoSessionTracking(false);
        });
        Sentry.startSession();
        User user = new User();
        user.setId("probe-user");
        user.setEmail("probe@example.test");
        user.setUsername("probe-name");
        Sentry.setUser(user);
        Sentry.setTag("probe", "green");
        Sentry.setExtra("marker", "probe-extra");
        Sentry.addBreadcrumb("probe crumb probe@example.test");
        report();
        Sentry.captureMessage("probe message", SentryLevel.INFO);

        ITransaction transaction = Sentry.startTransaction("probe transaction", "task");
        ISpan child = transaction.startChild("probe.child", "work");
        Thread.sleep(20);
        child.finish();
        transaction.finish();
        Sentry.logger().info("probe log");

        String slug = System.getenv("MONITOR");
        CheckIn start = new CheckIn(slug, CheckInStatus.IN_PROGRESS);
        start.setMonitorConfig(new MonitorConfig(MonitorSchedule.crontab("0 2 * * *")));
        Sentry.captureCheckIn(start);
        Sentry.captureCheckIn(new CheckIn(start.getCheckInId(), slug, CheckInStatus.OK));
        Sentry.endSession();
        long before = System.nanoTime();
        Sentry.flush(15000);
        Sentry.close();
        if (System.nanoTime() - before >= 15000000000L) System.exit(1);
    }
}
