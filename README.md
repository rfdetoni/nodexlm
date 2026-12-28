# NodexLM

[English](README.en.md) · [Guia completo](docs/DOCUMENTATION.md) · [Downloads](https://github.com/rfdetoni/nodexlm/releases)

**Execute modelos de linguagem localmente, em um computador ou distribuindo camadas entre dispositivos na sua rede.**

O Host mantém os modelos GGUF, controla a inferência e fornece um painel Web e uma API compatível com OpenAI. Guests podem contribuir com CPU/GPU quando o runtime e o hardware são compatíveis. Não é necessário copiar o GGUF inteiro para um Guest RPC.

> **Alpha / edge:** use em uma LAN ou VPN confiável. Build aprovado não certifica desempenho, compatibilidade de todos os dispositivos ou segurança para exposição pública.

```mermaid
flowchart LR
  Client["Navegador / cliente OpenAI"] -->|"HTTP local :8787"| Host["Host · painel / GGUF / scheduler"]
  Host <-->|"TLS :8443 / RPC"| Desktop["Guest desktop · CPU/GPU"]
  Host <-->|"TLS :8443 / RPC"| Phone["Guest Android · CPU/Vulkan"]
  Host --> Disk["Modelos e configurações locais"]
```

## Interface

![Visão geral do console NodexLM](docs/screenshots/desktop-overview.png)

[Guia visual com todas as telas](docs/GUIA_VISUAL.md) · [Galeria desktop e mobile](docs/screenshots/README.md)

## Instalar

**Linux / macOS** (CLI + painel Web):

```sh
curl -fsSLo install.sh https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.sh
sh install.sh
nodexlm version
nodexlm host
```

**Windows PowerShell**:

```powershell
Invoke-WebRequest https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.ps1 -OutFile install.ps1
& .\install.ps1
nodexlm version
nodexlm host
```

Revise os scripts antes de executá-los; consulte [instalação, integridade, atualização e Docker](INSTALL.md) para outros métodos. O instalador desktop não instala a GUI Flutter opcional.

**Android 10+:** baixe o [APK beta oficial](https://github.com/rfdetoni/nodexlm/releases/tag/android-debug). O nome/tag histórico contém “debug”, mas a distribuição pública atual exige a assinatura permanente de release. Veja [Android](docs/GUIA_ANDROID.md) para GPU, bateria e atualização.

## Primeira conversa

1. Inicie o Host com `nodexlm host`.
2. Em outro terminal do Host, execute `nodexlm web-token`; use o token para acessar http://127.0.0.1:8787.
3. Em **Modelos**, baixe ou importe um GGUF pequeno e compatível.
4. Em **Inferência**, mantenha o motor padrão, configuração conservadora e distribuição desligada. Salve e carregue.
5. Abra **Chat** e envie uma mensagem.
6. Para distribuir, instale o NodexLM em outro computador e execute `nodexlm guest`. Informe o código temporário do Host (ou gere outro com `nodexlm pairing`). No Android, use **Cluster** e ative Guest RPC.
7. Em **Dispositivos**, confirme que o Guest está RPC conectado, não apenas online. Descarregue o modelo, habilite a distribuição em **Inferência**, salve e carregue novamente. Compare o resultado com o Host sozinho.

## Documentação

| Quero... | Guia |
|---|---|
| Entender a arquitetura e seguir o primeiro tutorial | [Índice e início rápido](docs/DOCUMENTATION.md) |
| Instalar, atualizar, usar Docker ou verificar binários | [Instalação](INSTALL.md) |
| Configurar Host, modelos residentes e painel | [Host](docs/GUIA_HOST.md) |
| Conectar computadores Linux, Windows e macOS | [Guest desktop](docs/GUIA_GUEST_LINUX.md) |
| Conectar celulares e ajustar memória/bateria | [Android](docs/GUIA_ANDROID.md) |
| Conhecer todas as telas e gerar capturas reais | [Guia visual](docs/GUIA_VISUAL.md) |
| Baixar/importar GGUF, shards e quantizações | [Modelos](docs/GUIA_MODELOS.md) · [Model Hub](docs/MODEL_HUB.md) |
| Configurar runtimes e otimizar desempenho | [Backends](docs/INFERENCE_BACKENDS.md) · [KITT Inference](docs/KITT_INFERENCE.md) · [Otimização](docs/INFERENCE_OPTIMIZATION.md) · [MoE](docs/MOE.md) |
| Integrar aplicativos, agentes ou modelos de decisão | [OpenAI](docs/OPENAI_COMPATIBILITY.md) · [System One](docs/DECISION_MODELS.md) |
| Consultar comandos, rede e segurança | [CLI e configuração](docs/CLI_REFERENCE.md) · [Pareamento](docs/PAIRING.md) · [Operação](docs/OPERATIONS.md) |
| Resolver problemas e avaliar performance | [Diagnóstico](docs/GUIA_DIAGNOSTICO.md) |
| Desenvolver ou publicar releases | [Contribuição](CONTRIBUTING.md) · [Release](docs/RELEASE.md) · [Roadmap histórico](docs/ROADMAP_STATUS.md) · [Changelog](CHANGELOG.md) |

## Rede e compatibilidade

| Serviço | Porta padrão | Escopo |
|---|---|---|
| Console e API OpenAI | TCP 8787 | Loopback do Host |
| Coordenador HTTPS/RPC | TCP 8443 | LAN confiável; Guests autenticados |
| Descoberta | UDP 46465 | LAN |
| DNS-SD/mDNS | UDP 5353 | LAN, quando suportado |
| RPC nativo | Unix privado ou TCP loopback | Não expor à rede |

**RAM e VRAM não são simplesmente somadas.** GPUs integradas compartilham memória física. A rede pode tornar a inferência distribuída mais lenta do que o Host sozinho. A estratégia Capacidade prioriza memória; Velocidade prioriza reduzir nós/latência. O KITT Inference experimental usa RPC próprio por camadas, não o RPC GGML. Veja a [integração KITT](docs/KITT_INFERENCE.md); mantenha llama.cpp como alternativa até medir o seu cluster.

A revisão nativa e ABI efetivas são mantidas em [revision.json](internal/llamaruntime/revision.json), não em números hardcoded neste README. Atualize Host e Guests juntos. Teste cada combinação antes de confiar nela.

Código-fonte **AGPL-3.0-only**. Projeto independente, sem código do PrivateLM.
