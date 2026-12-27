package com.supermetry

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.util.concurrent.CountDownLatch
import java.util.concurrent.ExecutorService
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

class QueueDeliveryTest {
    private val config = SupermetryConfig("site_123", "https://stats.example.com", "https://app.example.com")

    @get:Rule val tmp = TemporaryFolder()

    @Test fun callbacksCanReadTheQueue() {
        lateinit var client: SupermetryClient
        val counts = ArrayList<Int>()
        client = SupermetryClient(
            config.copy(retryBaseDelayMs = 60_000, onError = { counts.add(client.queuedCount()) }),
            transport = Transport { _, _, _ -> TransportResult(503) },
        )
        try {
            client.track("Offline")
            val done = CountDownLatch(1)
            client.flush {
                counts.add(client.queuedCount())
                done.countDown()
            }
            assertTrue(done.await(2, TimeUnit.SECONDS))
            assertTrue(counts.size >= 2)
            assertTrue(counts.all { it == 1 })
        } finally {
            client.shutdown()
        }
    }

    @Test fun replacementRestoresOptInAndResetFromFlushCallback() {
        val file = tmp.newFile()
        val store = InMemoryKeyValueStore()
        store.putString("supermetry.site_123.profileId", "previous")
        val sent = ArrayList<String>()
        val transport = Transport { _, body, _ ->
            sent.add(body)
            TransportResult(202)
        }
        val old = SupermetryClient(config, store, FileQueueStore(file), transport)
        val configured = CountDownLatch(1)
        var replacement: SupermetryClient? = null
        try {
            old.optOut()
            old.flush {
                old.optIn()
                old.reset()
                old.track("Visible")
                old.shutdown()
                replacement = SupermetryClient(config, store, FileQueueStore(file), transport)
                configured.countDown()
            }
            assertTrue(configured.await(2, TimeUnit.SECONDS))
            val client = checkNotNull(replacement)
            assertTrue(client.flushBlocking(2000))
            assertFalse(client.isOptedOut)
            assertNull(client.profileId)
            assertTrue(sent.single().contains("Visible"))
        } finally {
            old.shutdown()
            replacement?.shutdown()
        }
    }

    @Test fun replacementLoadsAfterQueuedWritesAndIgnoresLateSuccess() {
        val file = tmp.newFile()
        val started = CountDownLatch(1)
        val releaseUpload = CountDownLatch(1)
        val paused = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val oldSent = AtomicInteger()
        val old = SupermetryClient(config.copy(onError = {
            paused.countDown()
            resume.await()
        }), queueStore = FileQueueStore(file), transport = Transport { _, _, _ ->
            oldSent.incrementAndGet()
            started.countDown()
            releaseUpload.await()
            TransportResult(202)
        })
        val sent = ArrayList<String>()
        val loaded = CountDownLatch(1)
        val releaseNew = CountDownLatch(1)
        var replacement: SupermetryClient? = null
        try {
            old.track("First")
            assertTrue(started.await(2, TimeUnit.SECONDS))
            old.track("")
            assertTrue(paused.await(2, TimeUnit.SECONDS))
            old.track("Second")
            old.shutdown()
            replacement = SupermetryClient(config, queueStore = FileQueueStore(file), transport = Transport { _, body, _ ->
                sent.add(body)
                loaded.countDown()
                releaseNew.await()
                TransportResult(202)
            })
            replacement.track("Third")
            assertFalse(loaded.await(200, TimeUnit.MILLISECONDS))
            resume.countDown()
            assertTrue(loaded.await(2, TimeUnit.SECONDS))
            assertEquals(3, replacement.queuedCount())
            val saved = FileQueueStore(file).load()
            assertEquals(3, saved.size)
            releaseUpload.countDown()
            assertTrue(old.uploaderForTest().awaitTermination(2, TimeUnit.SECONDS))
            assertEquals(1, oldSent.get())
            assertEquals(saved, FileQueueStore(file).load())
            releaseNew.countDown()
            assertTrue(replacement.flushBlocking(2000))
            assertEquals(saved.map { it.body }, sent)
        } finally {
            resume.countDown()
            releaseUpload.countDown()
            releaseNew.countDown()
            old.shutdown()
            replacement?.shutdown()
        }
    }

    @Test fun shutdownSavesAcceptedEventsWithoutStartingAnotherUpload() {
        val paused = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val store = InMemoryQueueStore()
        val sends = AtomicInteger()
        val client = SupermetryClient(config.copy(onError = {
            paused.countDown()
            resume.await()
        }), queueStore = store, transport = Transport { _, _, _ ->
            sends.incrementAndGet()
            TransportResult(202)
        })
        try {
            client.track("")
            assertTrue(paused.await(2, TimeUnit.SECONDS))
            client.track("Pending")
            val calls = AtomicInteger()
            client.flush { calls.incrementAndGet() }
            client.shutdown()
            resume.countDown()
            assertTrue(client.uploaderForTest().awaitTermination(2, TimeUnit.SECONDS))
            assertEquals(1, calls.get())
            assertEquals(0, sends.get())
            assertTrue(store.load().single().body.contains("Pending"))
        } finally {
            resume.countDown()
            client.shutdown()
        }
    }

