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
import android.net.ConnectivityManager
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.os.Process
import android.util.Log
import org.json.JSONArray
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.File
import java.net.HttpURLConnection
import java.net.InetSocketAddress
import java.net.Socket
import java.net.URI
import java.security.KeyStore
import java.security.cert.CertificateFactory
import java.util.Collections
import java.util.concurrent.ThreadLocalRandom
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicBoolean
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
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
        const val EXTRA_RUST_TRANSPORT = "rust_transport"
        const val EXTRA_EFFICIENT_CORES = "efficient_cores"
        const val EXTRA_COMPRESSION = "rpc_compression"
        const val EXTRA_CPU_AFFINITY = "rpc_cpu_affinity"
        const val EXTRA_WEIGHT_CACHE = "rpc_weight_cache"
        private const val CHANNEL = "nodexlm_rpc_guest"
        private const val LOG = "NodexLM-RpcGuest"

        private const val MAX_TUNNELS = 8
    }

    private lateinit var rpcSocket: String
    private val localSockets = Collections.synchronizedSet(mutableSetOf<android.net.LocalSocket>())
    private lateinit var energyPolicy: EnergyPolicy
    private val reconnectFailures=AtomicLong()
    private val heartbeatFailed = AtomicBoolean(false)
    private val offlineLogged = AtomicBoolean(false)
    private val lastHeartbeatLog = AtomicLong(0L)
    // A single shared daemon handles diagnostics for claimed (not idle) tunnels.
    private val diagnostics = ScheduledThreadPoolExecutor(1) { task ->
        Thread(task, "nodexlm-rpc-watchdog").apply { isDaemon = true }
    }.apply { removeOnCancelPolicy = true }
    private val running = AtomicBoolean(false)
    private val stopSignal = java.util.concurrent.CountDownLatch(1)
    private val tunnelPool = RpcTunnelBudget(MAX_TUNNELS)
    @Volatile private var expandTunnels: (() -> Unit)? = null
    @Volatile private var rustStarted = false
    @Volatile private var nativeStarted = false
    @Volatile private var trellisWorker: TrellisAndroidWorker? = null
    @Volatile private var runtimeEngine = "llama.cpp"
    private fun activeClaims(): Long = if (rustStarted) NativeRustRpc.claimed() else claimedNativeRelays.get()
    private val stopping = AtomicBoolean(false)
    private val draining = AtomicBoolean(false)
    @Volatile private var drainReason = ""
    @Volatile private var drainStartedMs = 0L
    private val claimedNativeRelays = AtomicLong()
    private val thermalRecovery = ThermalRecovery()
    private val thermalHeadroomWarningLogged = AtomicBoolean(false)
    private val cpuSampler = CpuUsageSampler()
    private val sockets = Collections.synchronizedSet(mutableSetOf<Socket>())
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
        val useRust = BuildConfig.RUST_RPC_ENABLED && intent.getBooleanExtra(EXTRA_RUST_TRANSPORT, false)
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
        val host = parsed.host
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
                while (running.get()) {
                    val directive = HostRuntimePolicy.preflight(this, endpoint, node, token, name, cert)
                    if (!directive.optBoolean("update_required", false)) {
                        runtimeEngine = directive.getString("verified_engine")
                        break
                    }
                    HostManagedUpdate.tick(this, directive, true)
                    sleepWhileRunning(15_000L)
                }
                check(running.get()) { "Guest stopped" }
                check(checkThermalsAndBattery() == null) {
                    "RPC Guest cannot start outside its thermal/energy/memory policy"
                }
                val cores = Runtime.getRuntime().availableProcessors().coerceAtLeast(1)
                val requestedThreads = energy.getInt("rpc_threads", 0)
                val threads = if (requestedThreads == 0) {
                    if (runtimeEngine == "trellis") (cores / 2).coerceIn(1, 8) else NativeRpc.recommendedThreads(cores)
                } else requestedThreads.coerceIn(1, minOf(8, cores))
                if (runtimeEngine == "trellis") {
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
                Log.i(LOG, "Native GGML RPC socket ready; engine=$runtimeEngine, requested=$mode, selected=${if (trellisWorker != null) "cpu" else NativeRpc.selectedBackends()}, threads=$threads")
                // Publish the actual initialized topology before opening tunnels.
                sendHeartbeat(endpoint, node, token, name, mode, sslContext, cert)
                if (!running.get()) return@thread
                // Share measured Vulkan heap counters; on mobile GPUs memory can
                // be shared with RAM and must never be counted twice by the Host.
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
                // The Trellis Host negotiates deflate-v1 automatically.
                // Its explicit disable switch still selects the raw marker.
                val useCompression = runtimeEngine == "trellis" ||
                    intent.getBooleanExtra(EXTRA_COMPRESSION, false)
                if (useRust) {
                    check(running.get()) { "Guest stopped" }
                    val error = NativeRustRpc.start(host, port, node, token, cert, rpcSocket,
                        intent.getBooleanExtra(EXTRA_EFFICIENT_CORES, false),
                        useCompression)
                    check(error.isEmpty()) { error }
                    rustStarted = true
                    Log.i(LOG, "Experimental Rust RPC transport selected")
                } else {
                fun startTunnel(slot: Int) {
                    thread(name = "nodexlm-rpc-tunnel-$slot", isDaemon = true) {
                        var backoff = 1000L
                        while (running.get()) {
                            if (draining.get()) {
                                sleepWhileRunning(1_000L)
                                continue
                            }
                            // Avoid a TLS reconnect storm while offline. Preserve
                            // pinned identity when the active network changes.
                            val connectivity = getSystemService(CONNECTIVITY_SERVICE) as ConnectivityManager
                            if (connectivity.activeNetwork == null) {
                                if (offlineLogged.compareAndSet(false, true)) {
                                    RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.WARN, RuntimeEvent.HOST_NET_OFFLINE)
                                }
                                sleepWhileRunning(2_000L)
                                continue
                            }
                            offlineLogged.set(false)
                            var retryCeiling = 10_000L
                            var failed = false
                            try {
                                connectAndRelay(slot, host, port, node, token, sslContext,
                                    useCompression)
                                backoff = 1000L
                            } catch (e: SecurityException) {
                                Log.e(LOG, "RPC Host rejected credentials; stopping Guest", e)
                                RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.ERROR, RuntimeEvent.HOST_AUTH_FAILED)
                                shutdown()
                                break
                            } catch (e: Exception) {
                                failed = true
                                val failures = reconnectFailures.incrementAndGet()
                                if (failures == 1L || failures % 10L == 0L) {
                                    RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.WARN, RuntimeEvent.HOST_RETRY, failures)
                                }
                                // Saturated Host relays need slower retries, not
                                // eight synchronized attempts every second.
                                if (e.message?.contains(" 503 ") == true) retryCeiling = 30_000L
                                if (running.get()) Log.w(LOG, "RPC tunnel $slot: ${e.message}")
                            }
                            val jitter = ThreadLocalRandom.current().nextLong(0L, (backoff / 4).coerceAtLeast(250L) + 1L)
                            sleepWhileRunning(backoff + jitter)
                            if (failed) backoff = (backoff * 2).coerceAtMost(retryCeiling)
                        }
                    }
                }
                // Keep two standby relays; expand up to the Host's existing limit
                // only when claimed streams require more. Never close a live relay.
                expandTunnels = {
                    tunnelPool.grow(claimedNativeRelays.get()).forEach(::startTunnel)
                }
                expandTunnels?.invoke()
                }
                // After startup the detached GGML thread may still exit.
                // Do not keep publishing heartbeat or reconnecting to a dead worker.
                while (running.get()) {
                    check(trellisWorker?.isAlive() ?: NativeRpc.isRunning()) { "Native GGML RPC server exited unexpectedly" }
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
                            expandTunnels?.invoke()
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
                val stopReason = if (reason == getString(R.string.energy_thermal)) "thermal_severe" else "runtime"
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
        val selected = if (trellis) "cpu" else NativeRpc.selectedBackends()
        val rpcDevices = when (selected) {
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
                .put("engine", "ggml-rpc-" + selected)
                .put("rpc_devices", rpcDevices)
                .put("version", if (trellis) TrellisAndroidWorker.RELEASE else NativeRpc.VERSION)
                .put("rpc_source_commit", if (trellis) TrellisAndroidWorker.SOURCE else BuildConfig.LLAMA_SOURCE_COMMIT)
                .put("rpc_protocol_major", if (trellis) 10 else BuildConfig.LLAMA_RPC_MAJOR)
                .put("rpc_protocol_minor", if (trellis) 0 else BuildConfig.LLAMA_RPC_MINOR)
                .put("rpc_protocol_patch", if (trellis) 3 else BuildConfig.LLAMA_RPC_PATCH)
                .put("trellis_android_candidate", TrellisAndroidWorker.available(this))
                .put("installed", true)
                .put("benchmark", true)
                .put("reconnect_failures", if (rustStarted) NativeRustRpc.failures() else reconnectFailures.get())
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
            val engine = HostRuntimePolicy.verifyResponse(this, node, directive)
            if (directive.optBoolean("update_required", false)) {
                HostManagedUpdate.tick(this, directive, activeClaims() == 0L)
            } else if (engine != runtimeEngine && running.get()) {
                // The signed Host transition removes old tunnels before
                // admitting the new ABI. Do not share native symbols or
                // reuse tensors across the two revisions.
                shutdown("stopped", "runtime_switch", restart = true)
            }
        } finally { connection.disconnect() }
    }

    private fun <T : Socket> track(socket: T): T {
        sockets.add(socket)
        return socket
    }

    // LocalSocketImpl.close() only calls Os.close(fd) without shutdown(); on
    // Linux AF_UNIX a blocked read() keeps the kernel file open so single-client
    // ggml-rpc never sees EOF and hangs the next connection.
    private fun shutdownLocalSocket(socket: android.net.LocalSocket) {
        try { socket.shutdownOutput() } catch (_: Exception) { }
        try { socket.shutdownInput() } catch (_: Exception) { }
    }

    private fun closeLocalSocket(socket: android.net.LocalSocket) {
        shutdownLocalSocket(socket)
        try { socket.close() } catch (_: Exception) { }
    }

    private fun readStatus(input: java.io.InputStream): String {
        val result = ByteArrayOutputStream()
        var trailer = 0
        while (result.size() < 8192) {
            val next = input.read()
            if (next < 0) error("Host closed CONNECT")
            result.write(next)
            // Track CRLFCRLF without repeatedly copying the entire header buffer.
            trailer = (trailer shl 8) or next
            if (result.size() >= 4 && trailer == 0x0D0A0D0A) {
                return result.toString(Charsets.US_ASCII.name()).lineSequence().first()
            }
        }
        error("Oversized CONNECT response")
    }

    private fun connectAndRelay(slot: Int, host: String, port: Int, node: String,
                                token: String, ssl: SSLContext, compression: Boolean) {
        // Keep the concrete SSLSocket type: the generic socket tracker returns
        // Socket and would erase SSL parameters/handshake APIs at compile time.
        val remote = ssl.socketFactory.createSocket() as SSLSocket
        track(remote)
        try {
            remote.keepAlive = true
            // GGML RPC decode is round-trip latency sensitive: small control
            // frames must not wait for Nagle/delayed-ACK on Android TLS.
            // This is especially important for CPU-only and Wi-Fi Guests.
            remote.tcpNoDelay = true
            remote.connect(InetSocketAddress(host, port), 7000)
            remote.soTimeout = 10_000
            val params = remote.sslParameters
            // Paired certificate pin is verified in PinnedHostTls.
            // Do not require the original IP in the self-signed SAN.
            params.endpointIdentificationAlgorithm = null
            try {
                // The native relay uses HTTP/1.1 CONNECT. Some older OEM
                // TLS providers lack ALPN; with no ALPN HTTP/1.1 is the fallback.
                params.applicationProtocols = arrayOf("http/1.1")
            } catch (e: UnsupportedOperationException) {
                Log.w(LOG, "TLS provider has no ALPN support; using HTTP/1.1 without ALPN", e)
            }
            remote.sslParameters = params
            remote.startHandshake()
            val negotiated = try { remote.applicationProtocol } catch (e: UnsupportedOperationException) {
                Log.w(LOG, "TLS provider cannot report ALPN protocol; using HTTP/1.1", e)
                null
            }
            check(negotiated.isNullOrEmpty() || negotiated == "http/1.1") {
                "RPC requires HTTP/1.1; Host negotiated $negotiated"
            }
            // The RPC binary stream is not exposed until the Host returns 200
            // and signals with a single byte that an authenticated relay is ready.
            val request = "CONNECT /v1/nodes/rpc/tunnel HTTP/1.1\r\n" +
                "Host: $host:$port\r\n" +
                "Authorization: Bearer $token\r\n" +
                "X-Nodex-Node: $node\r\n" +
                "X-Nodex-RPC-Capabilities: directional-v1" +
                (if (compression) ",deflate-v1" else "") + "\r\n\r\n"
            remote.outputStream.write(request.toByteArray(Charsets.US_ASCII))
            remote.outputStream.flush()
            val status = readStatus(remote.inputStream)
            if (status.contains(" 401 ") || status.contains(" 403 ")) {
                throw SecurityException("Host denied authenticated RPC tunnel: ${status.take(80)}")
            }
            check(status.startsWith("HTTP/1.1 200 ") || status.startsWith("HTTP/1.0 200 ")) {
                "Host denied RPC tunnel: ${status.take(120)}"
            }
            remote.soTimeout = 0
            val marker = remote.inputStream.read()
            if (marker == 2 || marker == 3) {
                remote.soTimeout = 15_000
                val input = java.io.DataInputStream(remote.inputStream)
                repeat(2) {
                    val length = input.readInt()
                    require(length in 1..(1 shl 20)) { "Invalid benchmark length" }
                    val buffer = ByteArray(16 * 1024)
                    var remaining = length
                    while (remaining > 0) {
                        val n = input.read(buffer, 0, minOf(remaining, buffer.size))
                        check(n > 0) { "Incomplete benchmark" }
                        remote.outputStream.write(buffer, 0, n)
                        remaining -= n
                    }
                    remote.outputStream.flush()
                }
                if (marker == 3) RpcFrameCodec.directional(input, remote.outputStream)
                return
            }
            check(marker == 1 || (marker == 4 && compression)) { "Missing Host RPC relay marker" }
            claimedNativeRelays.incrementAndGet()
            try {
            if (running.get() && !draining.get()) expandTunnels?.invoke()
            RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.INFO, RuntimeEvent.HOST_TUNNEL_CLAIMED, slot.toLong())
            Log.i(LOG, "RPC tunnel $slot claimed by Host; opening private native RPC socket")
            val local = android.net.LocalSocket()
            localSockets.add(local)
            try {
                local.connect(android.net.LocalSocketAddress(rpcSocket,android.net.LocalSocketAddress.Namespace.FILESYSTEM))
                runCatching {
                    local.sendBufferSize = 256 * 1024
                    local.receiveBufferSize = 256 * 1024
                }
                RuntimeLogs.append(this, RuntimeRole.GUEST, RuntimeLevel.INFO, RuntimeEvent.HOST_NATIVE_CONNECTED, slot.toLong())
                Log.i(LOG, "RPC tunnel $slot connected to native GGML RPC server")
                val toNative = AtomicLong(0)
                val fromNative = AtomicLong(0)
                val activatedAt = android.os.SystemClock.elapsedRealtime()
                // This timer observes only claimed RPC sessions. It never blocks,
                // disconnects, or retries a legitimate slow model initialization.
                // Report the actual first request/response bytes so a stuck HELLO
                // can be distinguished from TLS CONNECT and an idle tunnel.
                val watchdog = diagnostics.scheduleAtFixedRate({
                    val sent = toNative.get()
                    val received = fromNative.get()
                    if (running.get() && sent > 0L && received == 0L) {
                        Log.w(LOG, "RPC tunnel $slot: native server has not replied " +
                            "after ${(android.os.SystemClock.elapsedRealtime() - activatedAt) / 1000}s; " +
                            "host_to_native_bytes=$sent, native_to_host_bytes=$received")
                    }
                }, 20L, 30L, TimeUnit.SECONDS)
                try {
                    val sender = thread(name = "nodexlm-rpc-stream-up-$slot", isDaemon = true) {
                        try {
                            val input = local.getInputStream()
                            val output = remote.outputStream
                            val buffer = ByteArray(128 * 1024)
                            val framed = if (marker == 4) RpcFrameCodec.Writer(output) else null
                            try {
                            while (running.get()) {
                                val n = input.read(buffer)
                                if (n < 0) break
                                if (n == 0) continue
                                if (framed != null) framed.write(buffer, n) else output.write(buffer, 0, n)
                                if (fromNative.getAndAdd(n.toLong()) == 0L) {
                                    RuntimeLogs.append(this, RuntimeRole.GUEST, RuntimeLevel.INFO, RuntimeEvent.HOST_FIRST_RESPONSE, slot.toLong())
                                    Log.i(LOG, "RPC tunnel $slot received first native response ($n bytes)")
                                }
                            }
                            } finally { framed?.close() }
                        } catch (e: Exception) {
                            if (running.get()) Log.w(LOG, "RPC tunnel $slot native->Host relay failed", e)
                        } finally {
                            try { remote.close() } catch (_: Exception) { }
                        }
                    }
                    try {
                        val input = remote.inputStream
                        val output = local.getOutputStream()
                        val buffer = ByteArray(128 * 1024)
                        val framed = if (marker == 4) RpcFrameCodec.Reader(input) else null
                        try {
                        while (running.get()) {
                            val n = framed?.read(buffer) ?: input.read(buffer)
                            if (n < 0) break
                            if (n == 0) continue
                            output.write(buffer, 0, n)
                            if (toNative.getAndAdd(n.toLong()) == 0L) {
                                RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.INFO, RuntimeEvent.HOST_FIRST_REQUEST, slot.toLong())
                                Log.i(LOG, "RPC tunnel $slot delivered first Host request to native server ($n bytes)")
                            }
                        }
                        } finally { framed?.close() }
                    } catch (e: Exception) {
                        if (running.get()) Log.w(LOG, "RPC tunnel $slot Host->native relay failed", e)
                    } finally {
                        shutdownLocalSocket(local)
                        try { remote.close() } catch (_: Exception) { }
                        sender.join(1000)
                    }
                } finally {
                    watchdog.cancel(false)
                    val sent = toNative.get()
                    val received = fromNative.get()
                    if (sent > 0L || received > 0L) {
                        RuntimeLogs.append(this, RuntimeRole.HOST, RuntimeLevel.INFO, RuntimeEvent.HOST_TUNNEL_CLOSED, slot.toLong())
                        Log.i(LOG, "RPC tunnel $slot closed; host_to_native_bytes=$sent, native_to_host_bytes=$received")
                    }
                }
            } finally {
                localSockets.remove(local)
                closeLocalSocket(local)
            }
            } finally {
                claimedNativeRelays.decrementAndGet()
            }
        } finally {
            sockets.remove(remote)
            try { remote.close() } catch (_: Exception) {}
        }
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
        diagnostics.shutdownNow()
        running.set(false)
        stopSignal.countDown()
        expandTunnels = null
        if (rustStarted) runCatching { NativeRustRpc.stop() }
        synchronized(localSockets){localSockets.forEach { closeLocalSocket(it) };localSockets.clear()}
        synchronized(sockets) {
            sockets.forEach { try { it.close() } catch (_: Exception) {} }
            sockets.clear()
        }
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
