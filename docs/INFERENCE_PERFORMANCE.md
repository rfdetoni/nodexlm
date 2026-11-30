# NodexLM — latência de decode e distribuição RPC

## Diagnóstico de 0,3 tokens/s em um GGUF de ~4 GB

A geração autoregressiva de um token exige execução sequencial das camadas do modelo. Quando pesos e camadas estão divididos entre máquinas, os dados intermediários e comandos GGML atravessam conexões autenticadas por TLS, o relay Go e o RPC nativo. Cada fronteira acrescenta latência, sincronização e processamento. Em Android Wi-Fi, a CPU, o controle térmico e a GPU Vulkan com memória compartilhada também podem ser mais lentos que o Host.

**RPC distribui capacidade de memória; não garante aceleração de tokens/s**. Para um GGUF que cabe integralmente no Host, dividir camadas frequentemente custa mais do que executar tudo localmente.

### Correções introduzidas

1. Para instalações novas e configurações legadas sem estratégia, a estratégia efetiva passa a **Velocidade**. A estratégia **Capacidade** permanece explícita para modelos que exigem RAM agregada e para quem deseja distribuição forçada.
2. Se pesos + reserva e contexto cabem no Host, o algoritmo evita RPC. Só considera outro Guest inteiro, sem dividir camadas, quando benchmarks controlados equivalentes provam vantagem superior a **15%** e o Guest comporta o modelo completo.
3. Medições de conversas distribuídas deixam de se passar por benchmark do Host. São apresentadas separadamente como `@cluster`, `@live-host` e benchmarks `@<node-id>`.
4. O painel agora permite **Medir inferência** escolhendo Host ou um Guest RPC online. As medições usam o mesmo contexto configurado e a mesma carga fixa de 64 tokens. Benchmarks de bases de tempo incompatíveis (decode nativo vs end-to-end) não influenciam decisões.
5. O chat identifica média total incluindo prefill/tempo de primeiro token e, quando disponível, taxa de decode reportada pelo llama.cpp. Caso contrário, a taxa pós-primeiro evento é rotulada **estimativa**, não é uma medição do decoder.
6. O túnel TLS do Guest Android utiliza `TCP_NODELAY` para evitar atrasos do algoritmo de Nagle em comandos/retornos pequenos. No backend Android **Automático** passa a expor somente Vulkan se inicializar, senão somente CPU; a combinação CPU + GPU na mesma RAM vira opção **Híbrido** explícita, reduzindo fronteiras por token.

## Comparação A/B repetível

Use a mesma versão do GGUF, hash, prompt, contexto, `batch_size`, `ubatch_size`, KV quant, configuração de Flash Attention, número de tokens gerados e dispositivo conectado à tomada/estado térmico estável. Descarregue o modelo antes de cada benchmark no painel.

1. Escolha o GGUF de 4 GB; **Medir em: Host local** e execute três rodadas. Registre tokens/s e tipo da taxa (`native_decode` ou `end_to_end`).
2. Para cada Guest online e conectado por RPC, selecione **Medir em: Guest** e repita três vezes. Os resultados de Guests incluem TLS/relay e o backend do dispositivo, não são iguais ao throughput do `llama-cli` diretamente no celular.
3. Repita no Android com backend **CPU**, depois **GPU Vulkan**, reiniciando o serviço RPC entre mudanças. **Automático** escolhe apenas um backend; **Híbrido** combina CPU e GPU apenas sob consentimento.
4. Aplique `Velocidade` e confira **Ver plano**. Para modelo que cabe no Host, deve indicar Host local a menos que um Guest inteiro tenha benchmark comparável mais rápido; force `Capacidade` apenas para investigar uso de memória agregada.
5. Meça separadamente **TTFT** (primeiro evento gerado), **primeiro texto**, **decode** e **tempo total**, repetindo prompt com e sem `cache_prompt` em igualdade de condições.
6. Se a geração ainda ficar em ~0,3 t/s, compare a diferença CPU/Vulkan, RTT e MiB/s (botão **Medir rede** por Guest), camadas por dispositivo no plano, `/api/cluster` (`rpc_stats`) e `/api/observability`. Registre se os bytes RPC crescem durante a geração, não apenas no upload inicial.

