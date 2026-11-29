# NodexLM Benchmarks — metodologia v1

## Comparação reproduzível

Use a mesma revisão e SHA-256 de cada GGUF/shard, parâmetros de inferência,
hardware, runtime e backend. Registre versão/commit NodexLM, versão nativa,
threads, contexto, batch, microbatch, KV, flash attention, GPU layers e estratégia.
Registre RAM/VRAM físicas e se compartilhadas, rede (Ethernet/Wi-Fi, RTT,
throughput direcional), temperatura, alimentação e throttling. Não some RAM
com VRAM compartilhada. Não publique IPs, chaves, nomes de host ou IDs.

| Perfil | Procedimento |
|---|---|
| Speed | Host CPU/GPU e llama.cpp nativo; prefill, decode e ponta a ponta separados |
| Capacity | Modelo que não cabe no Host; registre o erro local e execução distribuída |
| Scaling | Host + 1/2/4/8 Guests; CPU, GPU, Android; registre placement real |
| Efficiency | Energia total via medidor externo, RAM/VRAM e temperatura por nó |
| Stability | 60 min, tela Android desligada, desconexão/reconexão; registre falhas |

Baseline CLI: use llama-bench da mesma revisão (consulte --help) e salve JSON.
Não compare diretamente taxa nativa com taxa ponta a ponta. Rode testes
externos equivalentes somente se modelo, hardware, contexto e parâmetros forem
compatíveis. Use a ferramenta scripts/benchmark-cluster.py para A/B automatizado.
O painel usa um warmup e três requisições de até 64 tokens por rodada;
o perfil ampliado acrescenta workloads de contexto. A/B mede Host uma rodada
e cluster 2–10 rodadas, com placement congelado. Para estudos formais, faça
execuções independentes e alterne a ordem A/B; não trate mediana de três
como p95. Registre todos os resultados, inclusive falhas e casos sem suporte.

## Publicação

Exporte JSON do painel, revise dados pessoais e acrescente metadados físicos
em um arquivo Markdown associado. Não publique relatórios privados do script
sem anonimização. O JSON público do painel exclui IDs e dados de transporte
brutos; deltas agregados por rodada incluem upload e inferência. O fingerprint não comprova identidade dos pesos; registre SHA-256
separadamente. Use o gerador estático para publicar tabelas dos resultados.
Não inclua resultados sintéticos na página oficial. Resultados enviados pela
comunidade são autodeclarados até reprodução independente.

## Stability and energy

The stability profile keeps the same engine loaded and repeats deterministic
requests for 1–60 minutes. The last request may cross the planned deadline.
Failures abort the measurement and must be documented. The exported rate
is aggregate output tokens divided by full measured inference wall time;
up to 60 representative request windows are retained, not a full trace.
Optional external Wh must refer to the whole measured test and include all
devices; warmup/load energy, if included, lowers the reported efficiency.
Host and Guest hardware snapshots before/after are not peaks; thermal status
is an Android status category, not degrees Celsius. No missing measurements
are replaced by zero.

## Independent A/B cycles

On an idle enrolled lab, run:

```sh
python3 scripts/benchmark-lab.py --model tiny.gguf --runs 3 --cluster-rounds 3 --output-dir reports/lab-ab
```

Set NODEXLM_ADMIN_TOKEN in the environment. The output parent must exist; the
script never overwrites an existing output directory. It alternates Host/cluster
order between independent loads, preserves completed cycles on measurement
failure and reports median/min/max/MAD rather than treating a small sample as p95.
Use --cluster-only if the model cannot fit the Host. Compare model shard SHA-256
and physical metadata separately; this harness does not establish physical GPU
support or benchmark whole-model remote adapters. No raw relay IDs, diagnostics
or credentials are exported by this harness.
