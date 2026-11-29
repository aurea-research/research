# Pipeline Go e treinamento FIM

O novo binário roda em paralelo ao fluxo legado. A coleta grava conteúdo e proveniência em SQLite. A extração trata um arquivo por vez, usa Tree-sitter e aplica o orçamento via tokenizer oficial em um subprocesso Python. A fila dos professores e a telemetria também ficam no banco. A exportação lê um snapshot do SQLite e grava shards progressivamente. Python mantém tokenização de referência, QLoRA, inferência e exportação do modelo.

## Instalação

Use Linux, Go conforme `go.mod`, Git e um compilador C para Tree-sitter. A preparação do dataset usa Python 3.12. No Colab, o notebook instala as versões do lock de treinamento.

```bash
mkdir -p bin data/exports
go build -o bin/pipeline ./cmd/pipeline
uv venv --python 3.12 data/tokenizer
uv pip install --python data/tokenizer/bin/python 'transformers==4.51.3' 'tokenizers==0.21.4'
```

| Dependência | Licença | Uso e impacto |
| --- | --- | --- |
| `modernc.org/sqlite` v1.58.0 | BSD-3-Clause, SQLite upstream em domínio público | SQLite embutido em Go com WAL e transações. |
| `github.com/smacker/go-tree-sitter` commit `dd81d9e9be82` | MIT no binding e no runtime, com gramáticas de upstream incorporadas | CGO e compilador C. Gramáticas habilitadas para JS, TS, TSX, Go, Python, Rust e SQL. |
| `github.com/parquet-go/parquet-go` v0.25.1 | Apache-2.0 | Exportação streaming, grupos de 512 linhas, compressão ZSTD via dependência transitiva `klauspost/compress`. |
| `golang.org/x/sys` v0.47.0 | BSD-3-Clause | Dependência usada pelo SQLite e para publicar um diretório no Linux com `renameat2(RENAME_NOREPLACE)`. |
| Rclone | MIT | Executável externo para Drive. A integração local foi testada com v1.75.2. Usa um remote configurado pelo usuário. |
| Transformers e Tokenizers | Apache-2.0 | Referência oficial Qwen em processo isolado. O pipeline Go consulta o tokenizer Python, sem algoritmo Go alternativo. |
| Unsloth e bibliotecas de treino | Varia por pacote. Unsloth, TRL, PEFT, Accelerate, bitsandbytes e Arrow usam Apache-2.0; PyTorch usa BSD-3-Clause. | Necessários no ambiente CUDA do notebook. Versões em `training/requirements-colab.lock`. |

Cada comando aceita `--help`. Valores de flags prevalecem sobre `PIPELINE_*`, o arquivo `--config` e os defaults. O arquivo TOML aceita opções planas com nomes como `sample_interval`, strings entre aspas, booleanos e valores escalares aceitos pela flag. Os tokens para NVIDIA e GitHub vêm de `NVIDIA_API_KEY` e `GITHUB_TOKEN`. O Rclone lê a própria configuração. O snapshot da execução omite os caminhos locais e o destino remoto.

## Migração sem alterar os JSONL

```bash
bin/pipeline migrate --dry-run --input-dir .
bin/pipeline migrate --db data/pipeline.sqlite --input-dir .
bin/pipeline validate --db data/pipeline.sqlite
```

O dry-run usa um banco vazio temporário. A importação preserva os registros brutos, IDs, prompts, completions, atribuições e metadados conhecidos. Linhas com o mesmo ID e conteúdo bruto são idempotentes. Variantes do mesmo ID ficam disponíveis para revisão. Se o legado estiver rodando, novas linhas completas podem ser importadas por uma segunda execução. Trabalhe com um snapshot se a contagem precisar representar um corte exato no tempo.

O destino SQLite é separado do legado. Seeds sem ground truth e respostas sem encerramento comprovado ficam fora do treino estrito. O holdout legado permanece disponível para avaliação local. As [unidades systemd de referência](operacao.md) continuam apontando para o legado.

## Coleta, extração e destilação

