package dev.nodexlm.app

import org.bouncycastle.crypto.params.Ed25519PrivateKeyParameters
import org.bouncycastle.crypto.signers.Ed25519Signer
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.Base64

class HostRuntimePolicyTest {
    private fun hex(b: ByteArray) = b.joinToString("") { "%02x".format(it.toInt() and 255) }

    @Test fun kittSignedSelectionChecksBackendAndModel() {
        val policy = JSONObject().put("engine", "kitt-inference")
            .put("kitt_model_sha256", "a".repeat(64)).put("kitt_model_size", 100)
            .put("kitt_kv", "f16").put("kitt_rpc_key", "b".repeat(64)).put("kitt_backend", "cpu")
        val selection = KittPlacement.parse(policy)
        assertTrue(selection.same(KittPlacement.parse(policy)))
        policy.put("kitt_rpc_key", "c".repeat(64))
        assertTrue(!selection.same(KittPlacement.parse(policy)))
        policy.put("kitt_kv", "q8")
        assertTrue(runCatching { KittPlacement.parse(policy) }.isFailure)
        policy.put("kitt_backend", "vulkan")
        assertTrue(runCatching { KittPlacement.parse(policy) }.isSuccess)
        policy.put("kitt_model_sha256", "../model")
        assertTrue(runCatching { KittPlacement.parse(policy) }.isFailure)
    }

    @Test fun scopedKittSelectionBindsExactRangeAndOriginalIdentity() {
        val policy = JSONObject().put("engine", "kitt-inference")
            .put("kitt_model_sha256", "a".repeat(64)).put("kitt_model_size", 100)
            .put("kitt_kv", "f16").put("kitt_rpc_key", "b".repeat(64)).put("kitt_backend", "cpu")
            .put("kitt_stage_origin", "d".repeat(64)).put("kitt_stage_start", 1).put("kitt_stage_end", 2)
        val selection = KittPlacement.parse(policy)
        assertEquals(1, selection.stageStart)
        assertEquals(2, selection.stageEnd)
        assertEquals("d".repeat(64), selection.stageOrigin)
        assertTrue(selection.same(KittPlacement.parse(policy)))
        for ((name, wrong) in listOf("kitt_stage_start" to -1, "kitt_stage_start" to "1",
            "kitt_stage_end" to 1, "kitt_stage_end" to 2.5, "kitt_stage_end" to 512,
            "kitt_stage_origin" to "", "kitt_stage_origin" to "not-a-hash",
            "kitt_backend" to "auto", "kitt_kv" to "q8", "kitt_llama_numerics" to true)) {
            val invalid = JSONObject(policy.toString()).put(name, wrong)
            assertTrue("Accepted bad scope: $name", runCatching { KittPlacement.parse(invalid) }.isFailure)
        }
        val gpu = JSONObject(policy.toString()).put("kitt_backend", "vulkan")
        assertEquals(KittAndroidWorker.scopedGPURevision().isNotEmpty(), runCatching { KittPlacement.parse(gpu) }.isSuccess)
        gpu.put("kitt_kv", "q8")
        assertTrue(runCatching { KittPlacement.parse(gpu) }.isFailure)
        policy.put("kitt_stage_end", 3)
        assertTrue(!selection.same(KittPlacement.parse(policy)))
        policy.put("kitt_stage_end", 2).put("kitt_stage_origin", "c".repeat(64))
        assertTrue(!selection.same(KittPlacement.parse(policy)))
    }

    @Test fun verifiesOriginalBytesAndRejectsTampering() {
        val key = Ed25519PrivateKeyParameters(ByteArray(32) { it.toByte() }, 0)
        val payload = ("nodexlm/runtime-policy/v1\u0000" +
            """{"cluster_id":"cluster","epoch":2,"node_id":"guest","issued_at":100,"expires_at":220}""").toByteArray()
        val signer = Ed25519Signer()
        signer.init(true, key)
        signer.update(payload, 0, payload.size)
        val envelope = JSONObject().put("payload", Base64.getEncoder().encodeToString(payload))
            .put("signature", hex(signer.generateSignature()))
        val authority = hex(key.generatePublicKey().encoded)
        assertEquals("guest", HostRuntimePolicy.verifySigned(envelope, authority, "cluster", 2, "guest", 150).getString("node_id"))
        assertTrue(runCatching { HostRuntimePolicy.verifySigned(envelope, authority, "cluster", 2, "other", 150) }.isFailure)
        assertTrue(runCatching { HostRuntimePolicy.verifySigned(envelope, authority, "cluster", 2, "guest", 220) }.isFailure)
        payload[payload.lastIndex] = 32
        envelope.put("payload", Base64.getEncoder().encodeToString(payload))
        assertTrue(runCatching { HostRuntimePolicy.verifySigned(envelope, authority, "cluster", 2, "guest", 150) }.isFailure)
    }
}
