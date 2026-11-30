// SPDX-License-Identifier: AGPL-3.0-only
package dev.nodexlm.app

internal object GuestResourceBudget {
    private const val MIB = 1024L * 1024L

    // Android's low-memory threshold is not spare memory. Keep additional
    // headroom for driver allocations, application launches and LMKD.
    // Existing explicit reserves remain effective. Zero selects auto.
    fun reserveBytes(configuredMiB: Int, totalBytes: Long, thresholdBytes: Long): Long {
        val threshold = thresholdBytes.coerceIn(0, Long.MAX_VALUE - 256 * MIB)
        val systemFloor = maxOf(512 * MIB, threshold + 256 * MIB)
        val proportional = (totalBytes.coerceAtLeast(0) / 12).coerceIn(512 * MIB, 1024 * MIB)
        val chosen = if (configuredMiB == 0) proportional
            else configuredMiB.coerceIn(512, 65536).toLong() * MIB
        return maxOf(systemFloor, chosen)
    }
}
