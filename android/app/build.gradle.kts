plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}
val trellisEnabled = providers.gradleProperty("nodexTrellis").map { it == "true" }.orElse(false).get()
val trellisCandidate = layout.buildDirectory.dir("generated/trellisCandidate")
val trellisOutput = layout.buildDirectory.dir("generated/trellis/jniLibs")
val hostEnabled = providers.gradleProperty("nodexHost").map { it == "true" }.orElse(false).get()
val hostOutput = layout.buildDirectory.dir("generated/androidHost/jniLibs")
val liteRTEnabled = providers.gradleProperty("nodexLiteRT").map { it == "true" }.orElse(false).get()
val rustRpcEnabled = providers.gradleProperty("nodexRustRpc").map { it == "true" }.orElse(true).get()
val kleidiAiEnabled = providers.gradleProperty("nodexKleidiAi").map { it == "true" }.orElse(true).get()
val rustRpcOutput = layout.buildDirectory.dir("generated/rustRpc/jniLibs")
// KITT remains a separate native executable. ARMv7 APK installs continue
// to use stock; only arm64 receives the KITT stage candidate.
val kittEnabled = providers.gradleProperty("nodexKitt").map { it == "true" }.orElse(rustRpcEnabled).get()
require(!kittEnabled || rustRpcEnabled) { "KITT Android requires the authenticated Rust relay" }
val kittOutput = layout.buildDirectory.dir("generated/kitt/jniLibs")
val kittAssets = layout.buildDirectory.dir("generated/kitt/assets")
val kittPinFile = file("../../internal/kittruntime/runtime.go")
val kittPin = if (kittEnabled) kittPinFile.readText() else ""
val kittSourceCommit = if (kittEnabled) {
    Regex("""SourceCommit\s*=\s*"([0-9a-f]{40})" """.trim()).find(kittPin)?.groupValues?.get(1)
        ?: error("Missing KITT source pin in kittruntime")
} else ""
val kittVersion = if (kittEnabled) {
    Regex("""Version\s*=\s*"([0-9]+\.[0-9]+\.[0-9]+)" """.trim()).find(kittPin)?.groupValues?.get(1)
        ?: error("Missing KITT version in kittruntime")
} else ""
val kittGPUScopedStageRevision = if (kittEnabled) {
    Regex("""GPUScopedStageV1Revision\s*=\s*"([0-9a-f]{40})" """.trim()).find(kittPin)?.groupValues?.get(1)
        ?.takeIf { it == kittSourceCommit }.orEmpty()
} else ""
val kittRpcMajor = if (kittEnabled) {
    Regex("""RPCMajor\s*=\s*([0-9]+)""").find(kittPin)?.groupValues?.get(1)?.toInt()
        ?: error("Missing KITT RPC major in kittruntime")
} else 0

val llamaRevision = groovy.json.JsonSlurper().parse(file("../../internal/llamaruntime/revision.json")) as Map<*, *>
val signingCertSha256 = file("../signing-certificate.sha256").readText().trim().lowercase().also {
    require(Regex("^[0-9a-f]{64}$").matches(it)) { "Invalid android/signing-certificate.sha256" }
}
val releaseKeystore = System.getenv("NODEXLM_ANDROID_KEYSTORE_FILE")
val releaseStorePassword = System.getenv("NODEXLM_ANDROID_STORE_PASSWORD")
val releaseKeyAlias = System.getenv("NODEXLM_ANDROID_KEY_ALIAS")
val releaseKeyPassword = System.getenv("NODEXLM_ANDROID_KEY_PASSWORD")
val hasReleaseSigning = listOf(
    releaseKeystore, releaseStorePassword, releaseKeyAlias, releaseKeyPassword
).all { !it.isNullOrBlank() }