```bash
bin/pipeline collect --db data/pipeline.sqlite --local /caminho/do/repo --repo equipe/projeto --license MIT
bin/pipeline collect --db data/pipeline.sqlite --repo facebook/react --revision "$COMMIT_SHA" --allowed-licenses MIT --max-files 500 --max-bytes 67108864
bin/pipeline extract --db data/pipeline.sqlite --python data/tokenizer/bin/python
bin/pipeline distill --db data/pipeline.sqlite --python data/tokenizer/bin/python --allow-teacher-source --max-requests 100
```

O coletor remoto também aceita `vercel/next.js` e `oven-sh/bun`, sempre com um SHA e uma política de licença explícitos. Use `--group` para famílias de repositórios relacionados. Para forks públicos, o metadado `source` do GitHub fornece o grupo padrão quando disponível. A revisão local `worktree@SHA` identifica a árvore de trabalho observada e o blob registra a identidade exata do conteúdo, que pode ter alterações locais. Habilite Rust e Zig com `--extra-extensions .rs,.zig`.

Envie ao professor somente fontes cuja autorização cubra essa transferência. A coleta checa licenças configuradas e padrões de segredos e ignora erros de sintaxe não verificados no controle estrito. A verificação de padrões não cobre todas as credenciais possíveis. A seleção padrão do professor usa uma fatia determinística de 30% dos exemplos elegíveis de treino. `--selection-percent` permite ajustar essa fatia. Samples de validação e teste ficam fora da fila. O contexto enviado contém prefixo e sufixo. Os gabaritos permanecem no SQLite.

