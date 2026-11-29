# Avaliação local

[← README](../README.md)

O [benchmark](../bench.py) usa as primeiras 50 amostras do holdout, ou todas se houver menos, e testa os modelos configurados que estiverem disponíveis no Ollama local. O baseline configurado é `qwen2.5-coder:1.5b-base`. `qwen-distill:latest` é o identificador de candidato usado no script.

Com o serviço do Ollama escutando em `localhost:11434`, tenha pelo menos um candidato disponível e execute:

```bash
uv run --script bench.py
```

O script lê `eval_holdout.jsonl` do diretório de execução. Para avaliar o holdout gerado no [guia inicial](../README.md#legacy-collection), rode a partir daquele diretório.

```bash
cd data/lacuna
uv run --script ../../bench.py
```

| Métrica | Como o script calcula |
| --- | --- |
| Acerto da primeira linha | Percentual de primeiras linhas iguais ao gabarito, após remover espaços nas pontas. |
| Similaridade | Média da similaridade textual da resposta completa com o gabarito. |
| TTFT | Tempo médio até o primeiro fragmento de texto. Para saídas vazias, usa a duração da requisição. |
| Tokens/s | Estimativa de vazão a partir do comprimento em caracteres da resposta. |

Use o mesmo holdout, hardware, quantização e configuração de threads ao comparar candidatos. Similaridade textual pode penalizar completions funcionalmente equivalentes. Memória de pico e correção por execução de testes precisam de medições próprias.
