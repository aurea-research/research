# Aurea fill in the middle dataset pipeline

The pipeline turns eligible source files into prompts with a prefix, suffix, and target span. It can also collect completions from configured teachers. The local export is versioned by manifest hash. Parquet objects include checksums and carry provenance data from collection.

## Data sources and splits

Use sources with confirmed licenses that permit the intended processing. The current pipeline supports local working trees and allowlisted GitHub sources. Review the source and its license before sending snippets to a teacher endpoint. Track source revisions and group related repositories when constructing splits. The legacy split operates by file hash and can place similar files in different splits.

## Availability

Aurea supplies the tools to build and validate an export. This repository carries no released dataset or local data artifacts. Record the manifest hash, sources, exclusions, license assessment, split policy, and limits before sharing an export or reporting a result.

[Data format](dados.md) · [Provenance and export](pipeline.md)
