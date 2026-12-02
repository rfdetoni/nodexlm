# Documentação do NodexLM

[README](../README.md) · [English index](en/INDEX.md) · [Releases](https://github.com/rfdetoni/nodexlm/releases)

## Comece aqui

| Etapa | O que fazer | Guia |
|---|---|---|
| 1 | Instalar a CLI ou APK, conferir versão | [Instalação](../INSTALL.md) |
| 2 | Iniciar Host, entrar no painel | [Host](GUIA_HOST.md) |
| 3 | Importar ou baixar GGUF pequeno | [Modelos](GUIA_MODELOS.md) |
| 4 | Testar chat sem distribuição | [Guia visual](GUIA_VISUAL.md) |
| 5 | Parear Guest desktop/Android | [Desktop](GUIA_GUEST_LINUX.md) · [Android](GUIA_ANDROID.md) |
| 6 | Confirmar RPC, distribuir, comparar | [Backends](INFERENCE_BACKENDS.md) · [Otimização](INFERENCE_OPTIMIZATION.md) |
| 7 | Integrar aplicações | [OpenAI](OPENAI_COMPATIBILITY.md) · [System One](DECISION_MODELS.md) |
| 8 | Operar, atualizar e diagnosticar | [CLI](CLI_REFERENCE.md) · [Diagnóstico](GUIA_DIAGNOSTICO.md) · [Operação](OPERATIONS.md) |

## Conceitos essenciais

- **Host:** coordena, armazena GGUF, inicia o runtime, serve o console/API e controla a alocação.
- **Guest RPC:** disponibiliza dispositivos nativos por túneis autenticados; recebe tensores/operações, não precisa do GGUF completo.
- **Worker independente:** executa um modelo inteiro e recebe trabalhos; não equivale à distribuição de camadas.
- **GGUF:** formato do modelo; quantização, arquitetura e suporte nativo influenciam memória e qualidade.
- **KV cache:** memória de contexto durante a geração; cresce com contexto e arquitetura.
- **Runtime:** processo de inferência. A CLI/painel não é o motor. Motores alternativos têm contratos diferentes.

```mermaid
sequenceDiagram
  participant U as Operador
  participant H as Host
  participant G as Guest
  U->>H: Inicia Host / obtém token
  G->>H: Pareamento + identidade TLS
  G->>H: Heartbeat e túnel RPC
  U->>H: Seleciona GGUF e salva configuração
  H->>G: Verifica compatibilidade e prontidão
  H->>G: Distribui tensores quando selecionado
  U->>H: Chat / API
  H->>G: Operações RPC do modelo
  G-->>H: Resultados
  H-->>U: Resposta incremental
```

## Referência técnica

[Segurança](../SECURITY.md) · [Pareamento](PAIRING.md) · [Model Hub](MODEL_HUB.md) · [MoE](MOE.md) · [Compatibilidade OpenAI](OPENAI_COMPATIBILITY.md) · [Decisões](DECISION_MODELS.md) · [Releases](RELEASE.md) · [Contribuição](../CONTRIBUTING.md).

## Como manter esta documentação

A fonte de verdade dos flags é `nodexlm <comando> --help` e [main.go](../cmd/nodexlm/main.go); das telas, [index.html](../internal/dashboard/static/index.html); das versões nativas e ABI, [revision.json](../internal/llamaruntime/revision.json); da distribuição pública, [RELEASE.md](RELEASE.md) e os workflows. Não repita versões fixas em guias estáveis. Roadmap e changelog são históricos, não uma matriz de compatibilidade atual.

Ao alterar uma tela, comando ou padrão, revise os guias em PT/EN e regenere capturas pelo [guia visual](GUIA_VISUAL.md). Diferencie teste sintético, compilação, screenshot, benchmark real e aceite físico. Não declare suporte universal baseado apenas em CI.
