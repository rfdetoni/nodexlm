# Guia do Guest desktop (Linux, Windows e macOS)

O Guest RPC recebe do Host tensores e operações correspondentes às camadas atribuídas. Não é necessário armazenar o GGUF completo no Guest.

## Instalar e parear

```sh
curl -fsSL https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.sh | sh
nodexlm version
nodexlm guest
```

Para Windows e macOS, instale a CLI conforme [Instalação](../INSTALL.md); os comandos abaixo são os mesmos no PowerShell ou terminal.

Na primeira execução, o comando procura Hosts na LAN e solicita o código de 8 caracteres. Depois de parear, as credenciais são reutilizadas.

Para escolher CPU ou informar manualmente o Host:

```sh
nodexlm guest --backend cpu
nodexlm guest --server https://192.168.1.100:8443 --backend cpu
```

O backend `vulkan` depende de GPU/driver compatível e, conforme a plataforma, de um runtime compilado separadamente. O modo `auto` usa CPU como caminho seguro padrão em Linux.

## RAM e VRAM

O Guest coleta RAM do sistema e dados disponíveis da GPU e envia heartbeats autenticados periodicamente ao Host. Alguns drivers e GPUs integradas não fornecem métricas confiáveis de VRAM; nesse caso o valor pode permanecer desconhecido. A RAM reportada durante o pareamento pode mudar depois da inicialização.

No Host, confira os Guests na tela **Dispositivos** e verifique se o dispositivo aparece como RPC pronto.

## Falha por libggml.so.0

Atualize o executável e reinicie o Guest:

```sh
curl -fsSL https://raw.githubusercontent.com/rfdetoni/nodexlm/main/install.sh | sh
nodexlm guest --backend cpu
```

O NodexLM procura bibliotecas GGML ao lado do `ggml-rpc-server`, sem `sudo` nem configuração global de `LD_LIBRARY_PATH`. Caso o pacote esteja incompleto, consulte o guia de diagnóstico para baixar novamente **somente** os binários do runtime.

## Recomendações

Mantenha a mesma revisão nativa e ABI, definidas em [revision.json](../internal/llamaruntime/revision.json), entre Host e Guests e prefira rede Ethernet para cargas maiores. A divisão de camadas por RPC depende da largura de banda e pode ser mais lenta que a execução em um único computador.

Leia [Instalação](../INSTALL.md) e [diagnóstico](GUIA_DIAGNOSTICO.md).

## Escolher o dispositivo nativo

`nodexlm guest --rpc-device CPU` força execução CPU mesmo quando um bundle também inclui GPU. Isso é útil em VMs ou drivers que anunciam uma GPU sem suportar as operações do modelo. `--backend cpu` também seleciona CPU; em instalação automática Linux CPU, o heartbeat não oferece VRAM de uma GPU não utilizada como orçamento RPC.

Em macOS, o bundle Metal inclui fallback CPU, mas a GPU paravirtual dos runners de CI não suporta todas as operações (como RMS_NORM). O teste automatizado desse bundle usa CPU e socket Unix; aceleração Metal exige hardware Apple/driver compatível.

## Host rejeita heartbeat com HTTP 401

O Guest possui um ID/token salvo, mas o Host atual não o reconhece (por exemplo, após revogação ou recriação do registro). Pare o Guest, gere um novo código no Host com `nodexlm pairing` e execute:

```sh
nodexlm guest --rejoin --server https://IP_DO_HOST:8443 --code CODIGO_NOVO --backend cpu
```

A opção `--rejoin` substitui `agent.json` somente depois de validar o código temporário, a identidade TLS do Host e receber novas credenciais. Uma tentativa inválida não substitui o pareamento existente. Sem `--rejoin`, credenciais existentes continuam protegidas. O comando `guest` agora verifica autorização com um heartbeat antes de baixar/iniciar o RPC, mostrando uma orientação específica se receber 401.

## Captura de logs do Guest

```sh
nodexlm guest --backend cpu --debug
# outro terminal:
tail -f "${NODEXLM_HOME:-$HOME/.nodexlm}/logs/guest.log"
```

No modo debug, os eventos de heartbeat, túnel e a saída do servidor GGML ficam em um arquivo local privado e com rotação. Não compartilhe tokens ou caminhos pessoais por acidente.

Para experimentar a contagem de núcleos rápidos, use `nodexlm guest --thread-policy performance`. O padrão usa cores físicas e `--threads N` mantém prioridade. Em CPU homogênea ou sem telemetria confiável, a política performance do Guest também usa cores físicas (máximo 256). Não altera afinidade.


CUDA experimental: `nodexlm guest --backend cuda` seleciona uma GPU CUDA inicializada, sem fallback silencioso para CPU. No Linux pode compilar o par fixado com toolkit CUDA, CMake e compilador compatíveis. Em outros sistemas, use `--rpc-bin` com binário nativo correspondente. Para múltiplas GPUs, selecione com `--rpc-device` ou `CUDA_VISIBLE_DEVICES`; posicionamento automático por placa e bundles CUDA não são certificados.

## Windows e macOS: primeira conexão

- Windows: abra um PowerShell separado do Host; execute `nodexlm guest --backend cpu`. Autorize a conectividade de saída ao Host na rede confiável. Vulkan exige driver e bundle/runtime correspondente.
- macOS: comece com `nodexlm guest` (auto) ou `nodexlm guest --backend cpu`; `--backend metal` exige runtime Metal compatível. Apple Silicon e Intel não têm necessariamente os mesmos bundles.
- Todos: `nodexlm guest --help` lista os parâmetros disponíveis. O Guest deve aparecer como RPC conectado em **Dispositivos** antes de aplicar um modelo distribuído.
- Não confunda `join` (cadastro), `node` (worker de modelo inteiro) e `guest` (RPC padrão). Outros motores via `guest --engine` são workers independentes; não somam camadas GGML ao cluster.

Veja [CLI](CLI_REFERENCE.md), [Guia visual](GUIA_VISUAL.md) e [Instalação](../INSTALL.md).
