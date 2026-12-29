# Histórico de alterações — NodexLM

O projeto está em fase alpha. Este registro descreve alterações do código, não uma certificação de execução em dispositivos físicos. As releases `nodexlm-edge` e `android-debug` são experimentais.

## KITT Inference 0.2.14 — desempenho e provisionamento

- Estágios CPU densos com GGUF parcial autenticado, transferência retomável e cache por digest; GPU mantém GGUF completo.
- Planejamento por memória/KV e calibração nativa de estágios, pipeline de prefill e buffers RPC reutilizáveis.
- ARM64 NEON e cache CPU por páginas com reuso de prefixo; quantização Q8 CPU opcional em Qwen2/Qwen3 densos.
- Provisionamento por artefato pré-compilado com proveniência verificada e fallback de fonte exata; Go 1.27.5/x/net 0.64.0 e DJL público versionado.
- Validação física Android/GPU e promoção de desempenho ainda pendentes.

## KITT Inference 0.2.13 — integração experimental

- Motor Rust separado, revisão fixada, build Cargo.lock, API autenticada em loopback, readiness com modelo/backend/contexto/revisão reais.
- RPC v3 por camadas em pool TLS separado, anúncio de capacidade, política assinada por pareamento, SHA-256 do GGUF, retirada e cancelamento sem fallback silencioso.
- Candidatos Android ARM64 CPU F16 (Qwen2/Qwen3 densos) e Vulkan 1.3, com APK contendo executável separado, supervisão e memória/energia controladas. ARMv7 mantém stock.
- Benchmark comparável KITT/llama.cpp e status do provisionamento por Guest. A carga inicial exige GGUF completo; a promoção padrão e a paridade física de GPUs/Android dependem de medição.

## CI de laboratório

- Reutiliza cache Go e cache nativo Android limitado; APK integral em PR somente para mudanças nativas/build, Kotlin e recursos usam checks leves. APK assinado continua automático na main.
- Matrizes nativas de seis plataformas, smoke multiplataforma, SDK oficial completo e cross-build Windows E2E ficam sob dispatch explícito. Publicação usa artefatos revisados, não recompilação no merge. Segurança mantém govulncheck nos arquivos relevantes e agenda semanal. Builds edge obsoletos são cancelados; tags e assinatura preservados.

## Runtime v1.0.0 (r4)

- Ativa RPC 10.0 com seis bundles publicados e verificados. Atualize Host e Guests juntos; não há compatibilidade RPC 9.
- Android Java: compressão RPC negociada e afinidade opt-in do servidor CPU-only. Rust também oferece compressão negociada opcional.

## Runtime experimental

- Android: cache privado de pesos com quota de 512 MiB e entradas de até 16 MiB; transporte Rust suporta deflate-v1 via zlib NDK, sem dependência Cargo adicional. Ambos experimentais, desabilitados por padrão.

- CUDA multi-GPU experimental: seleção de todas as placas dedicadas com telemetria NVIDIA completa, orçamento por placa limitado ao mínimo medido, split de camadas por dispositivo e verificação RPC de contagem/memória. Não presume ordem nvidia-smi = GGML. Testes físicos pendentes.

- Compressão lossless opt-in de transporte RPC (Go), negociada por túnel, frames limitados e fallback incompressível/legado. Métricas distinguem payload nativo e bytes de framing; validação Android e A/B físicos ainda pendentes.

- Benchmark direcional negociado por conexão (Go/Rust), opt-in, com mediana de upload/download independentes e fallback legado.

- CUDA explícito no Host e Guest, fallback de compilação Linux e descoberta nativa; binários CUDA publicados e validação física ainda pendentes.

## Correções da auditoria

- Aceitação de cluster: série de benchmarks com placement fixado, revalidação por rodada e baseline de rede compartilhado; evita comparar splits recalculados a partir de RAM livre variável.

- FEAT3: preferência explícita de nó principal, com admissão conservadora por dispositivo e preview compartilhando a decisão de load; automático permanece padrão.

- FEAT1: topologia do runtime carregado, atividade por tráfego RPC sob demanda e bytes por Guest na resposta do Chat; faixas e atividade explicitamente estimadas.

