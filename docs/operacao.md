# Operação da coleta

[← README](../README.md)

## Configuração

| Variável | Comportamento |
| --- | --- |
| `NVIDIA_API_KEY` | Habilita a rota direta da API NVIDIA. |
| `DISTILL_SEEDS` | Caminho de entrada. Padrão `seeds.jsonl`. |
| `DISTILL_OUTPUT` | Caminho da saída incremental. Padrão `dataset_nvidia_distill.jsonl`. |
| `DISTILL_MAX_TOKENS` | Limite por geração. Padrão `1024`. |
| `DISTILL_NVIDIA_TIMEOUT` / `DISTILL_NVIDIA_CONNECT_TIMEOUT` | Limites de resposta e conexão da API, em segundos. Padrões `300` e `30`. |
| `DISTILL_HIBERNATE_BASE` / `DISTILL_HIBERNATE_MAX` | Espera inicial e teto após HTTP 429, em segundos. Padrões `60` e `1800`. |
| `DISTILL_PLAYGROUND` | Use `1` para habilitar a coleta pelo playground autenticado. Veja o [cliente e a reautenticação](../proxy/README.md#cliente-do-playground-da-nvidia). |
| `DISTILL_WARP` / `NVIDIA_API_KEY_2` | Rota opcional com chave própria. `0` mantém o padrão direto, `1` habilita a rota adicional e `only` desativa a rota direta. Depende de um cliente WARP configurado. |

O coletor acrescenta as respostas ao JSONL e bloqueia o arquivo de saída contra outra instância. Depois de parar a coleta, retome usando os mesmos caminhos. Para consultar o progresso uma única vez, use `bun progress.ts --once` com os mesmos valores de `DISTILL_SEEDS` e `DISTILL_OUTPUT`.

## Serviço de usuário

As [unidades systemd](../systemd/) são referências da instalação original. Revise `WorkingDirectory`, `ExecStart`, `PATH` e as rotas habilitadas para sua máquina antes de instalá-las em `~/.config/systemd/user/`. A unidade usa `~/.config/distill-llm/credentials.env` para as credenciais. Restrinja o arquivo ao seu usuário.

Depois de instalar as unidades ajustadas:

```bash
systemctl --user daemon-reload
systemctl --user enable --now distill-llm.timer
systemctl --user status distill-llm.timer
journalctl --user -u distill-llm.service -f
```

O timer agenda a primeira coleta um minuto após o início do gerenciador de usuário e as seguintes dez minutos após a unidade ficar inativa. Use `./restart` para solicitar o reinício da coleta e `./reauth` se o playground exigir novo login. O [README do proxy](../proxy/README.md) explica como a sessão do navegador é renovada.
