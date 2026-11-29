# Aurea repository map

This checkout is the shared workdir for Aurea. Run commands from its root. The four public repositories receive scoped snapshots. To regenerate them from a reviewed checkout, run `bun tools/split-repos.ts /path/to/new-directory`. The command writes files to a new directory and performs no Git or network operation.

| Scope | Owns | Runtime dependencies in its snapshot |
| --- | --- | --- |
| Research | Go pipeline, legacy collection, dataset card, benchmarks, and research records | Reference tokenizer and NVIDIA Playground client |
| Training | Python training, Colab, evaluation, export, and dashboard | Dashboard tokens and marks |
| Branding | Guidelines, tokens, sources, assets, and generators | ImageMagick for regeneration |
| Models | Catalog, model cards, and Rust inference proxy | Playground client and the public catalog brand assets |

Keep canonical visual assets in `brand/`, the reference tokenizer in `training/`, and the shared playground client in `proxy/playground/`. Regenerate copies from the workdir. The public repos use independent Git history. Changes made there need to return to this workdir before the next snapshot.

## Compatibility

The Go module `lacuna`, `training/tokenize_fim.py`, `proxy/playground`, systemd unit names, collection paths, and `distill-llm` browser state remain part of the local tooling. Preserve existing database and data locations in active jobs.

Colab checks existing paths under `/content/lacuna`. It uses the training repository for fresh checkouts and preserves `LACUNA_SOURCE_REF` for users who explicitly request a revision of the original repository. Drive paths under `Lacuna/` and the marker `lacuna-checkpoint.json` keep their existing spelling. Existing Ollama names remain valid for local callers. New registration examples use `aurea-versus-1`.

The original artwork is retained in the shared workdir for provenance. The public brand snapshot contains the Aurea system.
