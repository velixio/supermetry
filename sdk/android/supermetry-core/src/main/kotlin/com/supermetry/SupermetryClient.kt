package com.supermetry

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit

// Keep the last writes and the next load in order, including when init runs in a callback.
private class QueueWorker private constructor(private val file: File?) {
    companion object {
        private val workers = mutableMapOf<File, QueueWorker>()

        @Synchronized fun acquire(store: QueueStore): QueueWorker {
            val file = (store as? FileQueueStore)?.file?.absoluteFile ?: return QueueWorker(null)
            return workers.getOrPut(file) { QueueWorker(file) }.also { it.clients++ }
        }
    }

    private var clients = 0
    @Volatile var thread: Thread? = null
        private set
    val executor = Executors.newSingleThreadScheduledExecutor { runnable ->
        Thread(runnable, "supermetry").apply {
            isDaemon = true
            thread = this
        }
    }

    fun release() = synchronized(Companion) {
        if (file != null) {
            if (--clients > 0) return
            workers.remove(file)
        }
        executor.shutdown()
    }
}

/**
 * Platform-independent Supermetry client: builds and validates events, persists them through a
 * [QueueStore], and delivers them one at a time on a single background thread.
 *
 * Network errors, 408, 429 and 5xx keep the event (same `id`/`ts`) and retry with exponential
 * backoff; other 4xx drop it. Tracking returns immediately.
 *
 * Android apps use the [Supermetry] facade instead of constructing this directly.
 */
