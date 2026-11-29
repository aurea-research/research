# Dados FIM

[← README](../README.md)

## Origem e separação

[`make_seeds.py`](../make_seeds.py) lê a cópia de trabalho dos arquivos listados pelo Git. Aceita TypeScript, JavaScript, Go, QML, Prisma, SQL e Python. Filtra arquivos por tamanho e número de linhas, deduplica por conteúdo e separa o holdout por hash do arquivo. Todas as amostras de um mesmo arquivo ficam na mesma partição. Arquivos parecidos com conteúdo diferente ainda podem atravessar a divisão.

Antes da coleta, verifique a procedência, as permissões de uso e o conteúdo dos arquivos. Os prefixos e sufixos dos prompts são enviados ao provedor configurado. Mantenha segredos e código sem autorização fora das fontes e dos artefatos compartilhados.

## Arquivos gerados

| Arquivo | Campos |
| --- | --- |
| `seeds.jsonl` | `id`, `lang`, `file`, `prompt`. |
| `eval_holdout.jsonl` | Campos das sementes mais `completion`, o trecho original removido do código. |
| `dataset_nvidia_distill.jsonl` | `id`, `lang`, `prompt`, `completion` gerada e atribuição em `teacher`, `worker`, `provider`, `model`. |

Cada linha é um objeto JSON. O prompt serializa o contexto nesta ordem.

```text
<|fim_prefix|>prefixo<|fim_suffix|>sufixo<|fim_middle|>
```

Use as sementes para a coleta e reserve o holdout para avaliação. Mantenha a mesma combinação de sementes e dataset ao retomar uma rodada. O coletor usa os IDs da saída existente para pular amostras concluídas. Para uma nova rodada com outras fontes, dê a ela um arquivo de saída próprio.
