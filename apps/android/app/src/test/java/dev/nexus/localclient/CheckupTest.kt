package dev.nexus.localclient

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class CheckupTest {
    @Test fun clockSkewUsesTheMiddleOfTheRoundTrip() {
        val headers = "HTTP/1.1 200 OK\r\nServer: test\r\nDate: Wed, 02 Dec 2026 00:00:00 GMT"
        val server = 1796169600L
        assertEquals(100L, Checkup.skew(headers, (server + 99) * 1000, (server + 101) * 1000))
        assertEquals(-5L, Checkup.skew(headers, (server - 5) * 1000, (server - 5) * 1000))
        assertNull(Checkup.skew("HTTP/1.1 200 OK", 0, 0))
        assertNull(Checkup.skew("Date: yesterday", 0, 0))
    }

    @Test fun linesSayWhereTheConnectionStops() {
        fun states(r: CheckupResult, connected: Boolean = false, usage: Usage? = null) =
            Checkup.lines(r, "US 1", false, usage, connected, now = 1000).map { it.title to it.state }

        val healthy = CheckupResult(network = true, skew = 2, reach = true, handshake = true, latency = 120)
        assertEquals(listOf("本机网络" to Check.OK, "系统时间" to Check.OK, "节点 · US 1" to Check.OK), states(healthy))

        val slowClock = Checkup.lines(healthy.copy(skew = -100), "US 1", false, null, false)
        assertEquals(Check.FAIL, slowClock[1].state)
        assertTrue(slowClock[1].detail.contains("慢了 100 秒"))
        assertEquals(Check.WARN, Checkup.lines(healthy.copy(skew = 45), "US 1", false, null, false)[1].state)

        val udp = Checkup.lines(CheckupResult(network = true, quic = true, handshake = false, udpBlocked = true), "US 1", false, null, false)
        assertTrue(udp.last().detail.contains("封了 UDP"))
        val dns = Checkup.lines(CheckupResult(network = true, dns = false), "US 1", false, null, false)
        assertTrue(dns.last().detail.contains("解析不了"))

        val expired = Usage(null, null, 5, 999)
        assertEquals("订阅" to Check.FAIL, states(healthy, usage = expired)[2])
        assertEquals("订阅" to Check.FAIL, states(healthy, usage = Usage(null, null, 0, null))[2])

        val connected = states(CheckupResult(network = true, skew = 0, through = false), connected = true)
        assertEquals(listOf("本机网络" to Check.OK, "系统时间" to Check.OK, "通过 Nexus 打开网页" to Check.FAIL), connected)

        val vpn = Checkup.lines(CheckupResult(network = true, otherVpn = true), "US 1", false, null, false)
        assertEquals(Check.WARN, vpn.last().state)
        assertTrue(vpn.last().detail.contains("另一个 VPN"))

        val unsupported = Checkup.lines(CheckupResult(network = true, unsupported = "ECH 暂不支持"), "US 1", false, null, false)
        assertTrue(unsupported.last().detail.contains("用不了这个节点（ECH 暂不支持）"))

        val report = Checkup.report(Checkup.lines(CheckupResult(), null, false, null, false))
        assertTrue(report.startsWith("【一键体检】\n✗ 本机网络："))
        assertTrue(report.contains("! 节点：还没选节点"))
    }
}
