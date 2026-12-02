# Guia do Host e painel Web

O Host coordena o cluster, gerencia o GGUF e oferece interface administrativa local.

## Inicializar

```sh
nodexlm host
```

Na primeira inicialização, o programa gera credenciais locais, certificado TLS e um código temporário de pareamento.

Abra outro terminal **no Host**:

```sh
nodexlm web-token
```

Acesse **http://localhost:8787** e informe o token. Ele é diferente do código de 8 caracteres exibido no terminal.

## Conectar dispositivos

- Linux: instale a CLI no outro computador e execute `nodexlm guest`.
- Android: abra a aba **Cluster**, informe o código temporário e ative **Guest RPC**.
- Para renovar o código, execute `nodexlm pairing` no Host.

O coordenador usa HTTPS na porta **8443**; a descoberta automática usa UDP **46465**. O mDNS anuncia `nodexlm.local` e `_nodexlm._tcp.local` quando a rede privada IPv4 permite multicast. A descoberta UDP continua disponível. A UI administrativa permanece no loopback e não deve ser publicada na Internet.

## Selecionar e aplicar um modelo

1. Abra **Modelos** no painel.
2. Pesquise modelos GGUF ou selecione um já salvo/importado.
3. Observe tamanho, compatibilidade estimada e progresso do download.
4. Habilite **Distribuir o modelo entre os Guests RPC conectados** antes de carregar o modelo se desejar inferência em múltiplos dispositivos.
5. Carregue o GGUF e verifique as métricas dos Guests.

O Host decide como carregar os tensores conforme o backend GGML e a memória disponível. A quantidade anunciada de RAM/VRAM é uma métrica, não uma garantia de que todo o espaço será utilizável.

## Segurança e manutenção

Não envie `nodexlm web-token`, certificados privados ou dados de `~/.nodexlm` para terceiros. Para revogar um dispositivo, identifique-o por `nodexlm nodes` e utilize `nodexlm revoke --id ID`.

Mais detalhes: [pareamento e segurança](PAIRING.md) e [diagnóstico](GUIA_DIAGNOSTICO.md).

## Modelos residentes, chat e medições

Use **Carregar adicional** para manter outro modelo no Host, respeitando o orçamento de memória e o limite total de quatro. O principal pode distribuir camadas; modelos adicionais usam processos e KV próprios no Host. O GGML fixado aceita apenas um cliente de modelo por Guest, portanto múltiplos modelos distribuídos simultâneos no mesmo Guest não são suportados.

No chat, escolha o modelo residente, temperatura e limite de tokens. As respostas chegam incrementalmente; **Parar** cancela a solicitação. O histórico persiste neste navegador e só é excluído após confirmação. A reutilização de prefixo mantém KV por modelo, sem compartilhar estado entre modelos diferentes.

**Ver plano** mostra camadas, pesos, KV F16 estimado e medições recentes. **Medir rede** mede RTT/eco pelo túnel TLS; **Medir inferência** executa uma carga real e exige descarregar os modelos. Pela CLI: `nodexlm bench --model MODELO [--node ID]`. O gráfico usa amostras medidas; banda de eco não é convertida em tokens/s.

## Diagnóstico do Host

```sh
nodexlm host --debug --web-addr 127.0.0.1:8788
# outro terminal:
tail -f "${NODEXLM_HOME:-$HOME/.nodexlm}/logs/host.log"
```

Acesse o Console Web na porta escolhida, usando os menus funcionais. O log não grava o corpo das requisições HTTP ou tokens de autenticação, mas a saída do runtime nativo pode conter informações internas do modelo, caminhos e IPs. Compartilhe apenas trechos revisados.

## Monitoramento de recursos (Host e Guests)

A tela **Dispositivos** mostra cartões de recursos atualizados aproximadamente
a cada 5 segundos, enquanto a aba estiver aberta. Guests RPC Go e Android
enviam amostras por heartbeats autenticados periódicos, sem nova porta
ou credencial. O Host recolhe suas próprias métricas quando consultado.

- **CPU %**: uso total do dispositivo entre leituras de contadores do sistema.
  A primeira amostra não tem percentual; se o Android não disponibilizar
  `/proc/stat`, a CPU aparece como **Indisponível**.
- **RAM**: usada / total a partir da memória física informada pelo sistema.
  No Android, não altera o orçamento de alocação usado no modo GPU.
- **GPU %**: motor de computação quando o driver o expõe (NVIDIA
  `nvidia-smi`, AMD Linux `gpu_busy_percent`). Outras GPUs exibem
  **Indisponível**; presença de uma GPU não significa 0% de uso.
- **VRAM**: usada / total quando o driver fornece ambas. Em GPUs integradas
  a memória pode ser compartilhada com a RAM, portanto não some os valores.

O contador de `última comunicação` é um heartbeat, não a latência da rede.
Dispositivos offline não exibem valores antigos como leituras atuais.

Durante o carregamento, **Cancelar carregamento** solicita o encerramento real do processo nativo pela API administrativa. O painel mantém estado cancelando até o cleanup; arquivos GGUF permanecem intactos. Não cancela benchmark/autotune/microbenchmark. Ctrl+C no CLI cancela o contexto do serviço.

A área Topologia carregada usa os argumentos do runtime que efetivamente iniciou, com faixas/bytes estimados por camadas (metadados GGUF quando disponíveis). Atividade é amostrada a cada 200 ms, por demanda, somente no workspace Inferência visível e quando há geração admitida; janela de 2 s, participação de bytes RPC (não utilização de GPU). Host inferido apenas sem delta remoto comparável; fase desconhecida em fluxos sem primeiro evento observado. O Chat mostra bytes por Guest da resposta quando disponíveis. Não é rastreamento por token.

## Estratégia de distribuição e configuração inicial

Comece com o motor llama.cpp, contexto de 2048 tokens, GPU automática ou CPU para diagnóstico, um slot, batch e microbatch no padrão, F16 para KV e especulação desligada. São valores iniciais de teste, não uma receita ideal para todo modelo.

1. Em **Inferência**, selecione o GGUF e salve os ajustes.
2. Carregue o modelo sem distribuição e registre TTFT e decode de uma conversa curta.
3. Descarregue; confirme RPC conectado nos dispositivos; habilite distribuição e selecione **Velocidade** ou **Capacidade**.
4. Salve, clique **Ver plano** e examine estimativas; carregue e acompanhe a topologia efetiva.
5. Compare com o mesmo modelo/prompt/contexto. Velocidade pode manter o modelo no Host; Capacidade pode usar mais Guests para caber na memória, mas não garante ganho de tokens/s.

O planejador de velocidade só prefere um Guest inteiro quando há benchmark comparável suficiente; não force nós lentos só para aumentar a quantidade de aparelhos. Não altere runtime com modelos residentes.

## Todas as telas

O [guia visual](GUIA_VISUAL.md) cobre Visão geral, Modelos, Inferência, Dispositivos, Benchmarks, Diagnóstico, Decisões, Chat e Imagens, incluindo o procedimento de captura do painel real. Para API, configure uma credencial de inferência separada ([OpenAI](OPENAI_COMPATIBILITY.md)).
