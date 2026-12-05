package dev.nexus.localclient

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AppUpdateTest {
    @Test
    fun picksTheApkForThePhone() {
        assertEquals("Nexus-2.3.2-arm64.apk", AppUpdate.assetName("2.3.2", arrayOf("arm64-v8a", "armeabi-v7a")))
        assertEquals("Nexus-2.3.2-universal.apk", AppUpdate.assetName("2.3.2", arrayOf("x86_64", "arm64-v8a")))
        assertEquals("Nexus-2.3.2-universal.apk", AppUpdate.assetName("2.3.2", arrayOf()))
        assertEquals("$REPOSITORY/releases/download/v2.3.2/Nexus-2.3.2-universal.apk",
            AppUpdate.assetUrl(ReleaseInfo("v2.3.2", ""), arrayOf("x86_64")))
    }

    @Test
    fun downloadsOnlyFromGitHub() {
        assertTrue(AppUpdate.allowedHost("github.com"))
        assertTrue(AppUpdate.allowedHost("release-assets.githubusercontent.com"))
        assertTrue(AppUpdate.allowedHost("objects.githubusercontent.com"))
        assertFalse(AppUpdate.allowedHost("github.com.example.org"))
        assertFalse(AppUpdate.allowedHost("evilgithubusercontent.com"))
        assertFalse(AppUpdate.allowedHost("example.com"))
    }

    @Test
    fun readsTheMirroredFileName() {
        assertEquals("Nexus-2.3.2-universal.apk", AppUpdate.servedName("attachment; filename=Nexus-2.3.2-universal.apk"))
        assertEquals("Nexus-2.3.2-universal.apk", AppUpdate.servedName("attachment; filename=\"Nexus-2.3.2-universal.apk\"; size=1"))
        assertEquals(null, AppUpdate.servedName("attachment"))
        assertEquals(null, AppUpdate.servedName(null))
    }
}
