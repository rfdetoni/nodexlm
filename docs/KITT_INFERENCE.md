# KITT Inference no NodexLM

O Host, o painel e os Guests continuam subordinados ao pareamento e à política
de provisionamento do NodexLM. A integração usa um processo nativo Rust
separado (KITT Inference 0.2.14, revisão fixada em
[internal/kittruntime/runtime.go](../internal/kittruntime/runtime.go)).
O LLVM/Cargo.lock e a verificação do SHA-256 são usados no build sob demanda;
não há código RustingStrata vinculado ao processo Go AGPL.

Uses RustingStrata by Vasyl Trefilov. A licença, os avisos e a atribuição de
[KITT Inference](https://github.com/rfdetoni/kitt-inference/blob/main/LICENSE.md)
acompanham o binário instalado e o APK. Modelos têm suas próprias licenças;
compartilhe pesos somente com Guests autorizados.

## Uso local

1. Atualize Host e Guests juntos para a mesma revisão NodexLM.
2. Em **Inferência**, selecione **KITT Inference**, um GGUF e o backend
   automático (CUDA em NVIDIA compatível, Vulkan em AMD/Intel detectados, ou
   CPU). O motor valida drivers, memória e modelos; uma falha não substitui
   automaticamente o backend explicitamente selecionado.
3. Use uma conversa/slot. Em execução local, contexto 0 pede ao KITT a maior
   janela que seu planejador suporta; arquiteturas ainda não qualificadas
   exigem valor numérico explícito. Distribuição requer contexto numérico.
4. Desative controles exclusivos de llama.cpp (projetor, scheduler tensor RPC,
   cache extra de prompt, draft externo e opções de MoE do GGML).

O Host e o Guest Linux/Windows x64 tentam primeiro o binário pré-compilado
com proveniência verificada para o commit fixado. Quando indisponível,
compilam o checkout Git exato com `cargo build --release --locked`.
É possível provisionar antecipadamente:

```sh
nodexlm runtimes provision --engine kitt-inference
nodexlm local --engine kitt-inference --kitt-backend auto \
  --model /caminho/model.gguf --ctx 2048 --prompt "Responda 2 + 2."
```

Se já houver um binário local fixado, `NODEXLM_KITT_BIN` é aceito para
execução local, com a revisão, alias, backend e contexto conferidos via
`/props`. O modo distribuído usa sempre o provisionamento gerenciado.

## Cluster por camadas

- Habilite **Distribuir o modelo**. O Host precisa de CUDA/Vulkan suportado;
  pode selecionar automaticamente a GPU detectada. O RPC próprio abre um pool
  de relays TCP loopback sobre o CONNECT TLS autenticado, separado de
  llama.cpp/Trellis. O servidor só aceita a revisão, backend e checkpoint
  autorizados pela política assinada por pareamento e época. O segredo RPC
  muda a cada carga e não aparece em argumentos, logs ou painel.
- GPU Guests: KITT executa contíguos estágios do modelo Qwen compatível.
  CPU Guests: Qwen2/Qwen3 densos, KV F16, memória medida, sem especulação.
  O pipeline mantém o estágio final no Host. A mesma sessão permite várias
  operações nativas, não executa um modelo independente para cada pergunta.
- Qwen2/Qwen3 densos: o planejador usa bytes das camadas, orçamento KV,
  memória e temperatura. Velocidade usa medianas nativas por estágio no
  checkpoint/backend/contexto exatos e, quando disponíveis, RTT e banda;
  sem amostras suficientes, minimiza links sem inventar desempenho.
  A carga nativa verifica as faixas explícitas e a memória física.
- Guests CPU compatíveis recebem somente os tensores das camadas atribuídas,
  mais metadados de arquitetura; o digest do estágio, a faixa e a identidade
  do checkpoint integral constam da política assinada. GPU e arquiteturas
  ainda não qualificadas mantêm o arquivo completo. Não há arquivo esparso.
  A opção experimental `NODEXLM_EXPERIMENTAL_KITT_GPU_SCOPED=1` é efetiva
  somente quando o pin revisado `GPUScopedStageV1Revision` corresponde
  exatamente a `SourceCommit` no runtime instalado e o Guest anuncia
  `kitt_gpu_scoped_stage_v1` com a mesma revisão. O pin 0.2.14 não tem
  esse suporte e o marcador permanece vazio. Quando qualificada, a opção
  limita-se a Qwen3 denso, GGUF único, tensores F32/F16/Q4_0/Q4_K/Q6_K/Q8_0,
  KV F16 e CUDA/HIP/Vulkan explícitos, sem draft/LoRA. O exportador nativo
  recebe `--backend` e valida o escopo. Falhas de exportação, integridade
  ou execução não causam nova transferência do arquivo completo.
- Transferências TLS retomam um prefixo usando Range e ETag exatos; o arquivo
  só é publicado após verificação integral do SHA-256. Cache persistente em
  disco somente com `--rpc-cache` (ou opção Android). Revogação interrompe a
  transferência; um Guest CPU com escopo não pode pedir o GGUF integral.
- O painel mostra o progresso pelo nome do dispositivo, bytes escritos e
  pronto/verificado separados. Não inventa contagem de camadas ou percentual
  de execução. Descarregar ou revogar desconecta os relays e cancela a política.
- Se o modelo não for compatível com RPC próprio, use KITT local ou escolha
  llama.cpp. Não misture protocolos no mesmo modelo.

### Seleção por custo no modo de velocidade

O scheduler compara o tempo nativo do estágio e o custo do enlace medido nas duas direções. Quando há medições tanto na calibração quanto na seleção, ele substitui o custo da rede antiga pelo atual. Sem elas, não supõe que reduzir o estágio reduz proporcionalmente a latência de rede. Em um Guest que aceita CPU e GPU, o Host pode escolher a CPU se os dois backends já foram medidos no mesmo modelo/contexto, a CPU comporta a mesma carga e sua velocidade estimada supera a da GPU em mais de 15% em todas as faixas. Uma configuração GPU-only nunca é substituída. O resultado é uma estimativa de decode, não uma medição de tokens/s do cluster.

No Android, o heap Vulkan informado limita o orçamento junto com a RAM disponível; os dois não são somados. Sem medição do heap no preflight, a RAM com reserva é apenas uma estimativa e o carregamento nativo ainda precisa passar. Threads automáticas consideram a capacidade dos núcleos permitidos pelo Android. CPUs homogêneas ou sem dados usam o padrão conservador; um limite manual tem prioridade. Alterar o limite invalida a comparação da calibração anterior.

Um Guest Android em estado térmico moderado sai de novas colocações. Durante a drenagem, apenas a mesma instância já verificada pode renovar sua política; isso não reabre download nem túnel. Temperatura severa, revogação e o prazo máximo da drenagem continuam valendo.

## Android

[Android KITT RPC](../android/KITT_RPC.md): APK ARM64 inclui executável PIE
separado, licenciado, compilado com NDK API 29 e pin idêntico ao desktop.
O serviço de foreground autentica o Host, verifica os pesos e o handshake
nativo, controla reserva de memória, bateria, temperatura e vida do processo.
CPU funciona para os Qwen densos/F16 citados; Vulkan requer dispositivo
compatível. ARMv7 permanece stock enquanto a arquitetura não é qualificada.
O APK assinado não é certificação de funcionamento em cada aparelho; teste em
dispositivo real e compare novamente com o motor stock.

## Benchmark e promoção de padrão

Veja [benchmark lado a lado](BENCHMARK_KITT.md). Compare a mesma quantização,
contexto, sampler, hardware, estado de cache, tempo de verificação e falhas.
Mantenha llama.cpp como padrão até que os testes de paridade e a taxa de
tarefas verificadas/minuto demonstrem melhora no hardware alvo. Um sucesso
de compilação ou um eco TLS não prova velocidade de GPU ou qualidade de agente.

### Critérios de qualificação das otimizações

| Prioridade | Alteração | Critério de aceitação |
|---|---|---|
| P0 | Manifestações imutáveis e hashes por tensor; transferência retomável e carregador de estágio verificável | Reenvio só de chunks ausentes, checkpoint e resultados íntegros; medir bytes, disco e tempo de carga. |
| P0 | Planejador por tempo medido de camada, RTT/banda, RAM/KV e thermal | Escolher menor topologia apta; ≥5% ganho de tarefas/min em pares repetidos sem perda de capacidade ou qualidade. |
| P0 | ARM NEON, DotProd/I8MM onde disponíveis; fallback escalar | Vetores quantizados de referência, testes de tokens e desempenho sustentado por 15 minutos em Android. |
| P0 | Prefill em microbatches entre estágios, com sobreposição de TLS/transferência e computação | Medir TTFT p50/p95 em 4K/16K tokens, fila limitada e paridade de posição/reset. |
| P1 | RPC sem cópias extras, reutilizar buffers; depois negociar formatos compactos | Medir alocações, bytes e latência; a via F32 precisa permanecer bit-exata. |
| P1 | KV CPU paginado/quantizado, atenção SIMD e scratch reutilizável | Medir RSS e drift com contexto longo; não misturar formatos CPU/GPU sem validação. |
| P1 | Artefatos nativos fixados e verificados para provisionamento rápido | Medir primeira instalação, memória/disco e prontidão; preservar fallback de build por fonte. |

As rotas acima foram implementadas para os escopos documentados. Hash individual por tensor, GPU parcial, formatos compactos no fio, resultados sustentados físicos e promoção por benchmark A/B permanecem candidatos; não confunda implementação com ganho comprovado.

### Verified prebuilt runtime

On Linux and Windows x86-64-v3 (verified using CPUID and OS AVX state),
provisioning first tries the optimized commit-scoped
KITT release using a GitHub CLI that supports `gh attestation verify`. The
archive is authenticated against the exact pinned source commit, main branch,
KITT repository and CI workflow, and the verified archive is unpacked into a
private installation staging directory. It includes the binary and license
notices. An older CPU, unavailable release, unavailable verifier, or invalid attestation
falls back to building the same pinned source with `--locked`; unverified
downloaded executables are never run. GitHub CLI access may require an existing
authenticated session. Android continues to package the native pinned worker.
