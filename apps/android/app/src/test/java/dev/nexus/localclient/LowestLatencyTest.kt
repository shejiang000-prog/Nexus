package dev.nexus.localclient

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class LowestLatencyTest {
    private fun pick(vararg results: Pair<String, ProbeResult?>) = results.toMap().let { map -> lowestLatency(map.keys.toList()) { map[it] } }

    @Test fun picksTheLowestThatWorked() {
        assertEquals("hk", pick("us" to ProbeResult(180, "", ""), "hk" to ProbeResult(35, "", ""), "sg" to ProbeResult(70, "", "")))
        assertEquals("a", pick("a" to ProbeResult(40, "", ""), "b" to ProbeResult(40, "", "")))
    }

    @Test fun ignoresFailedAndUntestedNodes() {
        assertEquals("us", pick("dead" to ProbeResult(-1, "超时", ""), "odd" to ProbeResult(5, "节点拒绝", ""), "none" to null, "us" to ProbeResult(180, "", "")))
        assertNull(pick("dead" to ProbeResult(-1, "超时", ""), "none" to null))
        assertNull(pick())
    }
}
