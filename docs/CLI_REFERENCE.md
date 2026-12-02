# CLI, configuração e operação

[English](en/CLI.md) · [Índice](DOCUMENTATION.md) · [Instalação](../INSTALL.md) · [Diagnóstico](GUIA_DIAGNOSTICO.md)

Use `nodexlm help` e `nodexlm <comando> --help` na versão instalada. Exemplos abaixo usam os comandos da CLI e os padrões do Host; não execute todos em sequência sem avaliar o propósito.

## Comandos

| Comando | Finalidade |
|---|---|
| `version`, `build-commit` | Identificar CLI/revisão |
| `doctor --json` | Diagnóstico local estruturado |
| `healthcheck` | Readiness do Host loopback |
| `host`, `coordinator` | Iniciar coordenador e console |
| `web-token` | Consultar token administrativo local |
| `pairing` | Gerar novo código de ingresso |
| `join` | Cadastrar dispositivo |
| `guest`, `rpc-node` | Worker RPC; guest também suporta motores de modelo inteiro |
| `node` | Worker de modelo inteiro |
| `nodes`, `revoke --id ID` | Listar/revogar dispositivos |
| `hub search/download/import`, `models` | Catálogo e arquivos |
| `runtimes` | Catálogo/provisionamento de motores |
| `local`, `chat`, `image` | Inferência local/gerenciada e imagem opcional |
| `bench`, `benchmark run/compare` | Medições de rede, inferência e relatórios |
| `handoff` | Migração coordenada do Host (avançado) |
| `cert` | Criar certificado local (não substitua identidade ativa sem plano) |

## Host

```sh
nodexlm host
nodexlm host --debug --model-dir /caminho/modelos
nodexlm host --web-addr 127.0.0.1:8788
```

São alternativas. `--addr` controla a interface HTTPS; `--web-addr` é restrito a loopback ou `off` (desabilita gestão/inferência Web/API). `--dir` seleciona estado local; `--discovery-port` muda a porta UDP (configure os dois lados). `--rpc-exclude-ids ID1,ID2` exclui Guests temporariamente da alocação sem revogá-los. `--rpc-transport auto|unix|tcp` controla o transporte local, não abra o RPC nativo na LAN.

## Guest

```sh
nodexlm guest --backend cpu
nodexlm guest --server https://192.168.1.100:8443 --name guest-lab
nodexlm guest --backend cpu --threads 4 --debug
```

- `--backend auto|cpu|vulkan|metal|cuda`: depende de plataforma e runtime.
- `--rpc-device CPU` força o dispositivo nativo CPU; `--rpc-bin` aponta para um runtime customizado compatível.
- `--thread-policy performance` escolhe política de núcleos rápidos; `--threads N` prevalece.
- `--tunnels`: de 1 a 8, padrão 8; não é quantidade de GPUs.
- `--rpc-cache`: opt-in de cache de tensores; pode preservar pesos no disco remoto.
- `--fingerprint`: pin completo SHA-256 do certificado, obtido por canal confiável.
- `--rejoin`: substitui credenciais apenas após pareamento validado; use para identidade/cadastro inválido, não para todo erro.
- `--engine` com runtime não RPC e `--inference-endpoint`/`--model` são caminhos para worker de modelo inteiro, não divisão GGML.

## Modelos e runtimes

```sh
nodexlm hub search --query "qwen gguf" --json
nodexlm hub download --repo OWNER/REPO --file MODEL.gguf --dir ./models
nodexlm hub import --file /caminho/model.gguf --dir ./models
nodexlm models --dir ./models
nodexlm local --model ./models/model.gguf --prompt "Olá"
nodexlm runtimes --help
nodexlm runtimes provision --engine llamafile
```

Os exemplos CLI de catálogo usam `./models` explicitamente; para usar o mesmo catálogo do Host, selecione o diretório exibido em **Modelos** ou configure `--model-dir`. O provisionamento depende do catálogo e plataforma; não garante distribuição. Consulte [backends](INFERENCE_BACKENDS.md).