- FEAT2: cancelamento administrativo do carregamento primário com estado cancelando/cancelado e encerramento do runtime, sem afetar outros trabalhos do pool.

- FIX3: prévia de KV q8_0 reaproveita snapshot de medições da seleção original e isola alteração da admissão de memória.

- FIX2: autotune de cluster fixa placement do baseline e revalida memória/topologia para cada candidato; não compara splits diferentes.

- FIX5: benchmark de rede adapta quantidade de pares aos túneis ociosos, limita cada par a 5 s dentro do orçamento total e informa amostras reais.

- FIX4: amostras suspeitas não ponderam placement; motivo de re-medição explícito, sem confundir benchmark agregado com taxa individual.

- FIX1: política performance do Guest preserva cores físicas em topologia homogênea ou sem telemetria; Host/smolmax mantém fallback anterior.

## Aceitação integrada dos WPs

- E2E RPC pinado focalizado em PRs e cross-build Windows completo; coleta física suporta cluster, plano e estatísticas RPC por rodada. Corrige identificação Metal MTL<n> conforme a revisão nativa.
- Endurece comparabilidade de benchmarks, fingerprint carregado, identificação de links lentos e prévia de pesos não-blk; testes de regressão na revisão integrada.

## GPU do Host — WP9

- Metal opt-in e enumeração do dispositivo nativo confirmado para Vulkan/Metal no load e benchmark de cluster; fallback CPU quando não confirmado.

## Decision workers — WP8

- Ranking opt-in com EWMA, p95, in-flight e prioridade de nós ociosos; preserva penalidades térmicas/bateria e leases.

## Política de threads — WP7

- CLI Guest expõe política performance opt-in; Android já seleciona núcleos rápidos em modo automático, interface esclarecida sem mudar default. Afinidade permanece follow-up.

## Transporte RPC — WP6

- Mediana de três pares após warmup em túneis legados, watcher ocioso sem poll e cache TLS por cliente pareado, sem alteração de protocolo.

## Bytes por camada — WP5

- Parser GGUF contabiliza tensores conhecidos sem ler pesos e planner opt-in estima alocação contígua não uniforme; fallback uniforme preservado para metadados incompletos.

## Prefill e carregamento — WP4

- Autotune por link, recomendação de prefill com guard de decode, gate de upload por dispositivo RPC confirmado no patch e sugestão opt-in de KV q8_0.

## Microbenchmark por dispositivo — WP3

- Mede transferências nativas RPC de 8 e 32 MiB por dispositivo com orçamento e cancelamento, cache separado e ranking sem conversão em tokens/s; coleta automática opt-in.
- Sinaliza divergência de decode ao vivo para re-medição explícita.

## Especulação orientada por RTT — WP2

- Prévia sugere n-gram com RTT medido de pelo menos 5 ms em camadas remotas; autotune explícito testa janelas de 4, 8 e 16 tokens, com gates de aceitação e topologia preservados.
- Adiciona E2E ngram-simple + RPC no runtime pinado; resultado físico ainda pendente.

## Planejamento de clusters mistos — WP1

- O planner utiliza somente benchmarks controlados, recentes e de fingerprint e base de taxa compatíveis para ponderar Host e Guests.
- Com opt-in `NODEXLM_RPC_COST_PLACEMENT=1` no modo velocidade, compara subconjuntos por custo serial estimado com penalidade de RTT e limites de memória; ganhos exigem A/B físico.

## Atualização do llama.cpp e inferência adaptativa — 2026-11-10

- Revisão experimental nativa atualizada de `b12143` para `b12255` (commit `940a30ee3b5593e1a66fe0aadc3b731989022552`), com SHA-256 dos dez arquivos oficiais desktop verificados pelo manifesto da release upstream.
- Compilação de cinco alvos RPC correspondentes e E2E Linux Unix verificados em CI; nenhum bundle da versão antiga é reutilizado após a troca do protocolo.
- Host Go: seleção opcional de Guests orientada por medições de tokens/s, RTT e rede, mantendo o comportamento anterior quando a estratégia de capacidade é escolhida.
- Novas configurações opt-in para Flash Attention, KV cache quantizado, batch/microbatch e speculative decoding n-gram ou por segundo GGUF na CPU do Host.
- Relay RPC usa buffers reutilizáveis, benchmarks antigos são invalidados quando os parâmetros de inferência mudam; cache de pesos do Guest é estritamente opt-in com `--rpc-cache`.
- Prévia mostra Guests excluídos, estratégia e estimativa de KV de acordo com a quantização selecionada.
- A publicação dos novos bundles RPC, pinagem dos seus hashes e a validação Android em dispositivos físicos continuam sendo etapas de release e QA, não pressupostos de compilação.

