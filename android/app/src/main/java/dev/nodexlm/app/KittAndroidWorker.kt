// SPDX-License-Identifier: AGPL-3.0-only
package dev.nodexlm.app

import android.app.ActivityManager
import android.content.Context
import android.os.Process
import java.io.DataInputStream
import java.io.File
import java.io.FileOutputStream
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.URL
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import javax.net.ssl.HttpsURLConnection
import org.json.JSONObject
import kotlin.concurrent.thread

/** Values originate exclusively from the verified signed Host payload. */
internal class KittPlacement(
    val digest: String, val size: Long, val kv: String, val key: String,
    val backend: String, val llamaNumerics: Boolean,
    val stageOrigin: String = "", val stageStart: Int = 0, val stageEnd: Int = 0
) {
    fun same(other: KittPlacement?): Boolean =
        other != null && digest == other.digest && size == other.size && kv == other.kv &&
            key == other.key && backend == other.backend && llamaNumerics == other.llamaNumerics &&
            stageOrigin == other.stageOrigin && stageStart == other.stageStart && stageEnd == other.stageEnd

    companion object {
        fun parse(policy: JSONObject): KittPlacement {
            val hash = Regex("[0-9a-f]{64}")
            require(policy.getString("engine") == "kitt-inference")
            val digest = policy.getString("kitt_model_sha256")
            val size = policy.getLong("kitt_model_size")
            val kv = policy.getString("kitt_kv")
            val key = policy.getString("kitt_rpc_key")
            val backend = policy.getString("kitt_backend")
            require(hash.matches(digest) && hash.matches(key) && size in 8L..(150L shl 30))
            require(backend in setOf("cpu", "vulkan") && kv in setOf("f16", "q8", "q4"))
            require(backend != "cpu" || kv == "f16") { "KITT CPU stage requires F16 KV" }
            val origin = if (policy.has("kitt_stage_origin")) policy.get("kitt_stage_origin") as? String
                ?: error("Invalid signed KITT stage origin") else ""
            fun strictRange(name: String): Int {
                val value = if (policy.has(name)) policy.get(name) else 0
                return when (value) {
                    is Int -> value
                    is Long -> Math.toIntExact(value)
                    else -> error("Invalid signed KITT stage range")
                }
            }
            val start = strictRange("kitt_stage_start")
            val end = strictRange("kitt_stage_end")
            val llamaNumerics = policy.optBoolean("kitt_llama_numerics")
            require((origin.isEmpty() && start == 0 && end == 0) ||
                ((backend == "cpu" || (backend == "vulkan" &&
                    KittAndroidWorker.scopedGPURevision().isNotEmpty())) &&
                    kv == "f16" && !llamaNumerics && hash.matches(origin) && start >= 0 && end > start && end < 512)) { "Invalid signed KITT stage" }
            return KittPlacement(digest, size, kv, key, backend, llamaNumerics, origin, start, end)
        }
    }
}

internal class KittAndroidWorker(private val context: Context, val placement: KittPlacement, private val persistent: Boolean) : AutoCloseable {
    companion object {
        val RELEASE: String get() = BuildConfig.KITT_VERSION
        val RPC_MAJOR: Int get() = BuildConfig.KITT_RPC_MAJOR
        private const val WORKER = "libnodexlm_kitt_worker.so"
        val SOURCE: String get() = BuildConfig.KITT_SOURCE_COMMIT
        private fun executable(context: Context) = File(context.applicationInfo.nativeLibraryDir, WORKER)
        fun available(context: Context): Boolean =
            BuildConfig.KITT_ANDROID_ENABLED && RPC_MAJOR == 3 && Process.is64Bit() && executable(context).let { it.isFile && it.canExecute() }
        fun scopedGPURevision(): String = BuildConfig.KITT_GPU_SCOPED_STAGE_V1
            .takeIf { it.isNotEmpty() && it == SOURCE }.orEmpty()
        fun cpuCandidate(context: Context, mode: String) = available(context) && mode != "gpu"
        fun vulkanCandidate(context: Context, mode: String) = available(context) && mode != "cpu" &&
            context.packageManager.hasSystemFeature("android.hardware.vulkan.version", 0x00403000)
        private fun hex(bytes: ByteArray) = bytes.joinToString("") { "%02x".format(it.toInt() and 255) }
        private fun nativeHasher(size: Long) = MessageDigest.getInstance("SHA-256").apply {
            update("kitt-checkpoint/1".toByteArray(Charsets.US_ASCII))
            update(ByteBuffer.allocate(16).order(ByteOrder.LITTLE_ENDIAN).putLong(1).putLong(size).array())
        }
        private fun finishNative(sha: MessageDigest): String {
            sha.update("no-aux".toByteArray(Charsets.US_ASCII))
            return hex(sha.digest())
        }
        private fun digests(file: File, needsNativeIdentity: Boolean, cancelled: () -> Boolean): Pair<String, String> {
            val sha = MessageDigest.getInstance("SHA-256")
            val native = if (needsNativeIdentity) nativeHasher(file.length()) else null
            file.inputStream().use { input ->
                val buffer = ByteArray(128 * 1024)
                while (true) {
                    check(!cancelled()) { "KITT provisioning cancelled" }
                    val count = input.read(buffer)
                    if (count < 0) break
                    sha.update(buffer, 0, count)
                    native?.update(buffer, 0, count)
                }
            }
            return hex(sha.digest()) to (native?.let(::finishNative) ?: "")
        }
    }

