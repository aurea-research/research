# Contributing to Aurea

Use the [shared workdir](https://github.com/aurea-research/research) and identify the scope of the change in the pull request. The [repository map](docs/repositories.md) shows which public repository owns each surface.

For research changes, run `go test ./cmd/... ./internal/...`. For the Bun playground, run `bun test` from `proxy/playground`. Describe which tests you ran and record the source revision, evaluation settings, and hardware for any performance claim. Python and Rust retain their native toolchains.

Keep credentials, browser profiles, collected datasets, model weights, and telemetry out of commits. Use sources with confirmed permission for both collection and any provider submission.

For visual changes, follow the [brand guidelines](https://github.com/aurea-research/branding). Review the output in the target context, including monochrome and reduced motion when applicable.

For a legacy collector change, use isolated seeds and a separate output path. Check the JSONL and file based holdout on a small authorized Git repository. For the Rust proxy, use `cargo build --locked --manifest-path proxy/Cargo.toml` and `bun proxy/smoke.ts` from a checkout with the proxy. The smoke test uses a mock provider.