android {
    buildFeatures { buildConfig = true }
    namespace = "dev.nodexlm.app"
    compileSdk = 35
    ndkVersion = "27.2.12479018"
    defaultConfig {
        buildConfigField("boolean", "KITT_ANDROID_ENABLED", kittEnabled.toString())
        buildConfigField("String", "KITT_GPU_SCOPED_STAGE_V1", "\"$kittGPUScopedStageRevision\"")
        buildConfigField("String", "KITT_SOURCE_COMMIT", "\"$kittSourceCommit\"")
        buildConfigField("String", "KITT_VERSION", "\"$kittVersion\"")
        buildConfigField("int", "KITT_RPC_MAJOR", kittRpcMajor.toString())
        buildConfigField("boolean", "TRELLIS_ANDROID_ENABLED", trellisEnabled.toString())
        buildConfigField("boolean", "RUST_RPC_ENABLED", rustRpcEnabled.toString())
        buildConfigField("boolean", "LITERT_ENABLED", liteRTEnabled.toString())
        buildConfigField("boolean", "HOST_ENABLED", hostEnabled.toString())
        buildConfigField("String", "LLAMA_VERSION", "\"${llamaRevision["version"]}\"")
        buildConfigField("String", "LLAMA_SOURCE_COMMIT", "\"${llamaRevision["commit"]}\"")
        buildConfigField("String", "LLAMA_RPC_RELEASE", "\"${llamaRevision["rpc_release"]}\"")
        val buildCommit = System.getenv("GITHUB_SHA")?.takeIf { Regex("[0-9a-f]{40}").matches(it) } ?: ""
        buildConfigField("String", "NODEX_BUILD_COMMIT", "\"$buildCommit\"")
        manifestPlaceholders["nodexBuildCommit"] = buildCommit.ifBlank { "development" }
        buildConfigField("int", "LLAMA_RPC_MAJOR", llamaRevision["rpc_protocol_major"].toString())
        buildConfigField("int", "LLAMA_RPC_MINOR", llamaRevision["rpc_protocol_minor"].toString())
        buildConfigField("int", "LLAMA_RPC_PATCH", llamaRevision["rpc_protocol_patch"].toString())
        buildConfigField("String", "PERMANENT_SIGNING_CERT_SHA256", "\"$signingCertSha256\"")
        applicationId = "dev.nodexlm.app"
        minSdk = 29 // Android 10 (API 29) and newer
        targetSdk = 35
        versionCode = providers.gradleProperty("nodexVersionCode").orNull?.toIntOrNull() ?: 1
        versionName = providers.gradleProperty("nodexVersionName").orNull ?: "0.1.0-alpha"
        // Both common smartphone ABIs: 32-bit Android 10 and 64-bit Android 10+.
        // Android loads only its matching library from the universal APK.
        ndk { abiFilters += if (liteRTEnabled || hostEnabled) listOf("arm64-v8a") else listOf("armeabi-v7a", "arm64-v8a") }
        externalNativeBuild { cmake { arguments += listOf("-DANDROID_SUPPORT_FLEXIBLE_PAGE_SIZES=ON", "-DNODEXLM_KLEIDIAI=${if (kleidiAiEnabled) "ON" else "OFF"}"); cppFlags += listOf("-std=c++17", "-O3", "-fvisibility=hidden") } }
    }
    externalNativeBuild { cmake { path = file("src/main/cpp/CMakeLists.txt") } }
    signingConfigs {
        if (hasReleaseSigning) {
            create("nodexRelease") {
                storeFile = file(requireNotNull(releaseKeystore))
                storePassword = releaseStorePassword
                keyAlias = releaseKeyAlias
                keyPassword = releaseKeyPassword
            }
        }
    }
    buildTypes {
        getByName("release") {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            if (hasReleaseSigning) signingConfig = signingConfigs.getByName("nodexRelease")
        }
    }
    compileOptions { sourceCompatibility = JavaVersion.VERSION_17; targetCompatibility = JavaVersion.VERSION_17 }
    kotlinOptions { jvmTarget = "17" }
    packaging { jniLibs {
        useLegacyPackaging = hostEnabled || trellisEnabled || kittEnabled
        if (kittEnabled) keepDebugSymbols += setOf("**/libnodexlm_kitt_worker.so")
        if (trellisEnabled) keepDebugSymbols += setOf("**/libnodexlm_trellis_worker.so", "**/libnodexlm_trellis_selftest.so")
    } }
    if (kittEnabled) {
        sourceSets.getByName("main").jniLibs.srcDir(kittOutput)
        sourceSets.getByName("main").assets.srcDir(kittAssets)
    }
    if (trellisEnabled) sourceSets.getByName("main").jniLibs.srcDir(trellisOutput)
    if (hostEnabled) sourceSets.getByName("main").jniLibs.srcDir(hostOutput)
    if (rustRpcEnabled) sourceSets.getByName("main").jniLibs.srcDir(rustRpcOutput)
    sourceSets.getByName("main").java.srcDir(if (liteRTEnabled) "src/litert/java" else "src/standard/java")
}

dependencies {
    implementation("com.journeyapps:zxing-android-embedded:4.3.0")
    implementation("com.google.zxing:core:3.5.4")
    // Lightweight Ed25519 API works on Android 10+ without relying on the
    // platform JCA provider (Ed25519 is not available on every supported API).
    implementation("org.bouncycastle:bcprov-jdk15to18:1.87")
    if (liteRTEnabled) implementation("com.google.ai.edge.litertlm:litertlm-android:0.16.1")
    // ONNX inference executes inside ComputeService; no external Ollaya server.
    implementation("com.microsoft.onnxruntime:onnxruntime-android:1.32.0")
    // Match Android JNI tokenizer and Java API versions. Both ABIs are packaged
    // by the Android variant; HF tokenizer.json is not reimplemented approximately.
    implementation("ai.djl.huggingface:tokenizers:0.40.0")
    testImplementation("junit:junit:4.13.2")
    // Real JSONObject behavior for pure Laya protocol tests on the JVM.
    testImplementation("org.json:json:20250517")
}