    @Volatile private var child: java.lang.Process? = null
    @Volatile private var closed = false
    @Volatile var ready = false
        private set
    @Volatile var port = 0
        private set
    @Volatile var freeMemoryBytes = 0L
        private set
    private val outputLock = Any()
    private val outputTail = ByteArray(8192)
    private var outputCount = 0
    private var outputReader: Thread? = null

    private fun consumeOutput(process: java.lang.Process) {
        outputReader = thread(name = "nodexlm-kitt-output", isDaemon = true) {
            runCatching {
                process.inputStream.use { input ->
                    val buffer = ByteArray(4096)
                    while (true) {
                        val n = input.read(buffer)
                        if (n < 0) break
                        synchronized(outputLock) {
                            val keep = minOf(outputCount, outputTail.size - n)
                            outputTail.copyInto(outputTail, 0, outputCount - keep, outputCount)
                            buffer.copyInto(outputTail, keep, 0, n)
                            outputCount = keep + n
                        }
                    }
                }
            }
        }
    }

    fun failureMessage(): String {
        if (!isAlive()) outputReader?.join(500)
        val text = synchronized(outputLock) { String(outputTail, 0, outputCount, Charsets.UTF_8) }
            .replace(placement.key, "[redacted]")
            .replace(Regex("[0-9a-fA-F]{24,}"), "[redacted]")
            .replace(context.filesDir.absolutePath, "[app-private]")
            .filter { it == '\n' || it == '\t' || (!it.isISOControl() && it != '\u007f') }
            .trim()
        return if (text.isEmpty()) "KITT native stage stopped or did not become ready"
            else "KITT native stage stopped or did not become ready:\n$text"
    }

    private var nativeIdentity = ""
    private var temporaryDir: File? = null
    private var activeConnection: HttpsURLConnection? = null

