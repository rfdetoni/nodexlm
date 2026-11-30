// SPDX-License-Identifier: AGPL-3.0-only
package dev.nodexlm.app

import org.junit.Assert.assertEquals
import org.junit.Test

class GuestResourceBudgetTest {
    private val mib = 1024L * 1024L

    @Test fun autoKeepsPlatformHeadroom() {
        assertEquals(512 * mib, GuestResourceBudget.reserveBytes(0, 4096 * mib, 128 * mib))
        assertEquals(956 * mib, GuestResourceBudget.reserveBytes(0, 4096 * mib, 700 * mib))
        assertEquals(1024 * mib, GuestResourceBudget.reserveBytes(0, 16384 * mib, 128 * mib))
    }

    @Test fun explicitReserveAndSystemFloorArePreserved() {
        assertEquals(2048 * mib, GuestResourceBudget.reserveBytes(2048, 8192 * mib, 128 * mib))
        assertEquals(1256 * mib, GuestResourceBudget.reserveBytes(512, 8192 * mib, 1000 * mib))
        assertEquals(512 * mib, GuestResourceBudget.reserveBytes(-1, 4096 * mib, 0))
    }
}
