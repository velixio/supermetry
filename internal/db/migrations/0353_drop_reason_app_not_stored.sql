-- Widens the list of 0350, so every stored row already satisfies it. 0350 has to be in the
-- same release or an earlier one: applied after this file, it would take app_not_stored
-- out of the list again.
ALTER TABLE site_drop_daily DROP CONSTRAINT site_drop_daily_reason_check;
ALTER TABLE site_drop_daily ADD CONSTRAINT site_drop_daily_reason_check CHECK (reason IN (
    'bot_user_agent', 'bot_headless', 'bot_spam_referrer',
    'rate_limited_ip', 'rate_limited_site', 'rate_limited_global',
    'privacy_signal', 'dimension_overflow', 'host_not_allowed', 'clock_skew',
    'too_old', 'app_invalid', 'app_duplicate', 'app_rate_limited',
    'app_filtered', 'app_key_refused', 'app_origin_refused', 'app_rate_limited_ip',
    'app_checkin_invalid', 'app_checkin_no_schedule',
    'app_request_busy', 'app_request_too_large',
    'app_details_skipped', 'app_minidump_unreadable', 'app_minidump_event_lost',
    'app_spans_rate_limited', 'app_not_stored'
));