    private fun checkpoint(endpoint: String, node: String, token: String, cert: ByteArray, cancelled: () -> Boolean): File {
        val root = File(context.filesDir, "kitt-models")
        check(root.isDirectory || root.mkdirs())
        // Remove abandoned nonpersistent stages only under the private model directory;
        // the mobile runtime lease excludes a second worker here.
        root.listFiles()?.filter { it.name.startsWith(".ephemeral-") }?.forEach { it.deleteRecursively() }
        val directory = if (persistent) root else java.nio.file.Files.createTempDirectory(root.toPath(), ".ephemeral-").toFile().also { temporaryDir = it }
        val output = File(directory, placement.digest + ".gguf")
        if (output.isFile) {
            val (raw, native) = digests(output, placement.stageOrigin.isEmpty(), cancelled)
            check(output.length() == placement.size && raw == placement.digest) {
                "KITT checkpoint cache integrity mismatch"
            }
            nativeIdentity = placement.stageOrigin.ifEmpty { native }
            return output
        }
        val stage = File(directory, placement.digest + ".part")
        check(!stage.exists() || stage.isFile && stage.length() <= placement.size) { "Invalid KITT partial checkpoint" }
        var count = if (stage.exists()) stage.length() else 0L
        check(directory.usableSpace >= placement.size - count + (256L shl 20)) { "Insufficient disk space for KITT checkpoint" }
        // Resume only under the signed digest. Final verification rehashes the
        // entire file; interrupted bytes never become a runnable checkpoint.
        repeat(3) { attempt ->
            if (count == placement.size) return@repeat
            check(!closed && !cancelled()) { "KITT provisioning cancelled" }
            val conn = URL(endpoint.trimEnd('/') + "/v1/nodes/kitt/model/" + placement.digest).openConnection() as HttpsURLConnection
            synchronized(this) { check(!closed); activeConnection = conn }
            try {
                PinnedHostTls.configure(conn, cert)
                conn.requestMethod = "GET"
                conn.instanceFollowRedirects = false
                conn.connectTimeout = 7_000
                conn.readTimeout = 20_000
                conn.setRequestProperty("Authorization", "Bearer $token")
                conn.setRequestProperty("X-Nodex-Node", node)
                conn.setRequestProperty("Accept-Encoding", "identity")
                if (count > 0) {
                    conn.setRequestProperty("Range", "bytes=$count-")
                    conn.setRequestProperty("If-Range", "\"${placement.digest}\"")
                }
                val status = if (count == 0L) 200 else 206
                val contentEncoding = conn.getHeaderField("Content-Encoding")
                check(conn.responseCode == status && conn.contentLengthLong == placement.size - count &&
                    conn.getHeaderField("ETag") == "\"${placement.digest}\"" &&
                    conn.contentType == "application/octet-stream" && (contentEncoding == null || contentEncoding == "identity") &&
                    (count == 0L || conn.getHeaderField("Content-Range") == "bytes $count-${placement.size-1}/${placement.size}")) {
                    "Invalid authenticated KITT model response"
                }
                FileOutputStream(stage, count > 0).use { outputStream ->
                    conn.inputStream.use { input ->
                        val buffer = ByteArray(128 * 1024)
                        while (count < placement.size) {
                            check(!closed && !cancelled()) { "KITT provisioning cancelled" }
                            val n = input.read(buffer, 0, minOf(buffer.size.toLong(), placement.size - count).toInt())
                            if (n < 0) break
                            outputStream.write(buffer, 0, n)
                            count += n
                        }
                    }
                    outputStream.fd.sync()
                }
            } catch (e: java.io.IOException) {
                if (closed || cancelled() || attempt == 2) throw e
                count = stage.length()
                check(count <= placement.size)
                Thread.sleep((attempt+1)*200L)
            } finally {
                conn.disconnect()
                synchronized(this) { if (activeConnection === conn) activeConnection = null }
            }
        }
        check(!closed && !cancelled() && count == placement.size && stage.length() == placement.size) { "KITT checkpoint transfer interrupted" }
        val (raw, native) = digests(stage, placement.stageOrigin.isEmpty(), cancelled)
        if (raw != placement.digest) {
            stage.delete()
            error("KITT checkpoint SHA-256 mismatch")
        }
        stage.inputStream().use {
            val magic = ByteArray(4)
            DataInputStream(it).readFully(magic)
            check(String(magic, Charsets.US_ASCII) == "GGUF") { "KITT checkpoint is not GGUF" }
        }
        nativeIdentity = placement.stageOrigin.ifEmpty { native }
        check(stage.renameTo(output)) { "Cannot publish verified KITT checkpoint" }
        return output
    }

