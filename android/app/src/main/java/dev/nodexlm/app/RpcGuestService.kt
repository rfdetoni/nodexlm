// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package dev.nodexlm.app

import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.os.BatteryManager
import android.content.IntentFilter
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.wifi.WifiManager
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.os.Process
import android.util.Log
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.net.HttpURLConnection
import java.net.URI
import java.security.KeyStore
import java.security.cert.CertificateFactory
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicBoolean
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLContext
import javax.net.ssl.TrustManagerFactory
import kotlin.concurrent.thread

/**
 * True Android GGML RPC Guest. The Host owns the GGUF and distributes tensors,
 * buffers and compute graphs through the existing authenticated HTTPS relay.
 * No local model is required. Runs in a separate :rpc process because pinned
 * native graph or GPU driver failure must not terminate the UI process.
 */
class RpcGuestService : Service() {
    companion object {
        const val START = "dev.nodexlm.RPC_START"
        const val STOP = "dev.nodexlm.RPC_STOP"
        const val EXTRA_ENDPOINT = "endpoint"
        const val EXTRA_NODE = "node"
        const val EXTRA_NAME = "name"
        const val EXTRA_MODE = "mode"
        const val EXTRA_EFFICIENT_CORES = "efficient_cores"
        const val EXTRA_COMPRESSION = "rpc_compression"
        const val EXTRA_CPU_AFFINITY = "rpc_cpu_affinity"
        const val EXTRA_WEIGHT_CACHE = "rpc_weight_cache"
        private const val CHANNEL = "nodexlm_rpc_guest"
        private const val LOG = "NodexLM-RpcGuest"

    }