Use Ctrl+C ou SIGTERM para pausar. Retome com o mesmo comando e o mesmo banco. O scheduler recupera leases sob o lock do banco, registra tentativas e mantém o cooldown compartilhado. Uma falha após envio HTTP pode repetir a requisição externa. As duas configurações de modelo preservam os identificadores oficiais. As referências específicas não descrevem um parâmetro para desligar reasoning. O cliente usa somente `message.content`. O comportamento autenticado e os limites reais de uma conta NVIDIA não foram testados. [Kimi](https://docs.api.nvidia.com/nim/reference/moonshotai-kimi-k3_1-pro-infer) · [MiniMax](https://docs.api.nvidia.com/nim/reference/minimaxai-minimax-m3-1-flash-infer)

O tokenizer é fixado na revisão `df3ce67c0e24480f20468b6ef2894622d69eb73b`. Os marcadores FIM são tokens adicionados com IDs próprios. O metadado da revisão os marca como `special: false`. A verificação exige codificação atômica e consulta os IDs em vez de fixá-los. O EOS nativo é verificado separadamente.

## Exportação e Drive

```bash
bin/pipeline export --db data/pipeline.sqlite --strategy original --output data/exports/exp-01
bin/pipeline upload --db data/pipeline.sqlite --source data/exports/exp-01 --remote 'gdrive:Lacuna/datasets' --bwlimit 4M
bin/pipeline upload --db data/pipeline.sqlite --source data/exports --remote 'gdrive:Lacuna/datasets' --bwlimit 4M --watch
bin/pipeline upload --db data/pipeline.sqlite --status
```

Configure um remote do tipo `drive` no Rclone. Use apenas uma instância de upload por banco e configure o watcher em um processo separado da coleta. Ele considera somente diretórios com manifesto finalizado e lê em páginas. A exportação usa Parquet ZSTD por padrão e fecha o shard após cruzar aproximadamente 64 MiB comprimidos. O último shard de cada split pode ser menor. `--format jsonl` continua disponível para compatibilidade local.

O uploader valida SHA-256 local e confere o MD5 remoto informado pelo Rclone. Os blobs remotos são endereçados por SHA-256 e compartilhados entre versões. O manifesto fica em `Lacuna/datasets/<sha-do-manifesto>/manifest.json`; os shards ficam em `Lacuna/datasets/objects/<sha-do-shard>.parquet`. O notebook verifica o SHA-256 dos shards antes de carregar os dados. O manifesto é enviado após a confirmação de todos os objetos. O uploader usa `copyto --immutable`, sem limpeza remota, e grava estado e tentativas no SQLite. Após interrupção, objetos concluídos são reutilizados e o objeto em andamento pode ser reenviado desde o início. O limite de banda é aplicado pelo Rclone. Bytes indisponíveis no log permanecem nulos. [Rclone copyto](https://rclone.org/commands/rclone_copyto/) · [Backend Drive](https://rclone.org/drive/)

## Colab e avaliação local

Abra [training/colab.ipynb](https://github.com/aurea-research/training/blob/main/training/colab.ipynb) a partir de um checkout que contenha esta alteração, ou configure `AUREA_SOURCE_REF` com uma branch ou tag que contenha os scripts. Escolha a versão mais recente do Colab com T4. A célula 2 prepara um ambiente Python 3.12 separado para o treino. O notebook permite fixar a versão do dataset pelo SHA do manifesto. Ele grava o manifesto escolhido, telemetria, checkpoints, o adaptador e o GGUF no Google Drive. A escolha de batch usa uma atualização de teste com 2.048 tokens por sequência, a partir de batch 1.

```bash
python training/train.py --dataset /content/drive/MyDrive/Lacuna/datasets/"$MANIFEST_SHA" --output /content/drive/MyDrive/Lacuna/training/exp-01 --max-steps 500 --batch-size 1 --auto-resume
data/tokenizer/bin/python training/evaluate.py --engine ollama --legacy-holdout eval_holdout.jsonl --limit 5
```

O treinamento usa labels `-100` no contexto e padding. O EOS nativo é acrescentado somente quando o registro declara um encerramento válido. O Trainer lê shards como iteráveis com shuffle de buffer. A retomada depende da reconstrução do iterador e do descarte de lotes iniciais pelo Trainer, sem checkpoint do cursor de leitura. Preserve dataset, versão, configuração e ambiente de execução para comparabilidade. Para a comparação Colab, avalie Base e adaptador com o mesmo manifesto, split, orçamento e engine. Reserve o teste final para uma avaliação posterior.

## Monitoramento

```bash
bin/pipeline status --db data/pipeline.sqlite
bin/pipeline stats --db data/pipeline.sqlite --last 24h --format csv
bin/pipeline report --db data/pipeline.sqlite --format html > data/report.html
bin/pipeline doctor --db data/pipeline.sqlite
```

Os relatórios usam o SQLite local. O campo de fim estimado vem do último heartbeat. CPU e RSS observados pertencem ao processo Go. CPU dos filhos reaped é um contador separado. Bytes NVIDIA são corpos HTTP observáveis, não tráfego na interface. TTFB e tempo de headers são separados. Relatórios aceitam filtros por run, intervalo, professor, linguagem, repositório e categoria. Capturas manuais de perfil aceitam `--profile-kind cpu|heap|goroutine|block|mutex|trace --profile-file <arquivo>` nos comandos de escrita.

## Limites atuais

- A coleta e a extração são etapas sequenciais com backpressure natural. A extração grava candidatos por arquivo e usa MinHash/LSH persistente com confirmação por Jaccard. Há filtro conservador para famílias que cruzam splits. Siglas AST ausentes em QML, Prisma e Zig deixam a validação sintática dessas linguagens indefinida. A divisão por grupo é uma meta por hash, sujeita a desequilíbrio com poucos grupos. Congele um manifesto antes dos experimentos. Repositórios públicos podem ter aparecido no pré-treinamento.
- Os percentuais de recorte, os parâmetros MinHash e a seleção de professores são heurísticas. Ainda faltam cotas por toda dimensão, configuração dos pesos FIM, split por módulos, seleção dirigida pelo erro do aluno e benchmark pareado dos professores.
- A qualidade estrita usa estrutura e Tree-sitter. Validação semântica, compilação/testes em sandbox, detecção ampla de explicações e equivalência funcional ainda não foram executadas. O resultado da avaliação local não mede essas propriedades.
- A telemetria cobre processo Go, CPU/RSS em picos, histórico, tentativas NVIDIA, agregações de 10/60 segundos e transferências do Rclone. O detector de picos ainda não incorpora todas as séries solicitadas. Faltam cgroup/eBPF, medição completa de subprocessos, observações por estágio de rede GitHub e benchmark de overhead ligado/desligado. A rotação operacional de logs não foi integrada.
- O teste local do Rclone usa um backend local; autenticação, latência e retentativas reais do Google Drive permanecem sem medição. O notebook foi validado estruturalmente. Treino CUDA, estabilidade do batch na T4, restauração durante treinamento e comparação antes/depois da quantização ainda precisam de uma execução com GPU.