    private fun SupermetryClient.uploaderForTest(): ExecutorService =
        SupermetryClient::class.java.getDeclaredField("uploader").apply { isAccessible = true }.get(this) as ExecutorService

    @Test fun rejectedUploadCompletesFlushExactlyOnce() {
        val retrying = CountDownLatch(1)
        val client = SupermetryClient(
            config.copy(retryBaseDelayMs = 60_000, onError = { retrying.countDown() }),
            transport = Transport { _, _, _ -> TransportResult(503) },
        )
        val calls = AtomicInteger()
        val done = CountDownLatch(1)
        try {
            client.track("First")
            assertTrue(retrying.await(2, TimeUnit.SECONDS))
            assertEquals(1, client.queuedCount())
            // Force the rejection that occurs if shutdown wins the race with drain.
            client.uploaderForTest().shutdown()
            client.flush {
                calls.incrementAndGet()
                done.countDown()
            }
            assertTrue(done.await(2, TimeUnit.SECONDS))
            assertEquals(1, client.queuedCount())
            assertTrue(client.flushBlocking(2000))
            assertEquals(1, calls.get())
        } finally {
            client.shutdown()
        }
    }

    @Test fun usesCallTimesAndPersistsInOrderDuringUpload() {
        val now = AtomicLong(86_395_000)
        val started = CountDownLatch(1)
        val release = CountDownLatch(1)
        val resumeQueue = CountDownLatch(1)
        val store = InMemoryQueueStore()
        val queue = object : QueueStore by store {
            override fun load(): List<QueuedEvent> {
                resumeQueue.await()
                return store.load()
            }
        }
        val sent = ArrayList<String>()
        val client = SupermetryClient(config, queueStore = queue, clock = now::get, transport = Transport { _, body, _ ->
            sent.add(body)
            started.countDown()
            release.await()
            TransportResult(202)
        })
        try {
            client.screen("Checkout")
            now.set(86_396_000)
            client.identify("buyer")
            now.set(86_398_000)
            client.track("Purchase", revenue = Revenue(25.0))
            now.set(86_403_000)
            resumeQueue.countDown()
            assertTrue(started.await(2, TimeUnit.SECONDS))
            client.track("Thanks")
            assertEquals(4, client.queuedCount())
            val saved = store.load()
            assertEquals(listOf(86_395_000L, 86_396_000L, 86_398_000L, 86_403_000L), saved.map { it.ts })
            saved.forEach { assertTrue(it.body.contains("\"ts\":${it.ts}")) }
            release.countDown()
            assertTrue(client.flushBlocking())
            assertEquals(saved.map { it.body }, sent)
            assertTrue(store.load().isEmpty())
        } finally {
            resumeQueue.countDown()
            release.countDown()
            client.shutdown()
        }
    }

    @Test fun flushRetriesTheBlockedHeadBeforeSendingLaterEvents() {
        val started = CountDownLatch(1)
        val release = CountDownLatch(1)
        val sent = ArrayList<String>()
        val client = SupermetryClient(config.copy(retryBaseDelayMs = 60_000), transport = Transport { _, body, _ ->
            sent.add(body)
            started.countDown()
            release.await()
            TransportResult(if (sent.size <= 2) 503 else 202)
        })
        try {
            client.track("First")
            assertTrue(started.await(2, TimeUnit.SECONDS))
            client.track("Second")
            val flushed = CountDownLatch(1)
            client.flush { flushed.countDown() }
            assertEquals(2, client.queuedCount())
            assertEquals(1L, flushed.count)
            release.countDown()
            assertTrue(flushed.await(2, TimeUnit.SECONDS))
            assertEquals(2, sent.size)
            assertEquals(2, client.queuedCount())
            assertTrue(client.flushBlocking())
            assertEquals(4, sent.size)
            assertEquals(sent[0], sent[1])
            assertEquals(sent[0], sent[2])
            assertTrue(sent.last().contains("Second"))
        } finally {
            release.countDown()
            client.shutdown()
        }
    }

    @Test fun evictedUploadCannotRemoveItsSuccessor() {
        val started = CountDownLatch(1)
        val release = CountDownLatch(1)
        val store = InMemoryQueueStore()
        val sent = ArrayList<String>()
        val client = SupermetryClient(config.copy(maxQueueSize = 1), queueStore = store, transport = Transport { _, body, _ ->
            sent.add(body)
            started.countDown()
            release.await()
            TransportResult(202)
        })
        try {
            client.track("First")
            assertTrue(started.await(2, TimeUnit.SECONDS))
            client.track("Second")
            assertEquals(1, client.queuedCount())
            val saved = store.load().single()
            assertTrue(saved.body.contains("Second"))
            release.countDown()
            assertTrue(client.flushBlocking())
            assertEquals(2, sent.size)
            assertEquals(saved.body, sent.last())
        } finally {
            release.countDown()
            client.shutdown()
        }
    }
}
