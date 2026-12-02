# Installation and updates

[Index](INDEX.md) · [Português](../../INSTALL.md)

The default channel is experimental edge. Desktop installers provide the CLI and embedded Web console, not the optional Flutter application. CLI architecture support does not guarantee a published native runtime; check [revision.json](../../internal/llamaruntime/revision.json).

## Linux and macOS

```sh
curl -fsSLo install.sh https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.sh
# Review the script before executing it.
sh install.sh
nodexlm version
nodexlm build-commit
nodexlm doctor
```

The default install path is `~/.local/bin`; open a new terminal or add it to PATH. No sudo is required. Use `NODEXLM_INSTALL_DIR` for a custom path, `NODEXLM_CHANNEL=stable` only when a stable release exists, or a published vX.Y.Z tag. Edge uses checksum verification; require provenance with `NODEXLM_VERIFY_PROVENANCE=1 sh install.sh`. Stable, tag and offline installation requires GitHub CLI attestation verification.

## Windows

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.ps1 -OutFile install.ps1
# Review the script before executing it.
& .\install.ps1
nodexlm version
nodexlm doctor
```

The installer uses the per-user LocalAppData Programs\NodexLM directory and updates user PATH. Restart the terminal if necessary. Use `-VerifyProvenance` for attestation or `-Channel stable` when available. Follow the machine's execution policy.

## Android 10+

Download the [official beta APK](https://github.com/rfdetoni/nodexlm/releases/tag/android-debug), verify its checksum and install it using Android's native installer. The historic filename contains debug; current public artifacts require permanent release signing. Old ephemeral debug certificates may require a one-time reinstall after backup; matching certificate and valid versionCode permit updates preserving app data. Use Updates for the beta download when available.

ARMv7 supports CPU; ARM64 may also support Vulkan depending on the device and driver. See [Android](ANDROID.md) for energy, temperature and background limitations.

## Docker on Linux

```sh
git clone https://github.com/rfdetoni/nodexlm.git
cd nodexlm
docker compose up --build -d
docker compose ps
docker compose exec host nodexlm web-token
docker compose logs --tail=100 host
```

The provided Compose uses host networking and a persistent /data volume, unprivileged user, read-only root and healthcheck. CPU is the baseline; GPU access is not configured. Docker Desktop networking is not validated. Open http://127.0.0.1:8787 on the Host. Stop using `docker compose down`, without -v unless deliberately deleting stored data. Update the checkout and rebuild.

## Build from source

Use Git and the Go toolchain defined in [go.mod](../../go.mod):

```sh
git clone https://github.com/rfdetoni/nodexlm.git
cd nodexlm
go build -o nodexlm ./cmd/nodexlm
./nodexlm host
```

On Windows build nodexlm.exe and run it in PowerShell. Local builds without release metadata may not be compatible with release Guests. Where no published native runtime is available, provisioning may require Git, CMake, C/C++ compiler and driver/SDK.

## First run and maintenance

Start `nodexlm host`; get the admin credential with `nodexlm web-token` in another terminal, and open the local console. Install a second desktop, run `nodexlm guest --backend cpu`, and enter the Host's temporary pairing code. If discovery fails, use `--server https://HOST_IP:8443`. Follow [Host](HOST.md) and [Visual guide](VISUAL_GUIDE.md).

Stop old processes before repeating the original installer. Preserve NODEXLM_HOME, including pairing state, certificates and models. Back it up privately with processes stopped. Do not delete agent.json to repair a runtime. Update the entire cluster together. Verify the actual downloaded archive using `gh attestation verify ARCHIVE --repo rfdetoni/nodexlm` where available; a published checksum is not proof of origin.
