<!-- Aurea header -->
<div align="center">
  <img src="https://raw.githubusercontent.com/aurea-research/branding/main/assets/readme/research.svg" width="960" alt="Aurea">
  <h1>Aurea Inference Integrations</h1>
  <p>Local Chat Completions and the NVIDIA Playground client.</p>
</div>

The Rust proxy lives in the [models repository](https://github.com/aurea-research/models). The NVIDIA Playground client is also available from the research checkout.

O proxy escuta em `127.0.0.1:8787`. Configure a URL completa de Chat Completions e a chave de um provedor com acesso programático. Use o identificador de modelo desse provedor. O exemplo abaixo usa a URL da OpenRouter.

```bash
export UPSTREAM_CHAT_URL=https://openrouter.ai/api/v1/chat/completions
read -rsp 'Chave do provedor: ' UPSTREAM_API_KEY
export UPSTREAM_API_KEY
echo
cargo run --locked --manifest-path proxy/Cargo.toml
```

Em outro terminal, troque `MODELO_DO_PROVEDOR` e envie uma função de teste.

```bash
curl -NsS http://127.0.0.1:8787/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "MODELO_DO_PROVEDOR",
    "messages": [{"role": "user", "content": "Use get_temperature para consultar a temperatura em Recife."}],
    "tools": [{
      "type": "function",
      "function": {
        "name": "get_temperature",
        "description": "Consulta a temperatura em uma cidade.",
        "parameters": {
          "type": "object",
          "properties": {"city": {"type": "string"}},
          "required": ["city"]
        }
      }
    }],
    "tool_choice": "auto",
    "stream": true
  }'
```

Para clientes compatíveis com OpenAI, a base URL é `http://127.0.0.1:8787/v1`. Se o cliente exigir uma chave, use um valor local fictício. O proxy usa a chave configurada no servidor. Com streaming, o cliente recebe os fragmentos de `delta.tool_calls` que o provedor retornar. Cabe ao cliente executar a função e enviar o resultado com `role: "tool"` e o `tool_call_id` correspondente.

`PROXY_PORT` altera a porta. O corpo da requisição é limitado a 16 MiB. Qualquer processo local pode usar o proxy enquanto ele estiver ativo.

Para testar sem chave real, rode `cargo build --locked --manifest-path proxy/Cargo.toml` e depois `bun proxy/smoke.ts`.

## Cliente do playground da NVIDIA

O cliente usa a interface do playground. O comando `login` abre uma janela para autenticação manual. O comando `ask` abre o mesmo perfil dedicado em modo headless, preenche o campo de texto, clica em **Send** e imprime a resposta em texto.

```bash
cd proxy/playground
bun install --frozen-lockfile
bun run playground login
bun run playground models
bun run playground ask "Quanto é 2 + 2?"
bun run playground ask --model minimaxai/minimax-m3.1-flash "Quanto é 2 + 2?"
bun run playground ask --tools "Use name_a_color com #0055FF e resuma o resultado."
```

Na janela de login, conclua a autenticação, aceite os termos se aparecerem e resolva qualquer verificação que a NVIDIA apresentar. Se a verificação aparecer somente ao enviar uma mensagem, envie uma pela janela. Quando terminar, volte ao terminal e pressione Enter para fechar o navegador e gravar o perfil. Se o headless exigir nova verificação, volte ao comando `login`.

### Reautenticar com a destilação rodando

Com `DISTILL_PLAYGROUND=1`, a destilação usa dois workers do playground: um para `moonshotai/kimi-k3.1-pro` e outro para `minimaxai/minimax-m3.1-flash`. Os dois compartilham o mesmo perfil autenticado do Chromium.

Não é preciso parar o serviço. Na raiz do projeto, rode:

```bash
./reauth
```

ou, dentro de `proxy/playground`, `bun run playground login`. O comando detecta o worker ativo e coordena pelo diretório de estado:

1. pede ao worker que drene as requisições em voo (no máximo 20s) e feche o Chromium, liberando o perfil;
2. abre a janela de login com o **mesmo perfil** para você concluir a autenticação;
3. ao pressionar Enter, fecha o navegador gravando os cookies e avisa o worker;
4. o worker reabre a sessão com os dados novos **em tempo real** e retoma a destilação.

As amostras que estavam em voo ficam em fila e são reenviadas com a sessão nova — nada é perdido. Os arquivos de coordenação (`reauth.request`, `reauth.ready`, `reauth.done`, `worker.json`) ficam em `${XDG_STATE_HOME:-~/.local/state}/distill-llm/`. Se o worker cair, ele também reabre o navegador sozinho automaticamente.

O cliente usa o Chromium disponível no PATH. Você também pode indicar o binário com `CHROMIUM_PATH` ou instalar o navegador do Playwright com `bunx --bun playwright install chromium`. O perfil fica em `${XDG_STATE_HOME:-~/.local/state}/distill-llm/nvidia-playground`. Rode um comando por vez com esse perfil.

O cliente aceita um prompt de texto por execução. Use `--tools` para ativar as ferramentas disponíveis no painel Tools. No worker, inclua `"tools": true` no objeto JSON da requisição. Quando a página chama uma ferramenta, o CLI aguarda a geração seguinte para devolver a resposta final. O cliente do playground é um CLI separado do servidor Rust.

O modelo padrão é `moonshotai/kimi-k3.1-pro`. Use `--model` também com `login` para abrir o Playground do modelo escolhido, ou com `worker` para mudar seu padrão. Cada requisição ao worker pode selecionar o modelo com o campo `model`.

Se o login terminar mas o envio headless falhar, use `bun run playground ask --headed "Seu prompt"`. O CLI preenche o prompt e tenta clicar em **Send**. Conclua qualquer verificação apresentada. Se o clique automático falhar, use o botão **Send** na janela com o prompt já preenchido. O CLI aguarda o envio pelo navegador por até cinco minutos e imprime a resposta no terminal.

Se o CLI indicar que o aviso de privacidade está aberto, escolha sua preferência no mesmo perfil usando `bun run playground login`. Selecione **Reject Optional** para recusar cookies opcionais ou **Manage Settings** para escolher. Depois, volte ao terminal, pressione Enter e tente o modo headless novamente.

## Proxy HTTP do Playground

Em `proxy/playground`, rode `bun run playground serve`. O proxy usa o perfil do Chromium preparado pelo comando `login` e escuta em `127.0.0.1:8788`. Use `PLAYGROUND_PORT` para selecionar outra porta. O servidor reserva o perfil enquanto estiver aberto. Para reautenticar, pare o servidor, rode `login` e inicie o servidor novamente.

| Cliente | Base URL | Rotas |
| --- | --- | --- |
| OpenAI Chat Completions | `http://127.0.0.1:8788/v1` | `GET /v1/models`, `POST /v1/chat/completions` |
| Claude Messages | `http://127.0.0.1:8788` | `POST /v1/messages` |

Passe o ID do modelo no campo `model`. Se o cliente exigir uma chave, use um valor local fictício. Para Claude Code, configure `ANTHROPIC_BASE_URL=http://127.0.0.1:8788`, `ANTHROPIC_AUTH_TOKEN=local` e selecione `--model minimaxai/minimax-m3.1-flash`.

Envie ferramentas OpenAI em `tools[].function` com `parameters`, ou ferramentas Claude em `tools[]` com `input_schema`. O cliente executa a ferramenta e envia o resultado na próxima requisição. Use `role: "tool"` e `tool_call_id` no formato OpenAI, ou um bloco `tool_result` com `tool_use_id` no formato Claude. Ambos os endpoints retornam JSON por padrão e SSE com `"stream": true`. Os eventos chegam ao final da geração. A conversão Claude cobre texto e ferramentas personalizadas.

<!-- Aurea footer -->
<div align="center">
  <img src="https://raw.githubusercontent.com/aurea-research/branding/main/assets/readme/footer.svg" width="960" alt="">
  <p><a href="https://github.com/aurea-research">Aurea on GitHub</a></p>
  <p><a href="https://github.com/aurea-research/research">Research</a> · <a href="https://github.com/aurea-research/training">Training</a> · <a href="https://github.com/aurea-research/branding">Branding</a> · <a href="https://github.com/aurea-research/models">Models</a></p>
</div>
