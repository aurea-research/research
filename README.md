<!-- Aurea header -->
<div align="center">
  <img src="https://raw.githubusercontent.com/aurea-research/branding/main/assets/readme/research.svg" width="960" alt="Aurea">
  <h1>Aurea Research</h1>
  <p>Data, distillation, and evaluation for code completion.</p>
</div>

Aurea studies specialized models for code. This scope contains the tools and experimental records for preparing fill in the middle data, distilling teacher responses, and evaluating completions.

| Entry point | Responsibility |
| --- | --- |
| `cmd/pipeline`, `internal` | Go pipeline for collection, extraction, distillation, validation, versioned export, and telemetry |
| `make_seeds.py`, `distill.py`, `progress.ts` | Legacy collection and monitoring |
| `bench.py` | Local benchmark against configured inference models |
| `proxy/playground` | NVIDIA Playground client used by the optional legacy collection route |
| `training/tokenize_fim.py` | Reference tokenizer used by the pipeline |

Run `go run ./cmd/pipeline --help` from the repository root. Consult the [pipeline guide](https://github.com/aurea-research/research/blob/main/docs/pipeline.md) for setup and data commands and the [dataset card](https://github.com/aurea-research/research/blob/main/docs/dataset-card.md) for provenance and limitations.

## Legacy collection

Generate seeds from an authorized repository with `uv run --script make_seeds.py /path/to/repository --output-dir data/lacuna`. Point `DISTILL_SEEDS` and `DISTILL_OUTPUT` at the resulting workspace. Run `uv run --script distill.py` with the configured provider credentials. Run `bun progress.ts` in a separate terminal to monitor the output.

[Collection operations](https://github.com/aurea-research/research/blob/main/docs/operacao.md) · [Evaluation](https://github.com/aurea-research/research/blob/main/docs/avaliacao.md)

<!-- Aurea footer -->
<div align="center">
  <img src="https://raw.githubusercontent.com/aurea-research/branding/main/assets/readme/footer.svg" width="960" alt="">
  <p><a href="https://github.com/aurea-research">Aurea on GitHub</a></p>
  <p><strong>Research</strong> · <a href="https://github.com/aurea-research/training">Training</a> · <a href="https://github.com/aurea-research/branding">Branding</a> · <a href="https://github.com/aurea-research/models">Models</a></p>
</div>