// DJL has not published a 16-KiB-page-aligned Android Maven AAR yet.
// Fetch the official published 0.40.0 JNI with pinned hashes. The checksum
// script caches correct bytes and does not download mutable snapshot artifacts.
val prepareDecisionTokenizerNative by tasks.registering(Exec::class) {
    commandLine(
        "python3",
        file("../../scripts/fetch-android-tokenizer.py").absolutePath,
        file("src/main/jniLibs").absolutePath
    )
}
tasks.named("preBuild") {
    dependsOn(prepareDecisionTokenizerNative)
}

if (rustRpcEnabled) {
    val buildRustRpc by tasks.registering(Exec::class) {
        inputs.dir(file("../rpc-rust/src"))
        inputs.files(file("../rpc-rust/Cargo.toml"), file("../rpc-rust/Cargo.lock"), file("../rpc-rust/build-android.sh"))
        outputs.dir(rustRpcOutput)
        commandLine("bash", file("../rpc-rust/build-android.sh").absolutePath, rustRpcOutput.get().asFile.absolutePath)
    }
    tasks.named("preBuild") { dependsOn(buildRustRpc) }
    tasks.configureEach {
        if (name.startsWith("merge") && name.endsWith("NativeLibs")) dependsOn(buildRustRpc)
        if (name.startsWith("merge") && name.endsWith("JniLibFolders")) dependsOn(buildRustRpc)
    }
}

if (hostEnabled) {
    val prepareHost by tasks.registering(Exec::class) {
        inputs.files(file("../../go.mod"), file("../../go.sum"), file("../../internal/llamaruntime/revision.json"), file("../../scripts/build-android-host.sh"))
        inputs.dir(file("../../cmd"))
        inputs.dir(file("../../internal"))
        outputs.dir(hostOutput)
        commandLine("bash", file("../../scripts/build-android-host.sh").absolutePath, hostOutput.get().asFile.absolutePath)
    }
    tasks.named("preBuild") { dependsOn(prepareHost) }
    tasks.configureEach {
        if (name.startsWith("merge") && (name.endsWith("NativeLibs") || name.endsWith("JniLibFolders"))) dependsOn(prepareHost)
    }
}

if (trellisEnabled) {
    val buildTrellisCandidate by tasks.registering(Exec::class) {
        inputs.files(
            file("../../scripts/build-android-trellis-candidate.sh"),
            file("../../internal/llamaruntime/patches/trellis-arm32-rpc-wire.patch"),
            file("../../internal/llamaruntime/patches/trellis-android-unix.patch"),
            file("../../internal/llamaruntime/testdata/trellis-rpc-tensors.cpp")
        )
        outputs.dir(trellisCandidate)
        doFirst {
            project.delete(trellisCandidate.get().asFile)
        }
        commandLine("bash", file("../../scripts/build-android-trellis-candidate.sh").absolutePath,
            trellisCandidate.get().asFile.absolutePath)
    }
    val prepareTrellis by tasks.registering(Sync::class) {
        dependsOn(buildTrellisCandidate)
        from(trellisCandidate) {
            include("*/ggml-rpc-server", "*/nodexlm-trellis-rpc-tensors")
            rename("ggml-rpc-server", "libnodexlm_trellis_worker.so")
            rename("nodexlm-trellis-rpc-tensors", "libnodexlm_trellis_selftest.so")
        }
        into(trellisOutput)
    }
    tasks.named("preBuild") { dependsOn(prepareTrellis) }
    tasks.configureEach {
        if (name.startsWith("merge") && (name.endsWith("NativeLibs") || name.endsWith("JniLibFolders"))) dependsOn(prepareTrellis)
    }
}

if (kittEnabled) {
    val prepareKitt by tasks.registering(Exec::class) {
        inputs.files(kittPinFile, file("../../scripts/build-android-kitt-candidate.sh"), file("../../scripts/package-android-kitt-worker.sh"))
        outputs.dirs(kittOutput, kittAssets)
        commandLine("bash", file("../../scripts/package-android-kitt-worker.sh").absolutePath,
            kittSourceCommit, layout.buildDirectory.dir("kittWorker").get().asFile.absolutePath,
            kittOutput.get().asFile.absolutePath, kittAssets.get().asFile.absolutePath)
    }
    tasks.named("preBuild") { dependsOn(prepareKitt) }
    tasks.configureEach {
        if (name.startsWith("merge") && (name.endsWith("NativeLibs") || name.endsWith("JniLibFolders") || name.endsWith("Assets"))) dependsOn(prepareKitt)
    }
}
