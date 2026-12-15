package dev.nexus.localclient

import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class NodeRecommendationTest {
    @Test fun reliabilityCanBreakACloseRace() {
        fun cost(ms: Long, quality: Long) = requireNotNull(recommendationCost(ProbeResult(ms,"","",100),quality,101))
        assertTrue(cost(80,950) < cost(55,500))
        assertTrue(cost(55,500) < cost(310,950))
    }

    @Test fun expiredOrInvalidProbesDoNotCompete() {
        val probe = ProbeResult(20,"","",100)
        assertNull(recommendationCost(probe,900,86_400_100))
        assertNull(recommendationCost(probe,900,99))
        assertNull(recommendationCost(probe.copy(reason="timeout"),900,101))
        assertNull(recommendationCost(probe.copy(ms=-1),900,101))
    }
}
