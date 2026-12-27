# frozen_string_literal: true

require_relative "test_helper"

class TestShutdown < Minitest::Test
  def test_shutdown_does_not_spend_the_timeout_twice
    client = Supermetry::Client.new(site: "site_1", host: "https://example.test")
    worker = Object.new
    waits = []
    worker.define_singleton_method(:alive?) { false }
    worker.define_singleton_method(:join) { |seconds| waits << seconds }
    client.instance_variable_set(:@worker, worker)

    now = 0
    client.define_singleton_method(:monotonic) { now }
    client.define_singleton_method(:flush) do |seconds|
      now += seconds
      false
    end

    refute client.shutdown(1)
    assert_equal [0], waits
  end
end
