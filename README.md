# Aurea Research

<picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/aurea-research/branding/main/assets/logos/vertical-mono.svg"><img src="https://raw.githubusercontent.com/aurea-research/branding/main/assets/logos/vertical-positive.svg" alt="Aurea" width="126"></picture>
The art of intelligence.

Aurea studies specialized models for code. This scope contains the tools and experimental records for preparing fill in the middle data, distilling teacher responses, and evaluating completions.

| Entry point | Responsibility |
| --- | --- |
| `cmd/pipeline`, `internal` | Go pipeline for collection, extraction, distillation, validation, versioned export, and telemetry |
| `make_seeds.py`, `distill.py`, `progress.ts` | Legacy collection and monitoring |
| `bench.py` | Local benchmark against configured inference models |
| `proxy/playground` | NVIDIA Playground client used by the optional legacy collection route |
| `training/tokenize_fim.py` | Reference tokenizer used by the pipeline |

Run `go run ./cmd/pipeline --help` from the repository root. Consult the [pipeline guide](https://github.com/aurea-research/research/blob/main/docs/pipeline.md) for setup and data commands and the [dataset card](https://github.com/aurea-research/research/blob/main/docs/dataset-card.md) for provenance and limitations.

[Aurea Training](https://github.com/aurea-research/training) · [Aurea Models](https://github.com/aurea-research/models)

## Legacy collection

Generate seeds from an authorized repository with `uv run --script make_seeds.py /path/to/repository --output-dir data/lacuna`. Point `DISTILL_SEEDS` and `DISTILL_OUTPUT` at the resulting workspace. Run `uv run --script distill.py` with the configured provider credentials. Run `bun progress.ts` in a separate terminal to monitor the output.

[Collection operations](https://github.com/aurea-research/research/blob/main/docs/operacao.md) · [Evaluation](https://github.com/aurea-research/research/blob/main/docs/avaliacao.md) · [Brand guidelines](https://github.com/aurea-research/branding)