## Chat e agentes OpenAI — 2026-11-08

- Contratos nativos preservados em Chat Completions, Responses, completions e embeddings: ferramentas, conteúdo textual em partes, developer, argumentos incrementais, JSON Schema e limites modernos de tokens.
- Histórico Responses temporário isolado por credencial, continuação/consulta/exclusão e store:false; eventos nomeados e snapshot inicial compatível com acumuladores dos SDKs.
- Tradução bidirecional de functions/function_call legados; erros estruturados e cancelamento nativo preservado.
- Jinja explícito e ativação de modelos dedicados de embeddings por metadados de pooling. Aceitação real com SDK OpenAI 3.46.0/Agents 0.24.0, Qwen e BGE.
- Escopo e limites documentados em docs/OPENAI_COMPATIBILITY.md; serviços hospedados OpenAI e multimodalidade não são simulados.

## Preparação de release — 2026-11-07

- Identidade Android permanente com backup protegido e bootstrap de secrets sem senha nos argumentos; compilação release minificada verificada com chave de teste quando não há identidade configurada.
- Pipeline Authenticode Windows antes da publicação, timestamp RFC 3161, verificação de assinatura e atualização posterior de ZIPs, checksums e SBOM. Certificado de produção não é simulado.
- Checksums Android separados dos desktop para impedir sobrescrita em uma release compartilhada.
- KDF de pareamento movido para a biblioteca padrão Go; fingerprint completo opcional, certificado Android importado respeitado e leituras limitadas.
- Preview imutável, tap Homebrew e manifests WinGet com URLs/hashes fixados; coletor de evidência de hardware com aceitação física explicitamente não presumida.

## Roadmap implementado — 2026-11-07

- Credencial de inferência nativa removida dos argumentos do processo; ambiente privado e teste de regressão para evitar exposição em listagens.

- Shards completos no Android, verificação em segundo plano protegida contra cancelamento, SSE UTF-8/amostragem/stop e monitoramento de lease no modo independente.
- Pool de quatro modelos, cache por modelo, benchmark real de inferência e plano com KV/métricas observadas. Modelos adicionais usam o Host devido ao limite de um cliente nativo por Guest.
- Contadores de tokens/gerações/erros, histograma de duração, reconexões/túneis e gráfico de latência; descoberta DNS-SD com fallback UDP.
- Patch Unix RPC compilado em Linux, ARM64, macOS, Windows e Vulkan; inferência Unix Linux aprovada no CI. Windows mantém TCP loopback.
- Empacotamento deb/rpm, geração de manifests Homebrew/winget para tags estáveis e SBOM dos módulos Go/pacotes. Docker passa a incluir `go.sum` e baixar os módulos antes do build.
- Guias EN e recursos Android EN/pt-BR. Flutter opcional corrigido para administração em 8787 e recuperação do chat após falha.
- E2E real de navegador em desktop/mobile, multicast em CI, fuzz de pareamento/extração e análise de vulnerabilidades Go sem ocorrências.
- Auditoria PAKE independente, assinatura de produção, aprovação em índices externos e QA físico continuam identificados em [ROADMAP_STATUS](docs/ROADMAP_STATUS.md).

## Histórico — 2026-11-06

