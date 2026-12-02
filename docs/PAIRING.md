# Pareamento e segurança

O NodexLM oferece ingresso de dispositivos na **mesma rede local**, sem usar o token administrativo como credencial de Guest.

## Fluxo de pareamento

1. Execute `nodexlm host`. O Host cria um código temporário de 8 caracteres, válido por cerca de 10 minutos.
2. Em outra máquina execute `nodexlm guest`; no Android use **Cluster → Conectar com segurança**.
3. O Guest identifica o Host via UDP `46465` e verifica o vínculo do código com o certificado TLS.
4. Após o pareamento, recebe ID e credencial próprios, utilizados no HTTPS `8443` e nos túneis RPC.
5. Nas próximas conexões, as credenciais são reutilizadas sem informar o código novamente.

O código temporário **não** substitui `nodexlm web-token`, que é o acesso administrativo ao painel `localhost:8787`.

## Rede sem descoberta automática

```sh
nodexlm guest --server https://192.168.1.100:8443
```

No Android, informe o endereço HTTPS do Host e o código de pareamento.

No painel do Host, **Exibir QR Code** gera um convite de uso único com validade
de até dois minutos e o pin do certificado. Escaneie pelo Android. Para iOS ou
CLI, copie o convite e informe também o endereço HTTPS do Host. Na CLI, use
`nodexlm guest --server https://192.168.1.100:8443 --code -` e cole o convite
no prompt de entrada. Use o QR e o app Android da mesma revisão.

Um Guest desktop já pareado pode usar `--server` para registrar um novo endereço
do mesmo Host. O certificado, a identidade do cluster e o epoch precisam
corresponder ao cadastro existente. Em redes IPv6 com ULA diretamente conectada,
use um endereço como `https://[fd00::20]:8443` com o Host escutando em IPv6.

## Revogação

No Host:

```sh
nodexlm nodes
nodexlm revoke --id ID_DO_GUEST
nodexlm pairing
```

O comando `pairing` gera um novo código temporário e não substitui as credenciais dos Guests já registrados.

## Limites e recomendações

O fluxo de código curto combina código aleatório, compromisso criptográfico PBKDF2, TLS e verificação/fixação do certificado. **Não é um PAKE padronizado auditado** (por exemplo, SPAKE2+ ou OPAQUE). Ele deve permanecer restrito à LAN confiável; não exponha a porta do coordenador à Internet sem revisão de segurança.

Proteja o conteúdo de `~/.nodexlm` e não publique tokens, certificados ou logs com credenciais. Para acessar o painel de outra máquina, prefira um túnel SSH ao invés de abrir a interface administrativa na rede.

Os servidores RPC nativos escutam no loopback dos Guests; o tráfego do cluster passa por túneis TLS autenticados. Para detalhes operacionais, veja [Host](GUIA_HOST.md) e [Guest Linux](GUIA_GUEST_LINUX.md).

## Restringir também pela identidade completa

A CLI aceita `nodexlm guest --fingerprint SHA256_COMPLETO` e `nodexlm join --fingerprint SHA256_COMPLETO`. Obtenha esse fingerprint por um canal confiável fora da descoberta LAN (por exemplo, o diagnóstico do Host). Um digest diferente impede o cadastro antes de gravar credenciais.

No Android, o certificado importado ou já conhecido passa a restringir o próximo pareamento. Para trocar de Host deliberadamente, importe o certificado do novo Host primeiro. As leituras de certificado/JSON são limitadas; a expiração máxima anunciada também é verificada.

O KDF Go usa `crypto/pbkdf2` da biblioteca padrão e conserva os vetores Android. Essas melhorias não são uma auditoria PAKE. Veja [aceite de release](RELEASE.md).

## Credenciais distintas

| Credencial | Uso |
|---|---|
| Código temporário de 8 caracteres | Cadastro do Guest; expira |
| Convite QR | Cadastro de uso único com pin; expira |
| Token administrativo | Console e operações de gestão |
| NODEXLM_API_KEY | Inferência OpenAI restrita, configurada antes de iniciar o Host |
| Identidade/credencial do Guest | Heartbeats e túneis autenticados |

Use `--code -` para inserir convite no prompt quando aplicável; evite colocar segredos no histórico de shell. Para acesso remoto ao console, use o [túnel SSH](CLI_REFERENCE.md#rede-e-acesso-remoto).
