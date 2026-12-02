# Instalação e atualização do NodexLM

[Índice](docs/DOCUMENTATION.md) · [English installation](README.en.md#install)

## 1. Escolha o dispositivo e o modo

| Plataforma | Instalação | Observação |
|---|---|---|
| Linux x64, ARM64, ARMv7 | CLI + Web | Bundles nativos variam por arquitetura/backend |
| macOS Intel, Apple Silicon | CLI + Web | Metal depende do hardware; bundle publicado ARM64 |
| Windows x64, ARM64 | CLI + Web | Bundles nativos publicados para x64; ARM64 pode exigir runtime compatível |
| Android 10+, ARMv7/ARM64 | APK | ARMv7 CPU; ARM64 CPU/Vulkan conforme driver |
| Docker (Linux) | Compose | CPU e host networking no exemplo fornecido |

A disponibilidade de um pacote da CLI não garante a disponibilidade de um backend de inferência naquela arquitetura. A lista de bundles nativos fixados fica em [revision.json](internal/llamaruntime/revision.json).

Para começar, use um Host e um GGUF pequeno. Reserve disco para o modelo, runtime e downloads; reserve RAM/VRAM para pesos, KV cache, buffers e sistema operacional. Para cluster, conecte os dispositivos à mesma LAN, preferencialmente Ethernet. Não é necessário instalar Go ou CMake para usar um pacote CLI com runtime publicado.

## 2. Linux / macOS

```sh
curl -fsSLo install.sh https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.sh
# Revise install.sh antes de executar.
sh install.sh
nodexlm version
nodexlm build-commit
nodexlm doctor
```

Instalação por usuário em `~/.local/bin`. Se o comando não aparecer, abra novo terminal ou execute `export PATH="$HOME/.local/bin:$PATH"`. Não use sudo. Para outro diretório, execute `NODEXLM_INSTALL_DIR="$HOME/bin" sh install.sh` e ajuste o PATH.

Canal padrão: **edge** (experimental). O POSIX também aceita `NODEXLM_CHANNEL=stable` quando houver release estável e tags `vX.Y.Z` existentes. Instalação stable/tag e offline exige GitHub CLI para atestação; em edge, exija-a com `NODEXLM_VERIFY_PROVENANCE=1 sh install.sh`.

## 3. Windows

No PowerShell, como usuário normal:

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.ps1 -OutFile install.ps1
# Revise o script antes de executar.
& .\install.ps1
nodexlm version
nodexlm doctor
```

O instalador usa `%LOCALAPPDATA%\Programs\NodexLM` e atualiza o PATH do usuário. Abra um novo PowerShell se necessário. Se a política de execução bloquear o script, consulte a política da sua máquina; não desative proteções permanentemente. Para verificar atestação edge, use `& .\install.ps1 -VerifyProvenance`. Para stable, quando existir, use `& .\install.ps1 -Channel stable`.

## 4. Android (sem Play Store)

1. Abra a [release beta oficial](https://github.com/rfdetoni/nodexlm/releases/tag/android-debug).
2. Baixe `NodexLM-android10-plus-debug.apk`. O nome é legado: o publicador exige um APK release assinado permanentemente, não o debug efêmero do CI.
3. Compare o checksum publicado e instale pelo gerenciador de arquivos/navegador; autorize somente essa origem se necessário e retire a permissão após instalar.
4. Abra **Cluster**, pareie com o Host e ative Guest RPC. Comece em CPU para diagnosticar; depois experimente Vulkan em ARM64 compatível.
5. Confira notificação, memória, bateria e temperatura. Consulte o [guia Android](docs/GUIA_ANDROID.md).

Atualize por **Atualizações → Baixar APK de teste (beta)** quando disponível. A mesma assinatura e versionCode válido permitem atualizar preservando dados; builds antigos com certificado debug diferente exigem uma migração única, com backup antes de desinstalar. Não desinstale a cada atualização. Consulte [assinatura e aceite](docs/RELEASE.md).

## 5. Docker Compose (Host Linux)

Clone a versão do repositório que deseja executar:

```sh
git clone https://github.com/rfdetoni/nodexlm.git
cd nodexlm
docker compose up --build -d
docker compose ps
docker compose exec host nodexlm web-token
docker compose logs --tail=100 host
```

Abra http://127.0.0.1:8787 no computador que executa o Docker. O Compose usa rede host, usuário sem privilégios, volume `nodexlm-data` em `/data`, filesystem raiz somente leitura e healthcheck. Não publique a porta administrativa em 0.0.0.0. O primeiro uso pode baixar o runtime; o exemplo não configura GPU e Docker Desktop não foi validado aqui.

Para parar: `docker compose down` (preserva o volume). Para atualizar, revise a nova revisão do Git e execute novamente `docker compose up --build -d`. Não use `down -v` salvo se quiser apagar todos os dados. Para o acesso remoto, consulte o [túnel SSH](docs/CLI_REFERENCE.md#rede-e-acesso-remoto).

## 6. Primeiro Host e Guest desktop

No Host:

```sh
nodexlm host
# Em outro terminal do Host:
nodexlm web-token
```

Acesse http://127.0.0.1:8787. O código de pareamento de oito caracteres não é a senha administrativa. Em outro computador:

```sh
nodexlm guest
# Alternativa CPU para diagnóstico:
nodexlm guest --backend cpu
# Caso a descoberta falhe, use o IP LAN real do Host:
nodexlm guest --server https://192.168.1.100:8443 --backend cpu
```

Não execute os três comandos ao mesmo tempo; escolha um. Depois siga [Host](docs/GUIA_HOST.md), [Guest](docs/GUIA_GUEST_LINUX.md) e [modelos](docs/GUIA_MODELOS.md).

## 7. Compilar a CLI do código-fonte

Com Git, Go na versão/toolchain indicada em [go.mod](go.mod) e acesso às dependências:

```sh
git clone https://github.com/rfdetoni/nodexlm.git
cd nodexlm
go build -o nodexlm ./cmd/nodexlm
./nodexlm version
./nodexlm host
```

No Windows use `go build -o nodexlm.exe ./cmd/nodexlm` e ` .\nodexlm.exe host`. Builds locais sem metadados de release não comprovam compatibilidade com Guests de produção. Quando não houver bundle nativo compatível, uma compilação nativa pode exigir Git, CMake, compilador C/C++ e SDK/driver de GPU.

## 8. Atualizar e manter dados

- Pare Host/Guests e repita o método de instalação original; compare `nodexlm version` e `nodexlm build-commit`.
- Atualize Host e Guests juntos, inclusive o APK. Não misture ABI nativa incompatível.
- Preserve `NODEXLM_HOME` (padrão usual `~/.nodexlm`), que guarda configuração, identidade TLS, credenciais, modelos, logs e cache. Faça backup privado com os processos parados; não envie segredos para terceiros.
- Não apague `agent.json` para corrigir um runtime. Consulte [diagnóstico](docs/GUIA_DIAGNOSTICO.md) e remova/renomeie apenas a instalação nativa afetada, com os processos parados.
- Para desinstalar a CLI, pare o serviço e remova apenas o executável instalado; mantenha os dados até decidir explicitamente apagá-los.

## 9. Integridade e procedência

Os instaladores validam SHA-256; para release com atestado, verifique também a procedência por GitHub CLI, usando o nome do pacote efetivamente baixado:

```sh
gh attestation verify nodexlm_linux_amd64.tar.gz --repo rfdetoni/nodexlm
```

Não confunda um checksum publicado junto ao binário com a prova criptográfica de origem. Consulte [release e assinatura](docs/RELEASE.md) e [operações](docs/OPERATIONS.md) para instalação offline, trusted root e detalhes técnicos.
