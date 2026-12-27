package com.supermetry

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong

class QueueDeliveryTest {
    private val config = SupermetryConfig("site_123", "https://stats.example.com", "https://app.example.com")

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