### Como interpretar

- **Host local significativamente mais rápido:** para esse modelo, deixe Velocidade ou desative distribuição; use o cluster para modelos que não cabem integralmente em uma máquina.
- **Guest CPU mais rápido que Guest Vulkan:** mantenha CPU; o probe de inicialização Vulkan não é um benchmark de desempenho.
- **Guest individual rápido e cluster lento:** suspeite de sincronização por token, multiplicação de fronteiras e RTT, não de taxa de upload dos pesos (upload ocorre no carregamento).
- **TTFT longo mas decode rápido:** a média da conversa pode parecer muito baixa por incluir prefill e primeiro token.
- **Decode nativo já é lento em um Guest:** limite intrínseco do backend ou thermal throttling; aumentar o número de túneis ociosos não melhora a taxa.

## O que esta mudança NÃO faz

Não paraleliza um token autoregressivo entre várias CPUs/GPU de maneira automaticamente mais rápida; não elimina as barreiras da implementação GGML RPC; não garante mais tokens/s por adicionar Androids. A validação em CI cobre compilação e regressões de seleção, não benchmarking físico de Android/Wi-Fi.

A publicação/atualização do APK requer a assinatura de releases persistente descrita na documentação Android.

## Carga e tráfego de inferência

Em **Inferência**, a última carga mostra o tempo total de preparação, o tempo
do runtime e os bytes RPC por Guest, com o instante da última atividade do
relay. O tempo do runtime soma leitura de disco, envio, alocação e inicialização
do contexto. Tráfego RPC pode incluir mensagens de controle. Uma substituição
do relay invalida a medição daquele Guest.

No **Chat**, os bytes até o primeiro evento e após esse evento correspondem
à geração, com o modelo já carregado. Para medir a rede em ambos os sentidos,
use o benchmark de cada Guest e habilite
`NODEXLM_RPC_DIRECTIONAL_BENCH=1` no Host.

## Guest Linux com GPU dedicada + RAM (modo automático)

O CLI `nodexlm guest --backend auto --debug` procura primeiro uma GPU
dedicada com VRAM livre conhecida, usa o bundle **Vulkan verificado** no Linux
AMD64 quando disponível e passa para CPU se o bundle ou o driver não estiver
operacional. Com uma GPU dedicada válida, o worker descobre os dispositivos
nativos do GGML e expõe `Vulkan0,CPU` (ou o nome real equivalente), sem usar
dois processos RPC/túneis distintos. Para testes individuais use
`--backend vulkan --rpc-device Vulkan0` e
`--backend vulkan --rpc-device Vulkan0,CPU`. O modo manual é preservado.

A partir da informação autenticada no heartbeat, o Host sabe a ordem de
dispositivos e orça **VRAM dedicada e RAM separadamente**, com reserva em
ambos. No modo de velocidade, o modelo que cabe no Host fica no Host,
a menos que haja benchmark controlado comparável favorecendo o Guest.
Ao distribuir, o Host aplica `--device RPC0` se a parte remota do modelo e
contexto couber na VRAM de forma conservadora. Quando não couber,
inclui a CPU remota (`--device RPC0,RPC1`) e passa proporções
`--tensor-split` para priorizar a VRAM e usar RAM como complemento.
O painel **Ver plano** indica GPU, GPU + RAM ou RAM, com os budgets.

- Cada RTX 2060 tem aproximadamente 6 GiB físicos de VRAM, mas a
  capacidade utilizável é menor e varia com a ocupação, buffers e contexto.
- GPU e RAM **não** são somadas em Android/iGPU com memória compartilhada.
  Nodes com metadata RPC antiga continuam com a seleção nativa conservadora.
- Os índices `RPC0, RPC1` são do **processo llama-server no Host**, não o
  `Vulkan0` local usado no Guest.
- A distribuição real de tensors é determinada pelo llama.cpp. O plano é uma
  estimativa com limite conservador, não promessa de que o GGUF caberá.
- O suporte automático à escolha de GPU para CLI é inicialmente limitado
  ao bundle RPC Vulkan Linux AMD64 com memória dedicada detectável. Backend
  `cpu`, `vulkan` e dispositivos específicos podem ser escolhidos manualmente
  nos demais ambientes.