## Benchmark e diagnóstico

Descarregue residentes antes de medir inferência. Use o ID completo de um Guest listado.

```sh
nodexlm nodes
nodexlm bench --node ID_DO_GUEST --json
nodexlm bench --model MODEL.gguf
nodexlm benchmark run --model MODEL.gguf --profile standard --output host.json
nodexlm benchmark run --model MODEL.gguf --profile standard --node cluster --output cluster.json
nodexlm benchmark compare --baseline host.json --current cluster.json
```

O comparador pode rejeitar resultados não comparáveis (modelo, configuração, fingerprint ou base de tempo). Perfis: standard, extended, compare, capacity, stability. Eco de rede não é tokens/s. Arquivos de relatório são novos, privados e não sobrescritos.

## Variáveis de ambiente

| Variável | Finalidade |
|---|---|
| `NODEXLM_HOME` | Estado privado e dados; mantenha o mesmo valor em Host e respectivos comandos administrativos |
| `NODEXLM_ADMIN_TOKEN` | Override do token administrativo local; não exponha |
| `NODEXLM_JOIN_TOKEN` | Credencial de ingresso legado; distinta da administrativa |
| `NODEXLM_API_KEY` | Chave de inferência restrita (mínimo 32 caracteres, distinta das anteriores) |
| `NODEXLM_MODEL_ALIASES` | Aliases separados por vírgula, alias=filename.gguf |
| `NODEXLM_LOG_FORMAT=json` | Log de processo estruturado |
| `NODEXLM_EXPERIMENTAL_MISTRALRS=1` | Opt-in do mistral.rs |
| `NODEXLM_EXPERIMENTAL_TRELLIS_RPC=1` | Candidato Trellis RPC, sujeito às verificações do build |
| `NODEXLM_EXPERIMENTAL_TRELLIS_GPU=1` | Caminho GPU Trellis experimental, com restrições |
| `NODEXLM_PARALLEL_RPC_UPLOAD=0` | Desabilita upload paralelo em runtime que suporta o recurso |

Não exporte tokens em arquivos versionados. O [guia de operações](OPERATIONS.md) explica autenticação, logs e downloads. Variáveis experimentais não garantem suporte.

## Rede e acesso remoto

A partir do computador que vai administrar um Host remoto por SSH:

```sh
ssh -N -L 8787:127.0.0.1:8787 usuario@IP_DO_HOST
```

Abra http://127.0.0.1:8787 no cliente e obtenha a credencial pelo terminal do Host. Se a porta local estiver ocupada, use `-L 8788:127.0.0.1:8787` e abra 8788. Não altere o console para escutar em 0.0.0.0. Guests usam HTTPS 8443 diretamente; se a descoberta falhar, informe o IP LAN. Use LAN/VPN confiável e [pareamento](PAIRING.md).

## API OpenAI

Defina `NODEXLM_API_KEY` no ambiente privado do Host antes de iniciar, com uma chave aleatória própria. Base URL local: `http://127.0.0.1:8787/v1`. Depois de carregar um modelo, consulte os IDs em `GET /v1/models` e use o ID retornado.

```sh
curl -sS http://127.0.0.1:8787/v1/models \
  -H "Authorization: Bearer $NODEXLM_API_KEY"
curl -sS http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer $NODEXLM_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"MODEL.gguf","messages":[{"role":"user","content":"Olá"}],"stream":true}'
```

Substitua MODEL.gguf pelo ID real. O contrato depende do motor/modelo. Veja [compatibilidade OpenAI](OPENAI_COMPATIBILITY.md) para tools, Responses, embeddings, SDK e limites; [System One](DECISION_MODELS.md) para decisões tipadas.

## Arquivos e manutenção

Use diretório privado, não publique certificados privados, tokens, registry, agent.json ou relatórios sem revisar. Em POSIX, permissões 0700 são requeridas no diretório de estado. Debug: logs privados e rotativos em `NODEXLM_HOME/logs`. No Docker, o volume em /data persiste entre recriações.
