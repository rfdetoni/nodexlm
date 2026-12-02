# Guia visual do painel e Android

[Índice](DOCUMENTATION.md) · [Instalação](../INSTALL.md) · [Host](GUIA_HOST.md)

O painel real é servido em http://127.0.0.1:8787. As descrições seguem os controles definidos em [index.html](../internal/dashboard/static/index.html). O menu é em português; o Android tem recursos PT/EN. As 20 [capturas reais](screenshots/README.md) foram geradas com o Host Go em ambiente isolado, sem modelo carregado nem Guests. Não representam aceite físico.

## 1. Acessar painel

![Acessar painel — console Web desktop](screenshots/desktop-login.png)

[Versão mobile Web](screenshots/mobile-login.png).

No Host, inicie `nodexlm host`. Em outro terminal execute `nodexlm web-token`, copie o token e use **Entrar no painel**. A credencial administrativa não é o código de pareamento. A sessão fica nesta aba; o histórico do chat é local ao navegador.

## 2. Visão geral

![Visão geral — console Web desktop](screenshots/desktop-overview.png)

[Versão mobile Web](screenshots/mobile-overview.png).

Confira estado do cluster, modelo carregado, recursos e atalhos. Se nenhum modelo estiver carregado, comece pela biblioteca.

## 3. Modelos

![Modelos — console Web desktop](screenshots/desktop-models.png)

[Versão mobile Web](screenshots/mobile-models.png).

Pesquise modelos, confira compatibilidade estimada, baixe um GGUF ou importe um diretório do Host. Use os arquivos completos; para shards, selecione a primeira parte original. O arquivo permanece em disco até carregar o modelo. Veja [modelos](GUIA_MODELOS.md).

## 4. Inferência

![Inferência — console Web desktop](screenshots/desktop-inference.png)

[Versão mobile Web](screenshots/mobile-inference.png).

- **Modelo e execução:** modelo, motor, threads, contexto, prefill, slots e cache de prompt.
- **Memória:** mmap/mlock/Direct I/O, lazy mode, NUMA e camadas GPU. Mantenha padrões até obter uma referência.
- **Distribuição:** marque distribuição somente com Guests RPC prontos. **Velocidade** minimiza nós/latência; **Capacidade** prioriza memória. Nó principal prioriza pesos, não muda o servidor Host.
- **Otimização:** Flash Attention, KV F16/Q8/Q4, batch/microbatch e scheduler nativo experimental.
- **Especulação e visão:** n-gram ou draft no Host, projetor compatível; não são ganhos garantidos.
- **MoE:** experts CPU e cache conforme modelo; compare antes/depois.

Clique **Salvar configuração**, **Ver plano**, **Carregar modelo**. Acompanhe residentes, topologia carregada e atividade. Plano é estimativa; a topologia carregada descreve o que iniciou. Para trocar configuração, descarregue conforme exigido pelo runtime.

## 5. Dispositivos

![Dispositivos — console Web desktop](screenshots/desktop-cluster.png)

[Versão mobile Web](screenshots/mobile-cluster.png).

Gere **Novo código de pareamento**; QR opcional usa convite temporário. Os cartões mostram recursos e estado dos dispositivos. Confirme RPC conectado, não apenas heartbeat. Use o menu do dispositivo para medições/gestão quando disponível. Migração de coordenador é avançada; não execute sem ler o procedimento e preservar dados.

## 6. Benchmarks

![Benchmarks — console Web desktop](screenshots/desktop-benchmark.png)

[Versão mobile Web](screenshots/mobile-benchmark.png).

Descarregue modelos, selecione o alvo/perfil e execute. Acompanhe etapas, resultado e histórico recente. Compare parâmetros e modelo idênticos; não confunda RTT/eco com velocidade de geração.

## 7. Diagnóstico

![Diagnóstico — console Web desktop](screenshots/desktop-observability.png)

[Versão mobile Web](screenshots/mobile-observability.png).

Consulte observabilidade, RTT, reconexões, falhas e capacidades. Ausência de métrica não significa zero. Use `nodexlm doctor` e logs para correlacionar falhas.

## 8. Decisões

![Decisões — console Web desktop](screenshots/desktop-decisions.png)

[Versão mobile Web](screenshots/mobile-decisions.png).

System One opera decisões tipadas com modelos compatíveis. Configure/selecione o modelo, examine executores, envie estado/pergunta e confira resposta tipada. Consulte [DECISION_MODELS.md](DECISION_MODELS.md).

## 9. Chat

![Chat — console Web desktop](screenshots/desktop-chat.png)