    private lateinit var rpcSocket: String
    private lateinit var energyPolicy: EnergyPolicy
    private val heartbeatFailed = AtomicBoolean(false)
    private val lastHeartbeatLog = AtomicLong(0L)
    private val running = AtomicBoolean(false)
    private val stopSignal = java.util.concurrent.CountDownLatch(1)
    @Volatile private var rustStarted = false
    @Volatile private var nativeStarted = false
    @Volatile private var trellisWorker: TrellisAndroidWorker? = null
    @Volatile private var runtimeEngine = "llama.cpp"
    @Volatile private var kittWorker: KittAndroidWorker? = null
    @Volatile private var kittLastPolicy = 0L
    private fun activeClaims(): Long = if (rustStarted) NativeRustRpc.claimed() else 0L
    private val stopping = AtomicBoolean(false)
    private val draining = AtomicBoolean(false)
    @Volatile private var drainReason = ""
    @Volatile private var drainStartedMs = 0L
    @Volatile private var kittThreads = 0
    private val thermalRecovery = ThermalRecovery()
    private val thermalHeadroomWarningLogged = AtomicBoolean(false)
    private val cpuSampler = CpuUsageSampler()
    private var cpuLock: PowerManager.WakeLock? = null
    private var wifiLock: WifiManager.WifiLock? = null
    private var runtimeLease: MobileRuntimeLease? = null
    private val wifiGuard = Any()
    private var adaptiveWifi = false
    private val wifiPolicy = WifiClaimPolicy()

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == STOP) {
            HostManagedUpdate.cancelResume(this)
            // A manual stop must cancel Android redelivery even during a switch.
            if (stopping.get()) stopSelf()
            shutdown("stopped", "manual")
            return START_NOT_STICKY
        }
        if (intent?.action != START) {
            shutdown()
            return START_NOT_STICKY
        }
        if (!BuildConfig.RUST_RPC_ENABLED) {
            Log.e(LOG, "This build omits the RPC Guest transport")
            stopSelf()
            return START_NOT_STICKY
        }
        if (!running.compareAndSet(false, true)) return START_NOT_STICKY
        val energy = getSharedPreferences("nodexlm", MODE_PRIVATE)
        adaptiveWifi = energy.getBoolean("rpc_adaptive_wifi", false)
        energyPolicy = EnergyPolicy(energy.getBoolean("rpc_only_charging", false),energy.getInt("rpc_min_battery",15),energy.getInt("rpc_start_hour",0),energy.getInt("rpc_end_hour",0))
        val endpoint = intent.getStringExtra(EXTRA_ENDPOINT) ?: ""
        val node = intent.getStringExtra(EXTRA_NODE) ?: ""
        val token = try { NodeSecrets.read(this) } catch (e: Exception) {
            Log.e(LOG, "Cannot read protected node token", e)
            ""
        }
        val name = intent.getStringExtra(EXTRA_NAME).orEmpty().ifBlank { Build.MODEL }
        val mode = intent.getStringExtra(EXTRA_MODE).orEmpty().ifBlank { "auto" }
        val parsed = try { URI(endpoint) } catch (_: Exception) { null }
        if (parsed == null || parsed.scheme != "https" || parsed.host.isNullOrEmpty() || parsed.rawUserInfo != null ||
            parsed.rawQuery != null || parsed.rawFragment != null || endpoint.contains('\r') ||
            endpoint.contains('\n') || node.contains('\r') || node.contains('\n') ||
            token.contains('\r') || token.contains('\n') || node.length !in 32..128 ||
            token.length !in 32..512 || !File(filesDir, "coordinator.crt").isFile) {
            Log.e(LOG, "RPC Guest requires valid pinned Host enrollment")
            shutdown()
            return START_NOT_STICKY
        }
        val host = parsed.host.removeSurrounding("[", "]")
        val port = if (parsed.port > 0) parsed.port else 443
        try {
            createNotification()
            acquireLocks()
            recordGuestEvent("starting")
        } catch (e: Exception) {
            Log.e(LOG, "Cannot start Android RPC foreground service", e)
            shutdown()
            return START_NOT_STICKY
        }
        thread(name = "nodexlm-rpc-supervisor", isDaemon = true) {
            try {
                runtimeLease = MobileRuntimeLease.acquire(this)
                check(runtimeLease != null && running.get()) { "Another mobile runtime owns this device" }
                logPreviousLowMemoryExit()
                check(checkThermalsAndBattery() == null) {
                    "RPC Guest cannot start outside its thermal/energy/memory policy"
                }
                val socketFile=File(filesDir,"rpc.sock")
                check(!socketFile.exists()||socketFile.delete()) { "Cannot remove stale RPC socket" }
                rpcSocket=socketFile.absolutePath
                val cert = PinnedHostTls.certificate(this)
                val sslContext = PinnedHostTls.context(cert)
                // Authenticate and negotiate the Host's release before loading
                // native backends, allocating RPC memory or opening tunnels.
                val cores = Runtime.getRuntime().availableProcessors().coerceAtLeast(1)
                val requestedThreads = energy.getInt("rpc_threads", 0)
                // Used unchanged for this service lifetime and its native worker.
                kittThreads = if (!KittAndroidWorker.available(this)) 0
                    else if (requestedThreads == 0) NativeRustRpc.recommendedThreads(cores)
                    else requestedThreads.coerceIn(1, minOf(8, cores))
                var kittSelection: KittPlacement? = null
                while (running.get()) {
                    val directive = HostRuntimePolicy.preflight(this, endpoint, node, token, name, cert, mode, kittThreads)
                    if (!directive.optBoolean("update_required", false)) {
                        runtimeEngine = directive.getString("verified_engine")
                        if (runtimeEngine == "kitt-inference") {
                            kittSelection = KittPlacement.parse(directive.getJSONObject("verified_kitt_policy"))
                            kittLastPolicy = android.os.SystemClock.elapsedRealtime()
                        }
                        break
                    }
                    HostManagedUpdate.tick(this, directive, true)
                    sleepWhileRunning(15_000L)
                }
                check(running.get()) { "Guest stopped" }
                check(checkThermalsAndBattery() == null) {
                    "RPC Guest cannot start outside its thermal/energy/memory policy"
                }
                val threads = when {
                    runtimeEngine == "kitt-inference" -> kittThreads.also { check(it in 1..8) }
                    requestedThreads != 0 -> requestedThreads.coerceIn(1, minOf(8, cores))
                    runtimeEngine == "trellis" -> (cores / 2).coerceIn(1, 8)
                    else -> NativeRpc.recommendedThreads(cores)
                }
                if (runtimeEngine == "kitt-inference") {
                    val worker = KittAndroidWorker(this, requireNotNull(kittSelection),
                        intent.getBooleanExtra(EXTRA_WEIGHT_CACHE, false))
                    kittWorker = worker
                    if (worker.placement.backend == "vulkan") NativeRpc.initBackends(applicationInfo.nativeLibraryDir)
                    sendHeartbeat(endpoint, node, token, name, mode, sslContext, cert)
                    startHeartbeatLoop(endpoint, node, token, name, mode, sslContext, cert)
                    var lastCheck = 0L
                    var unsafePolicy = false
                    worker.start(endpoint, node, token, cert, mode, threads, energy.getInt("rpc_memory_reserve_mib", 0),
                        energy.getInt("rpc_max_contribution_mib", 0).coerceIn(0, 65536).toLong()) {
                        val now = android.os.SystemClock.elapsedRealtime()
                        if (now - lastCheck >= 1000) {
                            unsafePolicy = checkThermalsAndBattery() != null || now - kittLastPolicy > 45_000
                            lastCheck = now
                        }
                        !running.get() || unsafePolicy
                    }
                    rpcSocket = "tcp:127.0.0.1:${worker.port}"
                } else if (runtimeEngine == "trellis") {
                    val worker = TrellisAndroidWorker(this, rpcSocket)
                    trellisWorker = worker
                    worker.start(threads)
                    awaitNativeRPC()
                    worker.verify()
                    check(running.get()) { "Guest stopped during Trellis preflight" }
                } else {
                val cachePath = runCatching {
                    RpcWeightCache.prepare(cacheDir, cert, node, token, NativeRpc.VERSION,
                        intent.getBooleanExtra(EXTRA_WEIGHT_CACHE, false))?.absolutePath.orEmpty()
                }.getOrElse {
                    Log.w(LOG, "Private RPC weight cache unavailable; continuing without cache")
                    ""
                }
                NativeRpc.initBackends(applicationInfo.nativeLibraryDir)
                val message = NativeRpc.start(threads, mode, rpcSocket,
                    intent.getBooleanExtra(EXTRA_CPU_AFFINITY, false), cachePath)
                check(message.isEmpty()) { message }
                nativeStarted = true
                awaitNativeRPC()
                }
                recordGuestEvent("ready")
                Log.i(LOG, "Native RPC ready; engine=$runtimeEngine, requested=$mode, selected=${kittWorker?.placement?.backend ?: if (trellisWorker != null) "cpu" else NativeRpc.selectedBackends()}, threads=$threads")
                // Publish the actual initialized topology before opening tunnels.
                sendHeartbeat(endpoint, node, token, name, mode, sslContext, cert)
                if (!running.get()) return@thread
                // Share measured Vulkan heap counters; on mobile GPUs memory can
                // be shared with RAM and must never be counted twice by the Host.
                if (runtimeEngine != "kitt-inference") startHeartbeatLoop(endpoint, node, token, name, mode, sslContext, cert)
                // The Trellis Host negotiates deflate-v1 automatically.
                // Its explicit disable switch still selects the raw marker.
                val useCompression = runtimeEngine != "kitt-inference" && (runtimeEngine == "trellis" ||
                    intent.getBooleanExtra(EXTRA_COMPRESSION, false))
                check(running.get()) { "Guest stopped" }
                val error = NativeRustRpc.start(host, port, node, token, cert, rpcSocket,
                    intent.getBooleanExtra(EXTRA_EFFICIENT_CORES, false), useCompression)
                check(error.isEmpty()) { error }
                rustStarted = true
                // After startup the detached GGML thread may still exit.
                // Do not keep publishing heartbeat or reconnecting to a dead worker.
                while (running.get()) {
                    check(kittWorker?.isAlive() ?: trellisWorker?.isAlive() ?: NativeRpc.isRunning()) {
                        kittWorker?.failureMessage() ?: "Native RPC server exited unexpectedly"
                    }
                    if (kittWorker != null) check(android.os.SystemClock.elapsedRealtime() - kittLastPolicy <= 45_000) { "KITT policy renewal expired" }
                    if (rustStarted) check(NativeRustRpc.isRunning()) {
                        NativeRustRpc.failure().ifBlank { "Rust RPC transport stopped unexpectedly" }
                    }
                    // SEVERE thermal status still stops immediately. Other policy
                    // exits withdraw from new Host placements before closing
                    // any active native RPC sessions.
                    val reason = checkThermalsAndBattery()
                    if (reason != null && !draining.get()) {
                        drainReason = reason
                        drainStartedMs = android.os.SystemClock.elapsedRealtime()
                        if (draining.compareAndSet(false, true)) {
                            if (rustStarted) NativeRustRpc.setDraining(true)
                            thermalRecovery.reset()
                            recordGuestEvent("draining", reason)
                            Log.w(LOG, "RPC Guest draining because of $reason; " +
                                "claimed tunnels=${activeClaims()}")
                            // Publish withdrawal immediately, not only at the
                            // next scheduled heartbeat (up to 15s later).
                            try { sendHeartbeat(endpoint, node, token, name, mode, sslContext, cert) }
                            catch (e: Exception) { Log.w(LOG, "Cannot announce drain to Host", e) }
                        }
                    }
                    if (draining.get()) {
                        val nowMs = android.os.SystemClock.elapsedRealtime()
                        val elapsed = nowMs - drainStartedMs
                        val idle = activeClaims() == 0L
                        // Native GGML has no live thread throttling. After
                        // MODERATE thermal status, allow a bounded cool-down
                        // without dropping the process, then reconnect only
                        // after 30 seconds cool *and* no claimed graph sessions.
                        // Battery/charging/schedule policy remains stop-only.
                        val recovered = drainReason == "thermal" &&
                            thermalRecovery.eligible(nowMs, reason == null, idle)
                        if (recovered && elapsed < 90_000L) {
                            draining.set(false)
                            if (rustStarted) NativeRustRpc.setDraining(false)
                            drainReason = ""
                            thermalRecovery.reset()
                            recordGuestEvent("ready", "cooled")
                            try { sendHeartbeat(endpoint, node, token, name, mode, sslContext, cert) }
                            catch (e: Exception) { Log.w(LOG, "Cannot announce thermal recovery to Host", e) }
                        } else if (elapsed >= 90_000L ||
                            (drainReason != "thermal" && elapsed >= 5_000L && idle)) {
                            Log.w(LOG, "RPC Guest drain finished: $drainReason, " +
                                "claimed=${activeClaims()}, elapsed_ms=$elapsed")
                            shutdown("stopped", "drained_$drainReason")
                            break
                        }
                    }
                    if (adaptiveWifi) refreshWifiLock()
                    sleepWhileRunning(1_000L)
                }
            } catch (e: Throwable) {
                Log.e(LOG, "RPC Guest cannot start", e)
                val reason = e.message ?: "Falha ao iniciar Guest RPC"
                val stopReason = when {
                    reason == getString(R.string.energy_thermal) -> "thermal_severe"
                    else -> "runtime"
                }
                shutdown("failed", stopReason)
                getSystemService(NotificationManager::class.java).notify(44,
                    Notification.Builder(this, CHANNEL).setSmallIcon(android.R.drawable.stat_notify_error)
                        .setContentTitle(getString(R.string.ui_8ea70b71b55f))
                        .setContentText(reason).setStyle(Notification.BigTextStyle().bigText(reason)).build())
            }
        }
        // The system redelivers the existing user-started foreground service
        // after a deliberate :rpc process replacement. Explicit stops still
        // call stopSelf and must not be redelivered.
        return if (BuildConfig.TRELLIS_ANDROID_ENABLED) START_REDELIVER_INTENT else START_NOT_STICKY
    }

    private fun logPreviousLowMemoryExit() {
        if (Build.VERSION.SDK_INT < 30) return
        try {
            val manager = getSystemService(ACTIVITY_SERVICE) as ActivityManager
            val previous = manager.getHistoricalProcessExitReasons(packageName, 0, 8)
                .filter { it.processName == "$packageName:rpc" }
                .maxByOrNull { it.timestamp }
            if (previous?.reason == ApplicationExitInfo.REASON_LOW_MEMORY) {
                RuntimeLogs.append(this, RuntimeRole.GUEST, RuntimeLevel.WARN, RuntimeEvent.GUEST_LOWMEM_PREVIOUS)
            Log.w(LOG, "Previous RPC process terminated by Android low-memory killer; " +
                    "timestamp_ms=${previous.timestamp}. Reduce Guest RAM contribution.")
            }
        } catch (e: RuntimeException) {
            Log.w(LOG, "Prior native process exit information unavailable", e)
        }
    }

    private fun createNotification() {
        val notifications = getSystemService(NotificationManager::class.java)
        notifications.createNotificationChannel(NotificationChannel(
            CHANNEL, "NodexLM RPC Guest", NotificationManager.IMPORTANCE_LOW))
        val stopIntent = Intent(this, RpcGuestService::class.java).setAction(STOP)
        val stop = PendingIntent.getService(this, 43, stopIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        val notification = Notification.Builder(this, CHANNEL)
            .setSmallIcon(android.R.drawable.stat_notify_sync)
            .setContentTitle(getString(R.string.ui_fc46b31da822))
            .setContentText(getString(R.string.ui_343d89ad1a83))
            .setOngoing(true)
            .addAction(Notification.Action.Builder(null, "Parar", stop).build())
            .build()
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(43, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE)
        } else startForeground(43, notification)
    }

    private fun acquireLocks() {
        try {
            cpuLock = (getSystemService(POWER_SERVICE) as PowerManager)
                .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "NodexLM:rpc-guest")
                .apply { setReferenceCounted(false); acquire() }
        } catch (e: Exception) { Log.w(LOG, "CPU wake lock unavailable", e) }
        try {
            val wifi = applicationContext.getSystemService(WIFI_SERVICE) as WifiManager
            // HIGH_PERF can assist screen-off Wi-Fi on API 29-33; on API 34+
            // Android converts it to LOW_LATENCY, which is ineffective with
            // screen off. This is an advisory lock, not a Doze exemption.
            @Suppress("DEPRECATION")
            val mode = if (Build.VERSION.SDK_INT < 34) WifiManager.WIFI_MODE_FULL_HIGH_PERF
                       else WifiManager.WIFI_MODE_FULL_LOW_LATENCY
            synchronized(wifiGuard) {
                if (!running.get()) return
                wifiLock = wifi.createWifiLock(mode, "NodexLM:rpc-wifi")
                    .apply { setReferenceCounted(false); acquire() }
                wifiPolicy.active(android.os.SystemClock.elapsedRealtime(), true)
            }
            Log.i(LOG, "Wi-Fi lock acquired; adaptive=$adaptiveWifi API=${Build.VERSION.SDK_INT}, " +
                "screen_off_supported_by_mode=${Build.VERSION.SDK_INT < 34}; " +
                "device power policy and OEM may still suspend connectivity")
        } catch (e: Exception) { Log.w(LOG, "Wi-Fi wake lock unavailable", e) }
    }

    // Use existing authenticated claims and the existing supervisor tick;
    // no UDP keepalive traffic or extra polling thread.
    private fun refreshWifiLock() {
        synchronized(wifiGuard) {
            if (!running.get()) return
            val lock = wifiLock ?: return
            val wanted = wifiPolicy.active(android.os.SystemClock.elapsedRealtime(), activeClaims() > 0L)
            try {
                if (wanted && !lock.isHeld) lock.acquire()
                else if (!wanted && lock.isHeld) lock.release()
            } catch (e: Exception) { Log.w(LOG, "Cannot update adaptive Wi-Fi lock", e) }
        }
    }

    private fun checkThermalsAndBattery(): String? {
        val power = getSystemService(POWER_SERVICE) as PowerManager
        val thermal = power.currentThermalStatus
        check(thermal < PowerManager.THERMAL_STATUS_SEVERE) {
            getString(R.string.energy_thermal)
        }
        // Native GGML does not support live thread-count reduction. Withdraw
        // instead of claiming a thermal throttle we cannot implement.
        if (thermal >= PowerManager.THERMAL_STATUS_MODERATE) return "thermal"
        val memory = ActivityManager.MemoryInfo()
        (getSystemService(ACTIVITY_SERVICE) as ActivityManager).getMemoryInfo(memory)
        if (memory.lowMemory) return "memory"
        val battery = getSystemService(BATTERY_SERVICE) as BatteryManager
        val percent = battery.getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY)
        val state = registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
            ?.getIntExtra(BatteryManager.EXTRA_STATUS, -1) ?: -1
        val charging = state == BatteryManager.BATTERY_STATUS_CHARGING || state == BatteryManager.BATTERY_STATUS_FULL
        return energyPolicy.pauseReason(percent, charging,
            java.util.Calendar.getInstance().get(java.util.Calendar.HOUR_OF_DAY))
    }

    private fun sleepWhileRunning(duration: Long) {
        if (!running.get()) return
        try { stopSignal.await(duration, TimeUnit.MILLISECONDS) }
        catch (_: InterruptedException) { Thread.currentThread().interrupt() }
    }

    private fun startHeartbeatLoop(endpoint: String, node: String, token: String,
                                   name: String, mode: String, sslContext: SSLContext, cert: ByteArray) {
        thread(name = "nodexlm-rpc-heartbeat", isDaemon = true) {
            while (running.get()) {
                try {
                    sendHeartbeat(endpoint, node, token, name, mode, sslContext, cert)
                    val now = android.os.SystemClock.elapsedRealtime()
                    val previouslyFailed = heartbeatFailed.getAndSet(false)
                    if (previouslyFailed || now - lastHeartbeatLog.get() > 300_000L) {
                        lastHeartbeatLog.set(now)
                        RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.INFO, RuntimeEvent.HOST_HEARTBEAT_OK)
                    }
                } catch (e: SecurityException) {
                    Log.e(LOG, "Host runtime policy rejected", e)
                    shutdown("stopped", "runtime_policy_rejected")
                    break
                } catch (e: Exception) {
                    if (heartbeatFailed.compareAndSet(false, true)) {
                        RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.WARN, RuntimeEvent.HOST_HEARTBEAT_FAILED)
                    }
                    if (running.get()) Log.w(LOG, "Heartbeat failed: ${e.message}")
                }
                sleepWhileRunning(15_000)
            }
        }
    }

    private fun awaitNativeRPC() {
        repeat(60) {
            if (!running.get()) error("Guest stopped")
            try {
                android.net.LocalSocket().use { it.connect(android.net.LocalSocketAddress(rpcSocket,android.net.LocalSocketAddress.Namespace.FILESYSTEM)) }
                return
            } catch (_: Exception) { sleepWhileRunning(200) }
        }
        error("Native Android GGML RPC server did not start on loopback")
    }

    private fun sendHeartbeat(endpoint: String, node: String, token: String,
                              name: String, mode: String, ssl: SSLContext, cert: ByteArray) {
        val memory = ActivityManager.MemoryInfo()
        (getSystemService(ACTIVITY_SERVICE) as ActivityManager).getMemoryInfo(memory)
        // Address space on ARMv7 is smaller even on devices with more physical RAM.
        val available = if (!Process.is64Bit()) {
            minOf(memory.availMem, 2L * 1024 * 1024 * 1024)
        } else memory.availMem
        // Android's low-memory threshold varies by device/ROM. Keep it
        // reserved even when a smaller user reserve was configured.
        val configuredReserve = getSharedPreferences("nodexlm", MODE_PRIVATE)
            .getInt("rpc_memory_reserve_mib", 0)
        val effectiveReserve = GuestResourceBudget.reserveBytes(configuredReserve, memory.totalMem, memory.threshold)
        val power = getSystemService(POWER_SERVICE) as PowerManager
        val battery = getSystemService(BATTERY_SERVICE) as BatteryManager
        val percent = battery.getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY)
        val batteryStatus = registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
            ?.getIntExtra(BatteryManager.EXTRA_STATUS, -1) ?: -1
        val charging = batteryStatus == BatteryManager.BATTERY_STATUS_CHARGING ||
            batteryStatus == BatteryManager.BATTERY_STATUS_FULL
        // Advertise the native device order, not requested mode: Auto can
        // fall back from Vulkan to CPU after backend initialization.
        val trellis = runtimeEngine == "trellis"
        val kitt = kittWorker
        val selected = when {
            kitt != null -> if (kitt.placement.backend == "vulkan") "vulkan" else "cpu"
            trellis -> "cpu"
            else -> NativeRpc.selectedBackends()
        }
        val rpcDevices = if (kitt != null && !kitt.ready) JSONArray() else when (selected) {
            "cpu-vulkan" -> JSONArray().put("gpu").put("cpu")
            "vulkan" -> JSONArray().put("gpu")
            "cpu" -> JSONArray().put("cpu")
            else -> JSONArray()
        }
        val device = JSONObject()
            .put("build_commit", BuildConfig.NODEX_BUILD_COMMIT)
            .put("app_version", BuildConfig.VERSION_NAME)
            .put("status", if (draining.get()) "draining" else "online")
            .put("unavailable_reason", if (draining.get()) drainReason else "")
            .put("name", name.take(80))
            .put("platform", "android")
            .put("architecture", if (Process.is64Bit()) "arm64-v8a" else "armeabi-v7a")
            .put("cpu_count", Runtime.getRuntime().availableProcessors())
            .put("peer_pub_key", PeerModelCache.publicKeyHex(this))
            .put("ram_bytes", memory.totalMem)
            .put("ram_used_bytes", (memory.totalMem - memory.availMem).coerceAtLeast(0L))
            // Physical RAM is still available when compute is GPU-only;
            // disabling CPU does not make physical memory disappear.
            .put("available_ram_bytes", available)
            .put("max_contribution_bytes", getSharedPreferences("nodexlm", MODE_PRIVATE)
                .getInt("rpc_max_contribution_mib", 0).coerceIn(0, 65536).toLong() * 1024L * 1024L)
            .put("memory_reserve_bytes", effectiveReserve)
            .put("thermal_status", power.currentThermalStatus)
            .put("charging", charging)
            // Only expose GPU memory when this worker allows Vulkan offload.
            // A CPU-only Guest must not make the Host allocate layers to GPU.
            // Only announce devices that survived native backend init. In
            // auto mode a failed Vulkan probe must not report a GPU to Host.
            .put("gpus", if (!selected.contains("vulkan")) JSONArray() else try {
                val gpus = JSONObject(NativeRpc.inspect()).optJSONArray("gpus") ?: JSONArray()
                for (i in 0 until gpus.length()) {
                    val gpu = gpus.optJSONObject(i) ?: continue
                    // Vulkan heap counters on Android refer to shared physical RAM.
                    gpu.put("memory_type", "shared")
                    val total = gpu.optLong("vram_bytes", 0L)
                    val free = gpu.optLong("free_vram_bytes", -1L)
                    if (total > 0L && free >= 0L && free <= total) {
                        gpu.put("vram_used_bytes", total - free)
                    }
                    // Vulkan does not expose measured engine busy percentage here.
                }
                gpus
            } catch (e: Exception) {
                Log.w(LOG, "Vulkan metrics unavailable", e)
                JSONArray()
            })
            .put("runtime", JSONObject()
                .put("engine", if (kitt != null) "kitt-inference" else "ggml-rpc-" + selected)
                .put("rpc_devices", rpcDevices)
                .put("version", if (kitt != null) KittAndroidWorker.RELEASE else if (trellis) TrellisAndroidWorker.RELEASE else NativeRpc.VERSION)
                .put("rpc_source_commit", if (kitt != null) KittAndroidWorker.SOURCE else if (trellis) TrellisAndroidWorker.SOURCE else BuildConfig.LLAMA_SOURCE_COMMIT)
                .put("rpc_protocol_major", if (kitt != null) KittAndroidWorker.RPC_MAJOR else if (trellis) 10 else BuildConfig.LLAMA_RPC_MAJOR)
                .put("rpc_protocol_minor", if (kitt != null || trellis) 0 else BuildConfig.LLAMA_RPC_MINOR)
                .put("rpc_protocol_patch", if (kitt != null) 0 else if (trellis) 3 else BuildConfig.LLAMA_RPC_PATCH)
                .put("trellis_android_candidate", TrellisAndroidWorker.available(this))
                .put("kitt_rpc_android_candidate", KittAndroidWorker.available(this))
                .apply {
                    if (KittAndroidWorker.vulkanCandidate(this, mode)) {
                        KittAndroidWorker.scopedGPURevision().takeIf { it.isNotEmpty() }
                            ?.let { put("kitt_gpu_scoped_stage_v1", it) }
                    }
                }
                .apply { if (kittThreads > 0) put("kitt_cpu_threads", kittThreads) }
                .put("kitt_rpc_cpu_candidate", KittAndroidWorker.cpuCandidate(this, mode))
                .put("kitt_rpc_vulkan_candidate", KittAndroidWorker.vulkanCandidate(this, mode))
                .put("kitt_backend", if (kitt?.ready == true) kitt.placement.backend else "")
                .put("kitt_model_sha256", if (kitt?.ready == true) kitt.placement.digest else "")
                .put("installed", kitt == null || kitt.ready)
                .put("benchmark", kitt == null)
                .put("reconnect_failures", if (rustStarted) NativeRustRpc.failures() else 0L)
                .put("rpc_ready", false))
        if (percent in 0..100) device.put("battery_percent", percent)
        if (Build.VERSION.SDK_INT >= 30) {
            // Thermal headroom is optional and some OEM services fail this
            // query. Never lose a valid heartbeat because telemetry failed.
            // Android limits polling; heartbeats are 15 seconds apart.
            val headroom = try {
                power.getThermalHeadroom(10)
            } catch (e: RuntimeException) {
                if (thermalHeadroomWarningLogged.compareAndSet(false, true)) {
                    Log.w(LOG, "Thermal headroom unsupported by this ROM; omitting metric", e)
                }
                Float.NaN
            }
            if (headroom.isFinite() && headroom >= 0f && headroom <= 10f) {
                device.put("thermal_headroom", headroom.toDouble())
            }
        }
        cpuSampler.sample()?.let { device.put("cpu_usage_percent", it) }
        val connection = java.net.URL(endpoint.trimEnd('/') + "/v1/nodes/heartbeat")
            .openConnection() as HttpsURLConnection
        connection.sslSocketFactory = ssl.socketFactory
        connection.hostnameVerifier = javax.net.ssl.HostnameVerifier { _, session ->
            PinnedHostTls.verify(session, cert)
        }
        connection.requestMethod = "POST"
        connection.instanceFollowRedirects = false
        connection.connectTimeout = 7000
        connection.readTimeout = 7000
        connection.doOutput = true
        connection.setRequestProperty("Content-Type", "application/json")
        connection.setRequestProperty("Authorization", "Bearer $token")
        connection.setRequestProperty("X-Nodex-Node", node)
        try {
            val start = android.os.SystemClock.elapsedRealtime()
            connection.outputStream.use { it.write(device.toString().toByteArray(Charsets.UTF_8)) }
            check(connection.responseCode == 200) { "Host heartbeat HTTP ${connection.responseCode}" }
            val elapsed = android.os.SystemClock.elapsedRealtime()
            if (adaptiveWifi) synchronized(wifiGuard) {
                wifiPolicy.observe(elapsed,connection.getHeaderField("X-Nodex-RPC-RTT")?.toDoubleOrNull(),
                    connection.getHeaderField("X-Nodex-RPC-Jitter")?.toDoubleOrNull(),(elapsed-start).toDouble())
            }
            val response = connection.inputStream.use { HostRuntimePolicy.readBounded(it) }
            val directive = JSONObject(response)
            val engine = HostRuntimePolicy.verifyResponse(this, node, directive, mode)
            if (directive.optBoolean("update_required", false)) {
                HostManagedUpdate.tick(this, directive, activeClaims() == 0L)
            } else if ((engine != runtimeEngine || (engine == "kitt-inference" &&
                kittWorker?.placement?.same(KittPlacement.parse(directive.getJSONObject("verified_kitt_policy"))) != true)) && running.get()) {
                // The signed Host transition removes old tunnels before
                // admitting the new ABI. Do not share native symbols or
                // reuse tensors across the two revisions.
                shutdown("stopped", "runtime_switch", restart = true)
            } else if (engine == "kitt-inference") {
                kittLastPolicy = android.os.SystemClock.elapsedRealtime()
            }
        } finally { connection.disconnect() }
    }

    private fun recordGuestEvent(state: String, reason: String = "") {
        try { RpcGuestDiagnostics.record(this, state, reason) }
        catch (e: Exception) { Log.w(LOG, "Cannot persist sanitized RPC Guest state", e) }
        val event = when (state) {
            "starting" -> RuntimeEvent.GUEST_START
            "ready" -> if (reason == "cooled") RuntimeEvent.GUEST_RECOVERED else RuntimeEvent.GUEST_READY
            "draining" -> when (reason) {
                "thermal" -> RuntimeEvent.GUEST_DRAIN_THERMAL
                "memory" -> RuntimeEvent.GUEST_DRAIN_MEMORY
                "battery", "charging" -> RuntimeEvent.GUEST_DRAIN_POWER
                else -> RuntimeEvent.GUEST_DRAIN_POLICY
            }
            "failed" -> RuntimeEvent.GUEST_FAILED
            else -> RuntimeEvent.GUEST_STOP
        }
        val level = when (state) {
            "failed" -> RuntimeLevel.ERROR
            "draining" -> RuntimeLevel.WARN
            else -> RuntimeLevel.INFO
        }
        RuntimeLogs.append(this, RuntimeRole.GUEST, level, event)
    }

    private fun shutdown(state: String = "stopped", reason: String = "service", restart: Boolean = false) {
        if (!stopping.compareAndSet(false, true)) return
        recordGuestEvent(state, reason)
        running.set(false)
        stopSignal.countDown()
        if (rustStarted) runCatching { NativeRustRpc.stop() }
        synchronized(wifiGuard) {
            try { if (wifiLock?.isHeld == true) wifiLock?.release() } catch (_: Exception) {}
            wifiLock = null
        }
        try { if (cpuLock?.isHeld == true) cpuLock?.release() } catch (_: Exception) {}
        if (!restart) {
            try { stopForeground(STOP_FOREGROUND_REMOVE) } catch (_: Exception) {}
            stopSelf()
        }
        // Join after closing transport sockets. The isolated process remains
        // a bounded fallback for a stalled native graph or Vulkan driver.
        thread(name = "nodexlm-rpc-exit", isDaemon = true) {
            runCatching { kittWorker?.close() }
            trellisWorker?.close()
            if (nativeStarted) {
                val joined = runCatching { NativeRpc.stopAndJoin(1500) }.getOrDefault(false)
                Log.i(LOG, "Native RPC cooperative shutdown completed=$joined")
            }
            Process.killProcess(Process.myPid())
        }
    }

    override fun onDestroy() {
        shutdown()
        super.onDestroy()
    }
}