**Comparação recomendada:** no mesmo prompt/contexto execute Host local,
Guest Vulkan (apenas GPU), auto GPU+RAM, e capacidade distribuída, registrando
TTFT, decode nativo, média total, RAM/VRAM e as camadas do plano. A inferência
híbrida pode reduzir tokens/s se parte da geração passar pela CPU; prefira GPU
sozinha sempre que houver capacidade suficiente.


O benchmark de rede usa um túnel TLS ocioso por par marker-2 (warmup + 1–3 pares medidos); recomenda-se quatro túneis ociosos. Com apenas um, aguarda a reconexão autenticada para medir o segundo par. Cada par tem limite de 5 s, operação inteira de 15 s. `samples` informa a quantidade real; dispersão zero com uma amostra não demonstra estabilidade. Não mede tokens/s.

`NODEXLM_RPC_DIRECTIONAL_BENCH=1` no Host habilita medições separadas de 1 MiB em cada direção após o par legado, somente em túneis que anunciaram `directional-v1` no CONNECT autenticado. A taxa de eco permanece comparável; taxas direcionais incluem latência de confirmação. O limite de 5 s por par e 15 s total permanece. Guests legados continuam marker 2. Não representa tokens/s nem throughput de GPU.

### Compressão experimental do transporte RPC (Go Host/Guest)

Defina `NODEXLM_RPC_COMPRESSION=1` em ambos os processos. Apenas o CONNECT autenticado que anuncia `deflate-v1` usa marker 4; os demais mantêm o fluxo nativo original. Frames de até 64 KiB usam DEFLATE independente quando ≥16 KiB e a economia supera 12,5%; dados incompressíveis e comandos pequenos são enviados sem compressão. Não há quantização ou alteração numérica de ativações. Contadores `framed_wire_bytes_*` e `framed_native_bytes_*` permitem medir redução de bytes da camada de framing, sem incluir overhead TLS/TCP. Desabilitado por padrão, inclusive no Android, até validação de consumo de CPU/RAM e throughput em hardware real. Não é batching ou instrumentação por token.

Android: o transporte Rust anuncia `directional-v1` e negocia `deflate-v1` quando habilitado. O Host escolhe o marcador raw ou comprimido no túnel autenticado. A afinidade opt-in restringe apenas a thread do servidor RPC CPU-only antes da criação de backends, dentro do cpuset permitido e respeitando o número de threads escolhido. Workers descendentes podem herdar a máscara, mas GGML pode sobrescrevê-la; não é garantia de afinidade de cada worker. Nenhuma mudança de padrão ou alegação de ganho físico.

Android: cache limitado e isolado por pareamento/revisão; desligar e reiniciar remove o cache. Compressão Rust implementa o mesmo framing deflate-v1 do Host Go com zlib da plataforma, sem nova dependência Cargo. Validação física de consumo e cache ainda pendente.

### Afinidade estrita dos workers Android (opt-in)

Quando o Guest CPU-only encontra uma topologia heterogênea e consegue restringir o servidor aos núcleos rápidos permitidos pelo sistema, o backend CPU recebe um pool GGML próprio, com `strict_cpu`, máscara limitada ao cpuset e polling desativado. O pool pertence ao ciclo de vida do servidor e é liberado após os backends. Se os símbolos não estiverem disponíveis ou a máscara não comportar todas as threads, mantém-se a afinidade herdada do servidor. O modo GPU/híbrido não é alterado. Medição em aparelhos físicos continua necessária.

## Benchmark A/B em hardware real (opt-in)

O script `scripts/benchmark-cluster.py` coleta **Host isolado** e **cluster**
no mesmo GGUF, com três execuções nativas internas por rodada e 2–10 rodadas
distribuídas. Exige `fingerprint`, `rate_basis` e topologia congelada; rejeita
mudança de runtime, contadores RPC reiniciados e diferenças de base de medição.
Não altera configuração, não carrega pesos de sites externos e não executa
comandos de sistema. É preciso descarregar os modelos antes do benchmark.