[Versão mobile Web](screenshots/mobile-chat.png).

Selecione um modelo residente, envie a mensagem e acompanhe streaming, tempo, velocidade e tráfego por Guest quando disponível. **Parar** cancela a geração. TTFT de primeiro evento pode incluir reasoning; tempo até primeiro texto é outra métrica. Apagar histórico exige confirmação.

## 10. Imagens

![Imagens — console Web desktop](screenshots/desktop-images.png)

[Versão mobile Web](screenshots/mobile-images.png).

Modo separado de geração local: exige `sd-cli` e `NODEXLM_SD_MODEL` no Host. Descarregue LLMs conforme indicado, informe descrição, resolução e passos. Não equivale a uma API multimodal universal.

## 11. Android

1. Instale o [APK beta oficial](https://github.com/rfdetoni/nodexlm/releases/tag/android-debug).
2. Abra **Cluster**, informe o código/convite e endereço HTTPS do Host se necessário.
3. Ative **Guest RPC**, confira notificação e escolha CPU/Vulkan conforme hardware.
4. Em **Ajustes**, preserve RAM mínima, ajuste contribuição e threads; valide bateria/temperatura.
5. Em **Atualizações**, use o canal beta quando disponível. Não desinstale a cada atualização.

Para capturas reais de Android, use um aparelho de testes sem dados pessoais. Com ADB e autorização USB:

```sh
adb devices
adb exec-out screencap -p > android-cluster.png
```

Abra a tela que deseja capturar antes de executar. Revise códigos, QR, IP, nomes e credenciais antes de publicar. Este procedimento não comprova inferência nem funcionamento em segundo plano.

## 12. Gerar capturas reais automaticamente (desktop e mobile Web)

O script [capture-dashboard.py](../scripts/capture-dashboard.py) usa o binário real e Chromium via Playwright. Ele inicia um Host temporário em loopback, com diretório vazio, credenciais descartáveis e sem carregar modelos; captura o estado inicial de login e das nove áreas do console em desktop (1440×1000) e mobile (390×844). As imagens representam a instalação inicial, não um cluster ativo. Não adiciona dependência ao aplicativo. O workflow de documentação visual é isolado, sob demanda ou em mudanças do gerador e do painel.

Na raiz do repositório, Linux/macOS:

```sh
go build -o nodexlm ./cmd/nodexlm
python3 -m venv .venv-docs
. .venv-docs/bin/activate
python -m pip install playwright
python -m playwright install chromium
python scripts/capture-dashboard.py --binary ./nodexlm --output build/docs-screenshots
```

No Windows, compile `nodexlm.exe`, ative `.venv-docs\Scripts\Activate.ps1` (ou invoque o Python da venv diretamente) e passe `--binary .\nodexlm.exe`.

O script gera PNGs e um índice Markdown no diretório de saída (`build/docs-screenshots` no exemplo). Compare com as capturas versionadas em [screenshots](screenshots/README.md) e substitua apenas após revisão. Caminhos locais, credenciais/pareamento e nomes dos dispositivos são mascarados; métricas visíveis correspondem ao Host descartável. As capturas registram o viewport inicial de cada tela; para seções abaixo da dobra, capture também manualmente após rolar. Revise visualmente todas as imagens antes de adicioná-las ao Git; use uma máquina/VM descartável e sem outros serviços NodexLM ativos. Se precisar mostrar um modelo carregado, faça captura manual separada em ambiente de teste e identifique hardware/modelo/versão e eventuais anonimizações.

### Capturas via GitHub Actions

No [workflow Documentation screenshots](https://github.com/rfdetoni/nodexlm/actions/workflows/docs-screenshots.yml), escolha uma execução aprovada e baixe o artefato `nodexlm-docs-screenshots` (retenção de 14 dias). O job compila apenas o Host Go e usa o Chromium instalado no runner, quando disponível. Não baixa GGUFs, não recompila runtimes nem APKs e não escreve no repositório. Para executar manualmente, use Run workflow quando o workflow estiver na branch padrão. O diretório de saída local deve estar vazio; para reutilizar Chromium instalado, passe `--chromium-executable /caminho/chromium`.

**Proveniência:** as capturas versionadas foram produzidas no [run 46976526272](https://github.com/rfdetoni/nodexlm/actions/runs/46976526272) de 02/12/2026, usando a revisão `88679224`. O PNG mobile do chat inclui a correção do seletor de modelo. A interface nativa Android ainda não foi capturada. As capturas são do viewport inicial, sem simulação de um cluster ativo.

[English visual guide](en/VISUAL_GUIDE.md).