### Confiabilidade e operação
- CLI e painel usam um downloader único, com retomada validada por Range/If-Range, SHA-256 incluindo redirecionamentos LFS, espaço livre e retenção de parciais.
- API OpenAI de texto no loopback usa o modelo carregado no Host, com SSE, parâmetros de amostragem e chave de inferência separada; respostas completas preservam usage/finish_reason.
- Worker Go transmite eventos incrementais e cancela seu backend quando o cliente encerra o pedido. Fila com prioridade limitada, cancelamento explícito e notificação por canal.
- Chat do console com histórico local apagável, temperatura, limite de tokens, interrupção e tempos medidos. Prévia de camadas/memória do cluster, com estimativas identificadas.
- `doctor`, benchmark de RTT/banda no túnel TLS e métricas autenticadas em loopback. Comandos administrativos passam a usar a porta 8787 por padrão.
- Revisão nativa centralizada em `internal/llamaruntime/revision.json`; configuração Docker/Compose para Linux, documentação EN e inventário CycloneDX das releases CLI.
- Android: porta RPC aleatória, suporte ao benchmark TLS, perfil de carga/bateria/horário e notificação de interrupção; configuração de páginas nativas de 16 KiB. Exige build/device QA.
- Teste E2E executado em Linux CPU com pareamento real, GGUF de 260K parâmetros, runtime nativo RPC fixado por hash, streaming e chave API restrita. Workflow pesado somente manual.

### Segurança, Windows e ciclo de vida
- Atualizado o compilador das releases Go para 1.27.3, com correções de segurança recentes.
- Reinicializações do Host no Windows deixam de interpretar permissões POSIX sintéticas como ACLs.
- Encerramento HTTPS/Web aguarda `Shutdown` antes de liberar o coordenador RPC.
- Cancelamento de uma geração Android não bloqueia a geração seguinte.
- Testes de PR limitados a mudanças Go, com verificação de race no Linux e reinicialização de segredos no Windows.
- Política de reporte de vulnerabilidades em `SECURITY.md`.

### Estabilidade RPC — Host, Linux e Android
- Limite de tempo para TLS e resposta CONNECT; reconexões progressivas com reinício após sessão bem-sucedida.
- O Guest Linux monitora o processo GGML nativo, rejeita porta RPC ocupada e reserva 8 túneis para picos de descoberta do modelo.
- O Guest Android monitora a thread RPC nativa, encerra o serviço caso ela morra, reserva 8 túneis e reduz as alocações na leitura HTTP.
- Build Android disparado somente por alterações em `android/**` ou no próprio workflow.
- Mensagens GGML de EOF em conexões de sondagem diferenciadas de falhas efetivas do Host; relay registra esgotamento e timeout de túneis.

### Adicionado
- Guest Android RPC com servidor GGML nativo em processo isolado, usando túnel TLS autenticado e certificado do Host fixado.
- Seleção Android de backend: automático (Vulkan + CPU quando disponível), somente CPU, somente GPU Vulkan e GPU + CPU.
- Backend Vulkan na compilação ARM64 e detecção nativa de GPUs, com contadores de memória expostos pelo driver quando disponíveis. ARMv7 continua CPU.
- Catálogo GGUF do Hugging Face para Host, CLI, desktop e Android, com download e importação manual.
- Progresso de download no painel Web, incluindo ações de baixar e aplicar.
- Descoberta LAN e pareamento simplificado com `nodexlm guest`.
- Instaladores POSIX `install.sh` e PowerShell `install.ps1`; distribuição de binários por GitHub Releases.
- Guias em português e README resumido.

### Corrigido
- Túnel RPC Linux/Android força ALPN HTTP/1.1, eliminando leitura incorreta de quadros HTTP/2 como resposta CONNECT.
- Inicialização do serviço de atualizações Android em versões recentes do sistema.
- Manutenção do worker Android com a tela bloqueada por serviço de primeiro plano e wake locks, respeitando limitações do fabricante.
- Relatórios de RAM/VRAM dos Guests Linux no pareamento e nos heartbeats.
- Inicialização Linux do GGML RPC com bibliotecas compartilhadas locais (`libggml.so.0`) usando diretório de bibliotecas do runtime.
- Compilação e empacotamento Android 10+ ARMv7/ARM64.

### Pendente de validação
- Inferência distribuída efetiva em diversos telefones Android 10+, especialmente com Vulkan e em ARM32.
- Capacidade de VRAM, limites térmicos, consumo de bateria e estabilidade com tela bloqueada em cada fabricante.
- Testes funcionais da interface Flutter em desktop.
- Lançamento estável com assinatura Android persistente; builds debug podem exigir reinstalação.

## Regras do histórico

Registre mudanças por função e evidência (compilação, testes automatizados, hardware) antes de promovê-las a uma versão estável. Não confunda aprovação do CI com desempenho comprovado.
