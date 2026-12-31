package dev.nexus.localclient

import kotlinx.coroutines.*
import org.junit.Assert.*
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** A stopped node test must release the engine at once, whatever its native call is doing. */
class DetachedTest {
    private class Conn { val closed = CountDownLatch(1) }

    /** Opens only when [open] is released, then waits for an answer that never comes, like a request behind a new VPN. */
    private fun hang(open: CountDownLatch, conn: Conn): ((Conn) -> Unit) -> String = { opened ->
        open.await(10, TimeUnit.SECONDS)
        opened(conn)
        conn.closed.await(10, TimeUnit.SECONDS)
        "closed"
    }

    @Test(timeout = 8000) fun cancelWhileOpeningReturnsAndClosesTheLateConnection() = runBlocking {
        val open = CountDownLatch(1)
        val conn = Conn()
        val job = launch(Dispatchers.Default) { detached<Conn, String>(60_000, { it.closed.countDown() }, hang(open, conn)) }
        delay(100)
        withTimeout(1000) { job.cancelAndJoin() }
        assertEquals(1, conn.closed.count)
        open.countDown()
        assertTrue(conn.closed.await(1, TimeUnit.SECONDS))
    }

    @Test(timeout = 8000) fun cancelAfterOpeningClosesTheConnection() = runBlocking {
        val conn = Conn()
        val job = launch(Dispatchers.Default) { detached<Conn, String>(60_000, { it.closed.countDown() }, hang(CountDownLatch(0), conn)) }
        delay(200)
        withTimeout(1000) { job.cancelAndJoin() }
        assertTrue(conn.closed.await(1, TimeUnit.SECONDS))
    }

    @Test(timeout = 8000) fun timeoutIsNullAndResultsPassThrough() = runBlocking {
        val conn = Conn()
        assertNull(detached<Conn, String>(100, { it.closed.countDown() }, hang(CountDownLatch(0), conn)))
        assertTrue(conn.closed.await(1, TimeUnit.SECONDS))
        assertEquals("ok", detached<Conn, String>(1000, {}) { "ok" }?.getOrThrow())
        assertTrue(detached<Conn, String>(1000, {}) { error("bad") }!!.isFailure)
    }

    @Test fun onlyTheFirstRetryableFailureIsQuiet() {
        for (code in listOf(4, 6)) { assertTrue(V2Connection.quiet(code, 1)); assertFalse(V2Connection.quiet(code, 2)) }
        for (code in listOf(1, 2, 3, 5, 7)) assertFalse(V2Connection.quiet(code, 1))
    }
}