    fun start(endpoint: String, node: String, token: String, cert: ByteArray, mode: String, threads: Int,
              configuredReserveMiB: Int, contributionMiB: Long, cancelled: () -> Boolean) {
        check(if (placement.backend == "cpu") cpuCandidate(context, mode) else vulkanCandidate(context, mode))
        val executable = executable(context)
        val pinnedSource = context.assets.open("kitt-inference/source-commit").bufferedReader().use { it.readText().trim() }
        val packagedHash = context.assets.open("kitt-inference/sha256").bufferedReader().use { it.readText().trim().substringBefore(' ') }
        check(pinnedSource == SOURCE && packagedHash.matches(Regex("[0-9a-f]{64}")) &&
            digests(executable, false, cancelled).first == packagedHash) { "Packaged KITT executable integrity mismatch" }
        val model = checkpoint(endpoint, node, token, cert, cancelled)
        // Choose an ephemeral loopback port. The authenticated HELLO below verifies
        // that the actual pinned worker, not another listener, owns it.
        port = ServerSocket().use { socket ->
            socket.bind(InetSocketAddress("127.0.0.1", 0)); socket.localPort
        }
        // A large download can take minutes; size the stage using memory
        // available now, not the pre-download snapshot.
        val mib = 1L shl 20
        val info = ActivityManager.MemoryInfo()
        (context.getSystemService(Context.ACTIVITY_SERVICE) as ActivityManager).getMemoryInfo(info)
        check(!info.lowMemory) { "Android reports insufficient memory for KITT stage" }
        val reserve = GuestResourceBudget.reserveBytes(configuredReserveMiB, info.totalMem, info.threshold)
        val reserveMiB = reserve / mib + if (reserve % mib == 0L) 0L else 1L
        val availableMiB = info.availMem / mib
        val args = mutableListOf(executable.absolutePath, "rpc-worker", "--model", model.absolutePath,
            "--addr", "127.0.0.1:$port", "--backend", placement.backend, "--device", "0", "--kv", placement.kv,
            "--threads", threads.toString(), "--mtp", "0", "--spec-type", "none", "--ram-margin", reserveMiB.coerceAtLeast(512).toString())
        val availableBudget = availableMiB - reserveMiB.coerceAtLeast(512)
        check(availableBudget > 0) { "Insufficient Android RAM reserve for KITT stage" }
        val ramCap = if (contributionMiB > 0) minOf(availableBudget, contributionMiB) else availableBudget
        args.addAll(listOf("--max-ram", ramCap.toString()))
        if (placement.backend == "vulkan") {
            // Unified memory: hold the same physical reserve on GPU allocs.
            args.addAll(listOf("--vram-margin", maxOf(reserveMiB, availableMiB - ramCap).toString()))
        }
        if (placement.stageEnd > 0) args.addAll(listOf("--layer-range", "${placement.stageStart}:${placement.stageEnd}",
            "--stage-sha256", placement.digest, "--stage-origin", placement.stageOrigin))
        if (placement.llamaNumerics) args.add("--llama-numerics")
        synchronized(this) {
            check(!closed && !cancelled())
            child = ProcessBuilder(args).redirectErrorStream(true).apply {
                environment()["STRATA_RPC_KEY"] = placement.key
                environment()["NODEXLM_PARENT_PID"] = Process.myPid().toString()
            }.start().also { consumeOutput(it) }
        }
        val deadline = android.os.SystemClock.elapsedRealtime() + TimeUnit.MINUTES.toMillis(15)
        while (!closed && !cancelled() && isAlive() && android.os.SystemClock.elapsedRealtime() < deadline) {
            // Connect retries only while the listener is absent; an invalid
            // HELLO is a hard failure, not a reason to accept another runtime.
            val socket = Socket()
            try {
                socket.connect(InetSocketAddress("127.0.0.1", port), 250)
            } catch (_: java.io.IOException) {
                socket.close()
                Thread.sleep(250)
                continue
            }
            socket.use { freeMemoryBytes = verifiedHello(it) }
            check(isAlive() && !closed && !cancelled())
            ready = true
            return
        }
        error(failureMessage())
    }

    private fun verifiedHello(socket: Socket): Long {
        socket.soTimeout = 120_000
        val magic = "STRATA-RPC".toByteArray(Charsets.US_ASCII)
        val key = placement.key.toByteArray(Charsets.US_ASCII)
        val build = "$RELEASE:$SOURCE".toByteArray(Charsets.US_ASCII)
        val body = ByteBuffer.allocate(16 + magic.size + key.size + build.size).order(ByteOrder.LITTLE_ENDIAN)
            .putInt(magic.size).put(magic).putInt(RPC_MAJOR).putInt(key.size).put(key).putInt(build.size).put(build).array()
        socket.getOutputStream().apply {
            write(ByteBuffer.allocate(5).order(ByteOrder.LITTLE_ENDIAN).putInt(body.size).put(1.toByte()).array())
            write(body); flush()
        }
        val reader = DataInputStream(socket.getInputStream())
        val count = Integer.reverseBytes(reader.readInt())
        check(count in 1..4096 && reader.readUnsignedByte() == 2) { "KITT HELLO rejected" }
        val bytes = ByteArray(count); reader.readFully(bytes)
        val reply = ByteBuffer.wrap(bytes).order(ByteOrder.LITTLE_ENDIAN)
        fun string(): String {
            val n = reply.int
            check(n in 0..1024 && n <= reply.remaining())
            return String(ByteArray(n).also { reply.get(it) }, Charsets.UTF_8)
        }
        check(reply.int == RPC_MAJOR && string() == "$RELEASE:$SOURCE" && string() == nativeIdentity)
        check(reply.int > 1)
        val free = reply.long
        check(free > 0 && string().lowercase() == placement.backend)
        check(string().isNotBlank() && !reply.hasRemaining())
        return free
    }

    fun isAlive(): Boolean = child?.isAlive == true

    @Synchronized override fun close() {
        closed = true
        ready = false
        activeConnection?.disconnect()
        child?.destroyForcibly()
        child?.waitFor(2, TimeUnit.SECONDS)
        outputReader?.join(500)
        child = null
        temporaryDir?.deleteRecursively()
    }
}
