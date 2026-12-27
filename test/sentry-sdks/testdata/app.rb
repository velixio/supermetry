require "sentry-ruby"
require "timeout"

Sentry.init do |config|
  config.dsn = ENV.fetch("SENTRY_DSN")
  config.release = ENV.fetch("SENTRY_RELEASE")
  config.environment = ENV.fetch("SENTRY_ENVIRONMENT")
  config.traces_sample_rate = 1.0
  config.background_worker_threads = 0
  config.context_lines = 0
end

def report
  begin
    raise ArgumentError, "probe cause"
  rescue ArgumentError => cause
    raise RuntimeError, "probe failure", cause: cause
  end
rescue RuntimeError => error
  Sentry.capture_exception(error)
end

Sentry.set_user(id: "probe-user", email: "probe@example.test", username: "probe-name")
Sentry.set_tags(probe: "green")
Sentry.set_extras(marker: "probe-extra")
Sentry.add_breadcrumb(Sentry::Breadcrumb.new(category: "check", message: "probe crumb probe@example.test"))
report
Sentry.capture_message("probe message", level: :info)

transaction = Sentry.start_transaction(name: "probe transaction", op: "task")
child = transaction.start_child(op: "probe.child", description: "work")
sleep 0.02
child.finish
transaction.finish
Sentry.logger.info("probe log")

slug = ENV.fetch("MONITOR")
config = Sentry::Cron::MonitorConfig.from_crontab("0 2 * * *")
id = Sentry.capture_check_in(slug, :in_progress, monitor_config: config)
Sentry.capture_check_in(slug, :ok, check_in_id: id)
Timeout.timeout(15) { exit 1 if Sentry.close == false }