class SupermetryClient @JvmOverloads constructor(
    val config: SupermetryConfig,
    private val keyValueStore: KeyValueStore = InMemoryKeyValueStore(),
    private val queueStore: QueueStore = InMemoryQueueStore(),
    private val transport: Transport = HttpUrlConnectionTransport(config.connectTimeoutMs, config.readTimeoutMs),
    /** Default User-Agent when [SupermetryConfig.userAgent] is not set. */
    defaultUserAgent: String = "Mozilla/5.0 (Linux) Supermetry-Android/$VERSION",
    /** Default screen width when [SupermetryConfig.screenWidth] is not set. */
    defaultScreenWidth: Int? = null,
    private val clock: () -> Long = { System.currentTimeMillis() },
) {
    companion object {
        const val VERSION = "0.1.0"
        const val EVENTS_PATH = "/api/public/v1/events"
        internal const val MAX_EVENT_AGE_MS = 24L * 60 * 60 * 1000
    }

    private val endpoint: String? = when {
        !config.endpoint.isNullOrEmpty() -> config.endpoint
        config.host.isNotEmpty() -> config.host.trimEnd('/') + EVENTS_PATH
        else -> null
    }
    private val userAgent: String = config.userAgent ?: defaultUserAgent
    private val screenWidth: Int? = (config.screenWidth ?: defaultScreenWidth)?.takeIf { it in 0..Validation.MAX_SCREEN_WIDTH }
    private val prefix = "supermetry.${config.site}."

    /** True when configured and not disabled. */
    val isEnabled: Boolean

    private val worker: QueueWorker?
    private val executor get() = worker?.executor
    @Volatile private var stopped = false

    private val uploader = Executors.newSingleThreadExecutor { runnable ->
        Thread(runnable, "supermetry-upload").apply { isDaemon = true }
    }

    // State below is only touched on the executor thread.
    private val pending = ArrayList<QueuedEvent>()
    private var sending = false
    private var flushAfterSend = false
    private val flushCallbacks = ArrayList<() -> Unit>()
    private var retryFuture: ScheduledFuture<*>? = null
    private var currentScreenUrl: String? = null

    @Volatile private var profileIdValue: String? = keyValueStore.getString(prefix + "profileId")
    @Volatile private var optedOutValue: Boolean = keyValueStore.getBoolean(prefix + "optOut")

    init {
        val problem = when {
            config.disabled -> null
            config.site.isEmpty() -> "site is required"
            endpoint == null || !Validation.validUrl(endpoint) -> "host must be an absolute http(s) URL"
            !Validation.validUrl(config.appUrl) -> "appUrl must be an absolute http(s) URL without credentials"
            else -> null
        }
        isEnabled = !config.disabled && problem == null
        if (problem != null) report(SupermetryError.InvalidConfiguration(problem))
        worker = if (isEnabled) QueueWorker.acquire(queueStore) else null
        submit {
            // A previous client may have queued identify or reset before shutdown.
            profileIdValue = keyValueStore.getString(prefix + "profileId")
            pending.addAll(queueStore.load())
            if (optedOutValue) {
                pending.clear()
                queueStore.save(pending)
            }
            drain()
        }
    }

    /** The identified profile ID, persisted across launches. */
    val profileId: String? get() = profileIdValue

    /** Whether tracking is opted out (persisted). */
    val isOptedOut: Boolean get() = optedOutValue

    /** Track a custom event, attributed to the last screen (or `appUrl`). */
    @JvmOverloads
    fun track(name: String, props: Map<String, Any?> = emptyMap(), revenue: Revenue? = null) {
        if (!isEnabled) return
        val ts = clock()
        submit { enqueue(ts, name, currentScreenUrl ?: config.appUrl, props, revenue, null) }
    }

    /** Track a screen view: a `pageview` with `url = appUrl + "/" + name`. */
    @JvmOverloads
    fun screen(name: String, props: Map<String, Any?> = emptyMap()) {
        if (!isEnabled) return
        val ts = clock()
        submit {
            val url = Validation.screenUrl(config.appUrl, name)
            currentScreenUrl = url
            enqueue(ts, "pageview", url, props, null, null)
        }
    }

    /**
     * Identify the user; the profile ID is persisted and attached to later events.
     * `identify(null)` is the same as [reset].
     */
    @JvmOverloads
    fun identify(profileId: String?, traits: Map<String, String> = emptyMap()) {
        if (profileId.isNullOrEmpty()) {
            reset()
            return
        }
        if (!isEnabled) return
        if (!Validation.validProfileId(profileId)) {
            report(SupermetryError.InvalidEvent("profile id must be 1-128 characters"))
            return
        }
        val ts = clock()
        submit {
            profileIdValue = profileId
            keyValueStore.putString(prefix + "profileId", profileId)
            enqueue(ts, "identify", currentScreenUrl ?: config.appUrl, emptyMap(), null, Validation.cleanTraits(traits))
        }
    }

    /** Forget the identified profile. */
    fun reset() {
        val clear = {
            profileIdValue = null
            keyValueStore.putString(prefix + "profileId", null)
        }
        if (executor == null) clear() else submit(clear)
    }

    /** Stop tracking and discard queued events (persisted). */
    fun optOut() {
        optedOutValue = true
        keyValueStore.putBoolean(prefix + "optOut", true)
        submit {
            pending.clear()
            retryFuture?.cancel(false)
            retryFuture = null
            queueStore.save(pending)
        }
    }

    /** Resume tracking after [optOut]. */
    fun optIn() {
        optedOutValue = false
        keyValueStore.putBoolean(prefix + "optOut", false)
    }

    /**
     * Send queued events now, ignoring retry backoff. [onComplete] runs on the worker thread once
     * the queue is empty, delivery stops or the client shuts down. Disabled and stopped
     * clients invoke the callback immediately on the calling thread.
     */
    @JvmOverloads
    fun flush(onComplete: (() -> Unit)? = null) {
        val accepted = submit {
            if (onComplete != null) flushCallbacks.add(onComplete)
            retryFuture?.cancel(false)
            retryFuture = null
            if (sending) flushAfterSend = true
            drain()
        }
        if (!accepted && onComplete != null) invokeCallback(onComplete)
    }

    /** Blocking [flush]; returns false on timeout. Avoid the main thread and SDK callbacks. */
    fun flushBlocking(timeoutMs: Long = 10_000): Boolean {
        val latch = CountDownLatch(1)
        flush { latch.countDown() }
        return latch.await(timeoutMs, TimeUnit.MILLISECONDS)
    }

    /** Number of events waiting for delivery. */
    fun queuedCount(): Int {
        val executor = executor ?: return 0
        if (Thread.currentThread() === worker?.thread) return pending.size
        return try {
            executor.submit<Int> { pending.size }.get(10, TimeUnit.SECONDS)
        } catch (_: Exception) {
            -1
        }
    }

    /** Stop the queue and upload threads. Queued events stay persisted for the next launch. */
    @Synchronized
    fun shutdown() {
        if (stopped) return
        stopped = true
        worker?.executor?.execute {
            retryFuture?.cancel(false)
            uploader.shutdown()
            completeFlush()
            worker.release()
        }
    }

    /** Build the JSON body for an event, or null (after reporting) when invalid. */
    internal fun buildBody(
        name: String,
        url: String,
        props: Map<String, Any?>,
        revenue: Revenue?,
        traits: Map<String, String>?,
        id: String = Validation.newEventId(),
        ts: Long = clock(),
    ): String? {
        if (!Validation.validName(name)) {
            report(SupermetryError.InvalidEvent("name must be 1-300 bytes"))
            return null
        }
        if (!Validation.validUrl(url)) {
            report(SupermetryError.InvalidEvent("url must be an absolute http(s) URL of at most 2000 bytes"))
            return null
        }
        val payload = LinkedHashMap<String, Any>()
        payload["v"] = 1
        payload["id"] = id
        payload["ts"] = ts
        payload["site"] = config.site
        payload["name"] = name
        payload["url"] = url
        screenWidth?.let { payload["screen_width"] = it }
        val cleanProps = Validation.cleanProps(props)
        if (cleanProps.isNotEmpty()) payload["props"] = cleanProps
        if (name != "pageview" && revenue != null) {
            val cleanRevenue = Validation.cleanRevenue(revenue)
            if (cleanRevenue == null) {
                report(SupermetryError.InvalidEvent("invalid revenue dropped"))
            } else {
                payload["revenue"] = cleanRevenue
            }
        }
        profileIdValue?.let { payload["profile_id"] = it }
        if (name == "identify" && !traits.isNullOrEmpty()) payload["traits"] = traits
        val body = Json.write(payload)
        if (Validation.utf8Length(body) > Validation.MAX_BODY_BYTES) {
            report(SupermetryError.InvalidEvent("event body exceeds 8 KB"))
            return null
        }
        return body
    }

    private fun enqueue(ts: Long, name: String, url: String, props: Map<String, Any?>, revenue: Revenue?, traits: Map<String, String>?) {
        if (optedOutValue) return
        val id = Validation.newEventId()
        val body = buildBody(name, url, props, revenue, traits, id, ts) ?: return
        pending.add(QueuedEvent(id, ts, body))
        while (pending.size > config.maxQueueSize.coerceAtLeast(1)) pending.removeAt(0)
        queueStore.save(pending)
        if (retryFuture == null) drain()
    }

    /** Deliver queued events in order. Runs on the executor thread. */
    private fun drain() {
        if (sending) return
        val endpoint = endpoint ?: return
        while (!stopped && !optedOutValue && pending.isNotEmpty()) {
            val event = pending[0]
            if (clock() - event.ts > MAX_EVENT_AGE_MS) {
                pending.removeAt(0)
                queueStore.save(pending)
                continue
            }
            uploader.execute {
                if (stopped) return@execute
                val result = try {
                    transport.send(endpoint, event.body, userAgent)
                } catch (e: Exception) {
                    TransportResult(null, null, e)
                }
                submit { delivered(event, result) }
            }
            sending = true
            return
        }
        completeFlush()
    }

    private fun delivered(event: QueuedEvent, result: TransportResult) {
        if (stopped) return
        sending = false
        val flushRequested = flushAfterSend
        flushAfterSend = false
        // Opt-out or queue overflow may have removed the event during the upload.
        if (pending.firstOrNull() === event) {
            val status = result.status
            when {
                result.error == null && status != null && status in 200..299 -> pending.removeAt(0)
                result.error == null && status != null && status in 400..499 && status != 408 && status != 429 -> {
                    pending.removeAt(0)
                    report(SupermetryError.Rejected(status))
                }
                else -> {
                    val attempts = event.attempts + 1
                    pending[0] = event.copy(attempts = attempts)
                    queueStore.save(pending)
                    report(SupermetryError.Retrying(status, result.error))
                    // A flush queued behind an automatic attempt bypasses its first backoff.
                    if (flushRequested) {
                        drain()
                    } else {
                        scheduleRetry(attempts, result.retryAfterSeconds)
                        completeFlush()
                    }
                    return
                }
            }
            queueStore.save(pending)
        }
        drain()
    }

    private fun completeFlush() {
        for (callback in flushCallbacks) invokeCallback(callback)
        flushCallbacks.clear()
    }

    private fun invokeCallback(callback: () -> Unit) {
        try {
            callback()
        } catch (_: Exception) {
            // One caller must not prevent other flushes from completing.
        }
    }

    private fun scheduleRetry(attempts: Int, retryAfterSeconds: Long?) {
        val executor = executor ?: return
        val exponent = (attempts - 1).coerceIn(0, 20)
        val backoff = (config.retryBaseDelayMs * (1L shl exponent)).coerceAtMost(config.maxRetryDelayMs)
        val delay = maxOf(backoff, (retryAfterSeconds ?: 0L) * 1000)
        retryFuture?.cancel(false)
        retryFuture = try {
            executor.schedule({
                retryFuture = null
                drain()
            }, delay, TimeUnit.MILLISECONDS)
        } catch (_: Exception) {
            null
        }
    }

    @Synchronized
    private fun submit(block: () -> Unit): Boolean {
        val executor = executor ?: return false
        if (stopped) return false
        return try {
            executor.execute {
                try {
                    block()
                } catch (e: Exception) {
                    if (!stopped) report(SupermetryError.InvalidEvent("internal error: $e"))
                    if (!sending) completeFlush()
                }
            }
            true
        } catch (_: Exception) {
            false
        }
    }

    private fun report(error: SupermetryError) {
        try {
            config.onError?.invoke(error)
        } catch (_: Exception) {
        }
    }
}
