# Verificações executadas

## Importação legada

O dry-run leu 14.218 seeds, 1.580 exemplos do holdout e 1.501 respostas do professor, com zero linhas JSON inválidas. Quatro prompts legados foram sinalizados para revisão, dois em cada conjunto de sementes e holdout. As 1.501 respostas ficaram com metadados incompletos e revisão pendente por ausência de confirmação de encerramento. A contagem do arquivo ativo variou durante o trabalho. A referência de 1.445 respostas continua sendo a medição histórica fornecida pelo usuário.

## Escala da importação SQLite

Comandos executados em processos independentes usando Go para Linux/amd64 e AMD Ryzen 5 5625U.

```bash
go build -o /tmp/lacuna-pipeline ./cmd/pipeline
for n in 14218 100000 500000 1000000; do
  /tmp/lacuna-pipeline benchmark --records "$n"
done
```

| Registros sintéticos | Importados | Tempo de importação | CPU da importação | Pico RSS do processo | Banco + WAL ao fim |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 14.218 | 14.218 | 7,40 s | 9,70 s | 32,22 MiB | 10,95 MiB |
| 100.000 | 100.000 | 39,15 s | 46,23 s | 30,73 MiB | 57,68 MiB |
| 500.000 | 500.000 | 124,69 s | 184,28 s | 32,26 MiB | 274,42 MiB |
| 1.000.000 | 1.000.000 | 407,01 s | 441,63 s | 31,43 MiB | 544,45 MiB |

O temporizador e a CPU de importação começam depois de gerar o JSONL sintético. O pico de RSS é o high-water mark do processo e inclui a preparação do fixture. Banco e WAL foram medidos antes de fechar a conexão. A execução não enviou requisições a provedores e não inclui parsing, destilação, exportação ou comparação Python/Go equivalente. Os 61 MiB de RSS, 73 MiB de pico e 101 amostras/h da referência histórica descrevem a destilação externa. As medidas acima não permitem calcular ganhos frente a essa referência.

O microbenchmark MinHash em um fixture de 30 linhas mediu cerca de 5,74 ms/op, 135.195 B/op e 1.678 alocações/op. As medidas foram coletadas em uma máquina compartilhada por outros processos.

## Inferência local

O Ollama identificou `qwen2.5-coder:1.5b-base` como Q4_K_M e executou em CPU. O ensaio usou os primeiros cinco exemplos de `eval_holdout.jsonl`, temperatura zero, janela 2.176 e até 128 tokens gerados. Todas as cinco respostas passaram na heurística estrutural. Três encerraram com `done_reason=stop`. Nenhuma igualou textualmente o gabarito. A similaridade textual média foi 0,373. A primeira resposta de texto ocorreu em média após 271 ms e a duração total média foi 13,85 s. O Ollama reportou aproximadamente 5,01 tokens por segundo de geração. A chegada do primeiro fragmento de texto não identifica necessariamente a chegada do primeiro token.

A amostra é pequena e legada. Não medimos correção funcional, contaminação do pré-treinamento ou comparação com um adaptador treinado.

## Fluxo de publicação e Colab

Um repositório Git sintético passou pela coleta, extração com o tokenizer oficial e exportação de sete exemplos. O Parquet foi lido em teste Go com inspeção do codec ZSTD e conferência do SHA-256. O Rclone v1.75.2 publicou shards e manifesto usando o backend local, recusou o manifesto com shard ausente e reutilizou um shard idêntico entre versões. A operação não autenticou no Google Drive.

`nbformat` validou o arquivo do Colab e todas as células Python foram compiladas localmente. O lock das dependências foi resolvido para Python 3.12. Não há resultado de treino CUDA ou benchmark de GGUF exportado no Colab.

Na segunda verificação de migração, a importação explícita para um banco temporário registrou 1.524 respostas. A repetição contabilizou essas 1.524 linhas como existentes e importou somente uma resposta nova, acrescentada pelo processo legado. O ensaio completo com o backend local do Rclone também verificou que o leitor Python abriu as sete linhas publicadas no caminho por SHA-256. Os IDs FIM e EOS foram conferidos diretamente no GGUF Q4_K_M do modelo Base já instalado no Ollama.
