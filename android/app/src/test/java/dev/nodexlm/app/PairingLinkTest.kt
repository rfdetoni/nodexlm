package dev.nodexlm.app

import org.junit.Assert.assertEquals
import org.junit.Test

class PairingLinkTest {
    private val invitation = "v2." + "A".repeat(43) + "." + "a".repeat(64)

    @Test fun parsesLocalEndpoint() {
        assertEquals("https://192.168.1.5:8443" to invitation,
            parsePairingLink("nodexlm://pair?host=https%3A%2F%2F192.168.1.5%3A8443&code=$invitation"))
    }
    @Test(expected=IllegalArgumentException::class)
    fun rejectsPlainHttp() {
        parsePairingLink("nodexlm://pair?host=http%3A%2F%2F192.168.1.5&code=$invitation")
    }
    @Test(expected=IllegalArgumentException::class)
    fun rejectsDuplicateFields() {
        parsePairingLink("nodexlm://pair?code=$invitation&code=$invitation")
    }
}
