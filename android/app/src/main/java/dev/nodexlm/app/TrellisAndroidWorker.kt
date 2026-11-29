// SPDX-License-Identifier: AGPL-3.0-only
package dev.nodexlm.app

import android.content.Context
import android.os.Process
import java.io.File
import java.util.concurrent.TimeUnit

/** Separate, APK-signed native executables: never load fork symbols into stock JNI. */
internal class TrellisAndroidWorker(private val context: Context, private val socket: String) : AutoCloseable {
    companion object {
        const val SOURCE = "dc5521842f7991ceae73139f9d242d8f877e12d4"
        const val RELEASE = "trellis-rpc-candidate-v2"
        private const val WORKER = "libnodexlm_trellis_worker.so"
        private const val SELFTEST = "libnodexlm_trellis_selftest.so"

        fun available(context: Context): Boolean {
            if (!BuildConfig.TRELLIS_ANDROID_ENABLED) return false
            val dir = File(context.applicationInfo.nativeLibraryDir)
            return listOf(WORKER, SELFTEST).all { File(dir, it).let { f -> f.isFile && f.canExecute() } }
        }
    }

    @Volatile private var worker: java.lang.Process? = null
    @Volatile private var selftest: java.lang.Process? = null
    @Volatile private var closed = false

    private fun spawn(name: String, vararg arguments: String): java.lang.Process {
        val executable = File(context.applicationInfo.nativeLibraryDir, name)
        check(available(context)) { "Trellis CPU candidate is not packaged" }
        return ProcessBuilder(listOf(executable.absolutePath) + arguments)
            .redirectErrorStream(true)
            .redirectOutput(File("/dev/null"))
            .apply { environment()["NODEXLM_PARENT_PID"] = Process.myPid().toString() }
            .start()
    }

    @Synchronized
    fun start(threads: Int) {
        check(!closed && worker == null)
        worker = spawn(WORKER, "--socket", socket, "--device", "CPU", "--threads", threads.toString())
    }

    fun verify() {
        val test = synchronized(this) {
            check(!closed && isAlive())
            spawn(SELFTEST, "unix:$socket").also { selftest = it }
        }
        try {
            check(test.waitFor(60, TimeUnit.SECONDS) && test.exitValue() == 0 && isAlive()) {
                "Trellis RPC six-format graph preflight failed"
            }
        } finally {
            test.destroyForcibly()
            synchronized(this) { selftest = null }
        }
    }

    fun isAlive(): Boolean = worker?.isAlive == true

    @Synchronized
    override fun close() {
        closed = true
        selftest?.destroyForcibly()
        worker?.destroyForcibly()
        selftest = null
        worker = null
    }
}