```sh
export NODEXLM_ADMIN_TOKEN='<token-do-host>'
python3 scripts/benchmark-cluster.py \
  --url http://127.0.0.1:8787 \
  --model modelo.gguf --rounds 3 \
  --output cluster-ab.json
```

Para um Host remoto com TLS privado, use `--url https://IP:8443` e
`--ca-cert /caminho/para/server.crt`; HTTP não é permitido fora do loopback.
`--guest <ID_SHA256>` mede Guests individualmente; `--cluster-only` registra
o cluster quando o modelo não cabe inteiramente no Host, sem inventar a
aceleração relativa. As credenciais são recebidas exclusivamente por variável
de ambiente; o relatório JSON é gravado atomicamente com permissão 0600.

O relatório contém medianas de **decode nativo ou ponta a ponta**, sempre
rotuladas conforme o backend, e os deltas de bytes/escritas dos túneis por
Guest em cada rodada. Esses deltas representam atividade de transporte,
**não** tempo de cálculo GPU/CPU. Compare também temperatura, throttling,
RAM/VRAM, consumo elétrico e carga concorrente dos dispositivos medidos;
essas leituras não são inventadas ou coletadas pelo script.

Com uso de reasoning, as contagens separadas só são reportadas quando a API
nativa as fornecer. A taxa opcional `observed_reasoning_tokens_per_second`
usa a janela entre os eventos de reasoning e primeiro texto, com as contagens
reais de tokens da API. `observed_answer_tokens_per_second` usa o intervalo
entre primeiro e último evento de texto. Ambas possuem
`phase_rate_basis=sse_event_window`; são **taxas de janela observadas**,
não tempo exato por token nativo. Quando as fases se intercalam ou falta
contagem confiável, não são calculadas.

## Benchmark público — painel Web

A seção **Benchmarks** usa a configuração salva e os endpoints autenticados
existentes. Perfis: padrão (3 requisições), ampliado (contextos curto/médio/longo,
quando suportados), A/B (Host + 2–10 rodadas de cluster) e capacidade
(cluster sem baseline local). Descarregue todos os modelos antes de iniciar.
Para forçar uma distribuição real, salve a estratégia Capacidade.

Cada rodada padrão retém as três medições individuais além da mediana.
Os gráficos distinguem decode nativo, ponta a ponta, prefill, carga e, quando
reportados, janelas SSE. Exportação JSON preserva as medições individuais;
CSV resume as rodadas. Histórico da sessão limitado a dez relatórios;
o cache do Host retém a última medição por modelo/alvo por até 24 h.
Não há upload automático nem dependência de biblioteca de gráficos.

O fingerprint identifica configuração e metadados do arquivo local, não é
SHA-256 dos pesos. Para publicar, registre também hash de cada shard,
revisão do modelo, hardware, runtime/commit, rede e condições de teste.
Veja [metodologia pública](../benchmarks/METHODOLOGY.md).

## Divisão híbrida por camada

O planejamento RPC com topologia conhecida usa contagem de camadas como
unidade única de `--tensor-split`, sem misturar MiB de capacidade com MiB
atribuídos. A fatia do Guest é dividida GPU primeiro e CPU/RAM para o restante,
respeitando orçamentos independentes e estimativa de KV/contexto. Um Guest
de zero camadas não recebe peso artificial. Benchmarks de Guest individual
usam a mesma política que a inferência, inclusive GPU única com CPU exposta.
O painel mostra as camadas estimadas por dispositivo, separadas dos limites
de memória. Não é confirmação de bytes nativos alocados.

Preencher RAM desnecessariamente pode reduzir tokens/s: decode é sequencial.
A estratégia Capacidade privilegia memória agregada; Velocidade usa medições
comparáveis do Host e Guests. Validar em hardware real antes de alegar ganhos.

The planner also checks a conservative VRAM-priority alternative between
selected Guests. It preserves the Host share and manual primary choice,
requires all selected native device budgets, and accepts the alternative
only if feasible and more GPU layers are available (or baseline was
infeasible). Remaining CPU layers use available RAM without guessing CPU
throughput. Compare A/B in physical hardware; no speed gain is guaranteed.
